package updateschema

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"regexp"
	"time"
)

// ReleaseEvidenceMaxBytes bounds each public record, including the attested base.
const ReleaseEvidenceMaxBytes = 16 * 1024

const (
	ReleaseEvidenceType    = "release-evidence"
	ReleaseEvidenceVersion = 1
)

var (
	releaseEvidenceTag      = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[A-Za-z0-9]+(\.[A-Za-z0-9]+)*)?$`)
	releaseEvidenceSHA      = regexp.MustCompile(`^[a-f0-9]{64}$`)
	releaseEvidenceCommit   = regexp.MustCompile(`^[a-f0-9]{40}$`)
	releaseEvidenceAsset    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	releaseEvidenceInstance = regexp.MustCompile(`^[a-z]([a-z0-9-]{0,24}[a-z0-9])?$`)
)

// ReleaseEvidenceV1 is the CI base or a reviewed record. Tag records bind
// checksums.txt, and Prev hashes the preceding file's exact bytes.
type ReleaseEvidenceV1 struct {
	Type            string                       `json:"type"`
	Version         int                          `json:"version"`
	Kind            string                       `json:"kind"`
	Tag             string                       `json:"tag,omitempty"`
	CandidateSHA256 string                       `json:"candidate_sha256,omitempty"`
	Prev            string                       `json:"prev,omitempty"`
	Base            *ReleaseEvidenceBaseV1       `json:"base,omitempty"`
	Matrix          *ReleaseEvidenceMatrixV1     `json:"matrix,omitempty"`
	Smoke           *ReleaseEvidenceSmokeV1      `json:"smoke,omitempty"`
	Migration       *ReleaseEvidenceMigrationV1  `json:"migration,omitempty"`
	Deployment      *ReleaseEvidenceDeploymentV1 `json:"deployment,omitempty"`
	Instance        *ReleaseEvidenceInstanceV1   `json:"instance,omitempty"`
	Baseline        *ReleaseEvidenceBaselineV1   `json:"baseline,omitempty"`
}

type ReleaseEvidenceBaseV1 struct {
	Commit string              `json:"commit"`
	Assets map[string]string   `json:"assets"`
	CI     ReleaseEvidenceCIV1 `json:"ci"`
}

type ReleaseEvidenceCIV1 struct {
	RunID      int64                           `json:"run_id"`
	RunAttempt int                             `json:"run_attempt"`
	Results    map[string]ReleaseEvidenceJobV1 `json:"results"`
}

type ReleaseEvidenceJobV1 struct {
	JobID      int64  `json:"job_id"`
	Conclusion string `json:"conclusion"`
}

// ReleaseEvidenceMatrixV1 points to the authoritative Actions run and artifact.
type ReleaseEvidenceMatrixV1 struct {
	RunID int64 `json:"run_id"`
}

type ReleaseEvidenceSmokeV1 struct {
	Healthz         string `json:"healthz"`
	DesktopSignIn   string `json:"desktop_sign_in"`
	Message         string `json:"message"`
	Voice           string `json:"voice"`
	MCP             string `json:"mcp"`
	PreviousDesktop string `json:"previous_desktop"`
}

type ReleaseEvidenceMigrationV1 struct {
	PreviousTag string `json:"previous_tag"`
	Result      string `json:"result"`
}

// ReleaseEvidenceDeploymentV1 is the public projection of a deploys.jsonl
// line. The login, backup details and droplet's health response stay private.
type ReleaseEvidenceDeploymentV1 struct {
	Environment      string `json:"environment"`
	Instance         string `json:"instance"`
	FromTag          string `json:"from_tag"`
	ToTag            string `json:"to_tag"`
	ExecutableSHA256 string `json:"executable_sha256"`
	Result           string `json:"result"`
	Time             string `json:"time"`
	Operator         string `json:"operator"`
}

// ReleaseEvidenceInstanceV1 adds or retires a reviewed production target.
type ReleaseEvidenceInstanceV1 struct {
	Environment string `json:"environment"`
	Instance    string `json:"instance"`
	Action      string `json:"action"`
	Time        string `json:"time"`
}

// ReleaseEvidenceBaselineV1 records the installed server for a tag that
// predates the CI base. The enclosing record supplies the tag and manifest digest.
type ReleaseEvidenceBaselineV1 struct {
	Instance         string `json:"instance"`
	ExecutableSHA256 string `json:"executable_sha256"`
	Time             string `json:"time"`
}

// ValidReleaseEvidenceTag follows the published desktop release tag grammar.
func ValidReleaseEvidenceTag(tag string) bool {
	return releaseEvidenceTag.MatchString(tag)
}

// Tags up to v0.1.0-alpha.34, with their hotfixes, ran the browser tests in
// three CI jobs: those releases, and the release lines that still build them,
// keep their own three names (issue #3907). Every other tag needs five. A tag
// has one set, never a choice of two.
var releaseEvidenceThreeShardTag = regexp.MustCompile(`^v0\.1\.0-alpha\.([1-9]|[12][0-9]|3[0-4])(\.[A-Za-z0-9]+)*$`)

// ReleaseEvidenceGateNames returns the CI jobs a tag cut from main needs for
// promotion. To check a record, use its GateNames method, which goes by its tag.
func ReleaseEvidenceGateNames() []string {
	return []string{
		"check", "dogfood-check", "p2-hardening-check", "p3-local-check", "desktop-smoke",
		"web-e2e (1/5)", "web-e2e (2/5)", "web-e2e (3/5)", "web-e2e (4/5)", "web-e2e (5/5)",
	}
}

// GateNames returns the CI jobs the base record of doc's tag must hold.
func (doc ReleaseEvidenceV1) GateNames() []string {
	if !releaseEvidenceThreeShardTag.MatchString(doc.Tag) {
		return ReleaseEvidenceGateNames()
	}
	return []string{
		"check", "dogfood-check", "p2-hardening-check", "p3-local-check", "desktop-smoke",
		"web-e2e (1/3)", "web-e2e (2/3)", "web-e2e (3/3)",
	}
}

// ParseReleaseEvidenceV1 checks the closed shape and value constraints.
// Object key order and whitespace are immaterial to validation. The chain
// hash is computed by the caller over the original bytes.
func ParseReleaseEvidenceV1(data []byte) (ReleaseEvidenceV1, error) {
	var doc ReleaseEvidenceV1
	if len(data) == 0 || len(data) > ReleaseEvidenceMaxBytes {
		return doc, errors.New("release evidence exceeds the size limit or is empty")
	}

	raw := json.NewDecoder(bytes.NewReader(data))
	raw.UseNumber()
	value, err := readReleaseEvidenceJSON(raw, 0)
	if err != nil {
		return doc, err
	}
	if _, err := raw.Token(); err != io.EOF {
		return doc, errors.New("release evidence must be a single JSON object")
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return doc, err
	}
	canonical, err := json.Marshal(doc)
	if err != nil {
		return doc, err
	}
	typed := json.NewDecoder(bytes.NewReader(canonical))
	typed.UseNumber()
	var want any
	if err := typed.Decode(&want); err != nil {
		return doc, err
	}
	if !reflect.DeepEqual(value, want) {
		return doc, errors.New("release evidence has unknown, missing or invalid fields")
	}
	return doc, doc.validate()
}

// Read JSON before Go's case-insensitive struct decoder sees it, so duplicate
// keys cannot override a field. Depth is bounded to the shape's few levels.
func readReleaseEvidenceJSON(d *json.Decoder, depth int) (any, error) {
	if depth > 8 {
		return nil, errors.New("release evidence JSON nesting is too deep")
	}
	token, err := d.Token()
	if err != nil {
		return nil, err
	}
	switch token {
	case json.Delim('{'):
		object := make(map[string]any)
		for d.More() {
			key, err := d.Token()
			if err != nil {
				return nil, err
			}
			name, ok := key.(string)
			if !ok {
				return nil, errors.New("invalid JSON object key")
			}
			if _, exists := object[name]; exists {
				return nil, errors.New("duplicate release evidence field")
			}
			object[name], err = readReleaseEvidenceJSON(d, depth+1)
			if err != nil {
				return nil, err
			}
		}
		_, err := d.Token()
		return object, err
	case json.Delim('['):
		array := []any{}
		for d.More() {
			item, err := readReleaseEvidenceJSON(d, depth+1)
			if err != nil {
				return nil, err
			}
			array = append(array, item)
		}
		_, err := d.Token()
		return array, err
	default:
		return token, nil
	}
}

func (doc ReleaseEvidenceV1) validate() error {
	if doc.Type != ReleaseEvidenceType || doc.Version != ReleaseEvidenceVersion {
		return errors.New("invalid release evidence type or version")
	}
	payloads := map[string]bool{
		"base": doc.Base != nil, "matrix": doc.Matrix != nil, "smoke": doc.Smoke != nil,
		"migration": doc.Migration != nil, "deployment": doc.Deployment != nil,
		"instance": doc.Instance != nil, "baseline": doc.Baseline != nil,
	}
	if !payloads[doc.Kind] {
		return errors.New("missing release evidence payload for kind")
	}
	for kind, present := range payloads {
		if present && kind != doc.Kind {
			return errors.New("release evidence requires a single payload")
		}
	}
	if doc.Kind == "instance" {
		i := doc.Instance
		if doc.Tag != "" || doc.CandidateSHA256 != "" || doc.Prev != "" ||
			i.Environment != "production" || !releaseEvidenceInstance.MatchString(i.Instance) ||
			(i.Action != "add" && i.Action != "retire") || !validReleaseEvidenceTime(i.Time) {
			return errors.New("invalid production instance record")
		}
		return nil
	}
	if !ValidReleaseEvidenceTag(doc.Tag) || !releaseEvidenceSHA.MatchString(doc.CandidateSHA256) {
		return errors.New("invalid release evidence tag or candidate SHA-256")
	}
	if doc.Kind == "base" {
		if doc.Prev != "" {
			return errors.New("release evidence base cannot have prev")
		}
		return doc.Base.validate(doc.Tag, doc.GateNames())
	}
	if (doc.Kind != "baseline" || doc.Prev != "") && !releaseEvidenceSHA.MatchString(doc.Prev) {
		return errors.New("invalid release evidence prev SHA-256")
	}
	switch doc.Kind {
	case "matrix":
		if doc.Matrix.RunID <= 0 {
			return errors.New("invalid matrix run ID")
		}
	case "smoke":
		s := doc.Smoke
		for _, result := range []string{s.Healthz, s.DesktopSignIn, s.Message, s.Voice, s.MCP} {
			if result != "pass" && result != "fail" {
				return errors.New("invalid staging smoke result")
			}
		}
		if s.PreviousDesktop != "exact-tag-refused" && s.PreviousDesktop != "fail" {
			return errors.New("invalid previous desktop result")
		}
	case "migration":
		m := doc.Migration
		if !ValidReleaseEvidenceTag(m.PreviousTag) || m.PreviousTag == doc.Tag {
			return errors.New("invalid migration predecessor tag")
		}
		switch m.Result {
		case "pass", "fail", "schema-unchanged":
		default:
			return errors.New("invalid migration result")
		}
	case "deployment":
		return doc.Deployment.validate(doc.Tag)
	case "baseline":
		b := doc.Baseline
		if !releaseEvidenceInstance.MatchString(b.Instance) || !releaseEvidenceSHA.MatchString(b.ExecutableSHA256) ||
			!validReleaseEvidenceTime(b.Time) {
			return errors.New("invalid production baseline record")
		}
	}
	return nil
}

func (base ReleaseEvidenceBaseV1) validate(tag string, names []string) error {
	if !releaseEvidenceCommit.MatchString(base.Commit) || len(base.Assets) == 0 {
		return errors.New("invalid release evidence commit or assets")
	}
	for name, digest := range base.Assets {
		if !releaseEvidenceAsset.MatchString(name) || !releaseEvidenceSHA.MatchString(digest) ||
			name == "checksums.txt" || name == "release-evidence.json" {
			return errors.New("invalid release evidence asset")
		}
	}
	if base.CI.RunID <= 0 || base.CI.RunAttempt <= 0 || len(base.CI.Results) != len(names) {
		return fmt.Errorf("invalid CI run or missing required CI results: %s needs %d, has %d", tag, len(names), len(base.CI.Results))
	}
	jobIDs := make(map[int64]bool)
	for _, name := range names {
		job := base.CI.Results[name]
		if job.JobID <= 0 || jobIDs[job.JobID] || job.Conclusion != "success" {
			return fmt.Errorf("CI job %q requires one successful result", name)
		}
		jobIDs[job.JobID] = true
	}
	return nil
}

func (d ReleaseEvidenceDeploymentV1) validate(candidate string) error {
	if (d.Environment != "staging" && d.Environment != "production") || d.Operator != "workstation" ||
		!releaseEvidenceInstance.MatchString(d.Instance) || !ValidReleaseEvidenceTag(d.FromTag) ||
		!ValidReleaseEvidenceTag(d.ToTag) || !releaseEvidenceSHA.MatchString(d.ExecutableSHA256) {
		return errors.New("invalid deployment record")
	}
	if !validReleaseEvidenceTime(d.Time) {
		return errors.New("invalid deployment UTC time")
	}
	switch d.Result {
	case "ok", "failed":
		if d.ToTag != candidate {
			return errors.New("deployment destination must be the candidate")
		}
	case "rolled_back":
		if d.FromTag != candidate || d.ToTag == candidate {
			return errors.New("rollback must be from the candidate to a different tag")
		}
	default:
		return errors.New("invalid deployment outcome")
	}
	return nil
}

func validReleaseEvidenceTime(value string) bool {
	timestamp, err := time.Parse(time.RFC3339, value)
	return err == nil && timestamp.UTC().Format(time.RFC3339) == value
}
