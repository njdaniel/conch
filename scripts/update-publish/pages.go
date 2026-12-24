package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
)

// These are projections of Cloudflare's API, independent of Conch's wire schema.
type pagesClient struct {
	http        http.Client
	base        string
	projectPath string
	token       string
	uploadToken string
}

func newPages(client *http.Client, base, account, token string) *pagesClient {
	p := &pagesClient{
		http:        *client,
		base:        base,
		projectPath: "/accounts/" + account + "/pages/projects/" + project,
		token:       token,
	}
	p.http.Jar = nil
	p.http.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return p
}

func (p *pagesClient) redact(s string) string {
	const replacement = "[redacted]"
	if p.uploadToken == "" {
		return strings.ReplaceAll(s, p.token, replacement)
	}
	// Replace the longer credential first if either starts with the other.
	first, second := p.token, p.uploadToken
	if len(first) < len(second) {
		first, second = second, first
	}
	return strings.NewReplacer(first, replacement, second, replacement).Replace(s)
}

type pagesResponse struct {
	Success bool            `json:"success"`
	Result  json.RawMessage `json:"result"`
}

func (p *pagesClient) request(ctx context.Context, method, endpoint, operation, token, contentType string, body []byte, result any) error {
	req, err := http.NewRequestWithContext(ctx, method, p.base+endpoint, bytes.NewReader(body)) // #nosec G704 -- production API base is compiled in and path identifiers are fixed or validated.
	if err != nil || req.URL.Scheme != "https" {
		return fmt.Errorf("%s: could not build Pages API request", operation)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := p.http.Do(req) // #nosec G704 -- only validated HTTPS API requests, with redirects disabled.
	if err != nil {
		// Transport errors may include headers, URLs, or proxy diagnostics.
		return fmt.Errorf("%s: Pages API request failed", operation)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("%s: Pages API returned HTTP %d", operation, resp.StatusCode)
	}
	data, err := readBounded(resp.Body, 1<<20)
	var envelope pagesResponse
	if err != nil || json.Unmarshal(data, &envelope) != nil {
		return fmt.Errorf("%s: invalid Pages API response", operation)
	}
	if !envelope.Success {
		return fmt.Errorf("%s: Pages API reported failure", operation)
	}
	if result != nil && (bytes.Equal(envelope.Result, []byte("null")) || json.Unmarshal(envelope.Result, result) != nil) {
		return fmt.Errorf("%s: invalid Pages API result", operation)
	}
	return nil
}

var deploymentIDPattern = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

type deployment struct {
	ID          string `json:"id"`
	Environment string `json:"environment"`
	LatestStage struct {
		Name   string `json:"name"`
		Status string `json:"status"`
	} `json:"latest_stage"`
}

type productionState struct {
	branch   string
	previous string
}

func (p *pagesClient) production(ctx context.Context) (productionState, error) {
	var result struct {
		ProductionBranch string          `json:"production_branch"`
		Canonical        json.RawMessage `json:"canonical_deployment"`
	}
	if err := p.request(ctx, http.MethodGet, p.projectPath, "read production deployment", p.token, "", nil, &result); err != nil {
		return productionState{}, err
	}
	state := productionState{branch: result.ProductionBranch}
	if state.branch == "" {
		return productionState{}, errors.New("production branch is missing from Pages project")
	}
	var current *deployment
	if err := json.Unmarshal(result.Canonical, &current); err != nil {
		return productionState{}, errors.New("invalid canonical deployment from Pages project")
	}
	if current != nil {
		if !deploymentIDPattern.MatchString(current.ID) || current.Environment != "production" {
			return productionState{}, errors.New("invalid production deployment from Pages project")
		}
		state.previous = current.ID
	}
	return state, nil
}

type uploadAsset struct {
	Key      string        `json:"key"`
	Value    string        `json:"value"`
	Metadata assetMetadata `json:"metadata"`
	Base64   bool          `json:"base64"`
}

type assetMetadata struct {
	ContentType string `json:"contentType"`
}

const jsonContentType = "application/json"

func (p *pagesClient) stageAssets(ctx context.Context, feeds map[string]signedFeed) (map[string]string, string, error) {
	manifest := make(map[string]string, len(feeds)*2)
	assets := make(map[string]uploadAsset, len(feeds)*2)
	headers := strings.Builder{}
	headers.WriteString("/*\n  X-Content-Type-Options: nosniff\n")
	for _, name := range feedPaths() {
		feed, ok := feeds[name]
		if !ok {
			continue
		}
		addAsset(manifest, assets, &headers, name, feed.data)
		addAsset(manifest, assets, &headers, name+signatureSuffix, feed.sigs)
	}
	if err := p.upload(ctx, assets); err != nil {
		return nil, "", err
	}
	return manifest, headers.String(), nil
}

func addAsset(manifest map[string]string, assets map[string]uploadAsset, headers *strings.Builder, name string, data []byte) {
	// Pages treats asset keys as opaque 32-digit lowercase hex. Include the
	// extension in the digest to keep equal bytes of different file types apart.
	sum := sha256.Sum256(append([]byte(path.Ext(name)+"\x00"), data...))
	key := hex.EncodeToString(sum[:16])
	manifest["/"+name] = key
	assets[key] = uploadAsset{
		Key: key, Value: base64.StdEncoding.EncodeToString(data),
		Metadata: assetMetadata{ContentType: jsonContentType}, Base64: true,
	}
	fmt.Fprintf(headers, "/%s\n  Content-Type: application/json\n  Cache-Control: no-cache\n", name)
}

func (p *pagesClient) upload(ctx context.Context, assets map[string]uploadAsset) error {
	var credential struct {
		JWT string `json:"jwt"`
	}
	if err := p.request(ctx, http.MethodGet, p.projectPath+"/upload-token", "mint Pages upload token", p.token, "", nil, &credential); err != nil {
		return err
	}
	if len(credential.JWT) > 4096 || !bearerPattern.MatchString(credential.JWT) {
		return errors.New("invalid upload token from Pages")
	}
	p.uploadToken = credential.JWT

	hashes := make([]string, 0, len(assets))
	for hash := range assets {
		hashes = append(hashes, hash)
	}
	slices.Sort(hashes)
	hashBody, err := json.Marshal(struct {
		Hashes []string `json:"hashes"`
	}{Hashes: hashes})
	if err != nil {
		return err
	}
	var missing []string
	if err := p.request(ctx, http.MethodPost, "/pages/assets/check-missing", "check missing assets", p.uploadToken, jsonContentType, hashBody, &missing); err != nil {
		return err
	}
	payload := make([]uploadAsset, 0, len(assets))
	for _, key := range missing {
		asset, ok := assets[key]
		if !ok {
			return errors.New("unknown or repeated asset hash requested by Pages")
		}
		payload = append(payload, asset)
		delete(assets, key)
	}
	if len(payload) > 0 {
		body, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		var uploaded struct {
			SuccessfulCount  int      `json:"successful_key_count"`
			UnsuccessfulKeys []string `json:"unsuccessful_keys"`
		}
		if err := p.request(ctx, http.MethodPost, "/pages/assets/upload", "upload assets", p.uploadToken, jsonContentType, body, &uploaded); err != nil {
			return err
		}
		if uploaded.SuccessfulCount != len(payload) || len(uploaded.UnsuccessfulKeys) != 0 {
			return errors.New("asset upload incomplete: Pages did not confirm every missing asset")
		}
	}
	return p.request(ctx, http.MethodPost, "/pages/assets/upsert-hashes", "register asset hashes", p.uploadToken, jsonContentType, hashBody, nil)
}

func (p *pagesClient) create(ctx context.Context, branch string, manifest map[string]string, headers string) (deployment, error) {
	manifestJSON, err := json.Marshal(manifest)
	if err != nil {
		return deployment{}, err
	}
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	if err := form.WriteField("branch", branch); err != nil {
		return deployment{}, err
	}
	if err := form.WriteField("manifest", string(manifestJSON)); err != nil {
		return deployment{}, err
	}
	file, err := form.CreateFormFile("_headers", "_headers")
	if err != nil {
		return deployment{}, err
	}
	if _, err := io.WriteString(file, headers); err != nil {
		return deployment{}, err
	}
	if err := form.Close(); err != nil {
		return deployment{}, err
	}

	var created deployment
	err = p.request(ctx, http.MethodPost, p.projectPath+"/deployments", "create production deployment",
		p.token, form.FormDataContentType(), body.Bytes(), &created)
	if err != nil {
		return deployment{}, err
	}
	if !deploymentIDPattern.MatchString(created.ID) || created.Environment != "production" {
		return deployment{}, errors.New("missing or invalid production deployment ID from Pages")
	}
	return created, nil
}

func (p *pagesClient) wait(ctx context.Context, created deployment) error {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	current := created
	for {
		switch current.LatestStage.Status {
		case "success":
			if current.LatestStage.Name == "deploy" {
				return nil
			}
		case "failure", "canceled", "skipped":
			return errors.New("deployment did not finish successfully on Pages")
		}
		select {
		case <-ctx.Done():
			return errors.New("timed out waiting for Pages deployment")
		case <-ticker.C:
		}
		current = deployment{}
		err := p.request(ctx, http.MethodGet, p.projectPath+"/deployments/"+created.ID, "check production deployment",
			p.token, "", nil, &current)
		if err != nil {
			return err
		}
		if current.ID != created.ID || current.Environment != "production" {
			return errors.New("requested production deployment missing from Pages")
		}
	}
}
