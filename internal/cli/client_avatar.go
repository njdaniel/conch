package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"github.com/njdaniel/conch/pkg/schema"
)

// PutAvatar replaces principalID's avatar with the raw PNG or JPEG body and
// returns the stored rendition's metadata.
func (c *Client) PutAvatar(ctx context.Context, principalID int64, body []byte) (schema.PrincipalAvatarV1, error) {
	endpoint := c.resolve("v1", "principals", strconv.FormatInt(principalID, 10), "avatar")
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, endpoint.String(), bytes.NewReader(body))
	if err != nil {
		return schema.PrincipalAvatarV1{}, fmt.Errorf("cli: create avatar upload request: %w", err)
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := c.do(req)
	if err != nil {
		return schema.PrincipalAvatarV1{}, fmt.Errorf("cli: set avatar: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return schema.PrincipalAvatarV1{}, c.decodeError(resp)
	}
	var result schema.PrincipalAvatarV1
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&result); err != nil {
		return schema.PrincipalAvatarV1{}, fmt.Errorf("cli: decode avatar response: %w", err)
	}
	if err := result.Validate(); err != nil {
		return schema.PrincipalAvatarV1{}, fmt.Errorf("cli: invalid avatar response: %w", err)
	}
	return result, nil
}

// DeleteAvatar removes principalID's avatar. The server's 204 answer is
// idempotent: it does not say whether an avatar was present.
func (c *Client) DeleteAvatar(ctx context.Context, principalID int64) error {
	endpoint := c.resolve("v1", "principals", strconv.FormatInt(principalID, 10), "avatar")
	return c.roundTrip(ctx, "remove avatar", http.MethodDelete, endpoint, nil, &noContent{})
}

// GetAvatar fetches principalID's avatar as unverified bytes and returns the
// response ETag unchanged. Comparing the bytes' SHA-256 with that ETag checks
// their consistency with the response.
func (c *Client) GetAvatar(ctx context.Context, principalID int64) ([]byte, string, error) {
	endpoint := c.resolve("v1", "principals", strconv.FormatInt(principalID, 10), "avatar")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return nil, "", fmt.Errorf("cli: create avatar request: %w", err)
	}
	resp, err := c.do(req)
	if err != nil {
		return nil, "", fmt.Errorf("cli: get avatar: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, "", c.decodeError(resp)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, schema.MaxAvatarUploadBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("cli: read avatar response: %w", err)
	}
	if len(body) > schema.MaxAvatarUploadBytes {
		return nil, "", fmt.Errorf("cli: avatar response exceeds %d bytes", schema.MaxAvatarUploadBytes)
	}
	return body, resp.Header.Get("ETag"), nil
}
