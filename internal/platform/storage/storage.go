// Package storage stores files in Supabase Storage and signs links to private
// ones, with the server's secret key (docs/architecture.md §9.10, §28). The
// key bypasses Storage's row level security, so it stays on the server: the
// browser never writes to Storage, it uploads through the API.
package storage

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Timeout bounds one call. An upload of a few megabytes from the server to
// Storage takes well under this.
const Timeout = 30 * time.Second

// Config says which project to talk to and with which key.
type Config struct {
	// URL is the project URL, such as https://<ref>.supabase.co.
	URL string
	// Key is the project's secret key: sb_secret_..., or the legacy
	// service_role JWT until the project moves to the new keys (§8).
	Key string
}

// Client talks to the Storage API. It is safe for concurrent use.
type Client struct {
	base string // <project URL>/storage/v1
	key  string
	http *http.Client
}

// New returns a Client. hc may be nil for a client with Timeout.
func New(cfg Config, hc *http.Client) *Client {
	if hc == nil {
		hc = &http.Client{Timeout: Timeout}
	}
	return &Client{base: strings.TrimRight(cfg.URL, "/") + "/storage/v1", key: cfg.Key, http: hc}
}

// APIError is an error Storage returned.
type APIError struct {
	Status  int
	Code    string // Storage's own statusCode, such as "404" or "409"
	Message string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("storage: HTTP %d (%s): %s", e.Status, e.Code, e.Message)
}

// Put stores body at path in bucket with cacheControl, which Storage sends
// with a public object but not on a signed link (ADR 0003). A path that
// exists already is an error, never an overwrite.
func (c *Client) Put(ctx context.Context, bucket, path, contentType, cacheControl string, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/object/"+objectPath(bucket, path), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Cache-Control", cacheControl)
	req.Header.Set("X-Upsert", "false")
	_, err = c.do(req)
	return err
}

// Delete removes the object at path in bucket. An object that is not there
// is no error: Storage answers 200 with nothing removed, so deleting again
// after a failure that came after Storage acted changes nothing.
func (c *Client) Delete(ctx context.Context, bucket, path string) error {
	payload, err := json.Marshal(map[string][]string{"prefixes": {path}})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, c.base+"/object/"+url.PathEscape(bucket), bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	body, err := c.do(req)
	if err != nil {
		return err
	}
	// The answer lists the objects removed; none when it was gone already.
	var removed []json.RawMessage
	if err := json.Unmarshal(body, &removed); err != nil {
		return fmt.Errorf("storage: delete %s/%s: decode response: %w", bucket, path, err)
	}
	return nil
}

// SignedURL returns a link that opens the object at path in bucket, a
// private bucket, for ttl (whole seconds, at least one).
func (c *Client) SignedURL(ctx context.Context, bucket, path string, ttl time.Duration) (string, error) {
	seconds := max(int(ttl/time.Second), 1)
	payload, err := json.Marshal(map[string]int{"expiresIn": seconds})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/object/sign/"+objectPath(bucket, path), bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	body, err := c.do(req)
	if err != nil {
		return "", err
	}
	var out struct {
		SignedURL string `json:"signedURL"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return "", fmt.Errorf("storage: sign %s/%s: decode response: %w", bucket, path, err)
	}
	// The link is relative to the Storage API: /object/sign/<bucket>/<path>?token=...
	if !strings.HasPrefix(out.SignedURL, "/object/sign/") || !strings.Contains(out.SignedURL, "token=") {
		return "", fmt.Errorf("storage: sign %s/%s: unexpected signedURL %q", bucket, path, redact(out.SignedURL))
	}
	return c.base + out.SignedURL, nil
}

// do sends req with the key and returns the body of a 2xx response.
//
// A new secret key (sb_secret_...) is not a JWT: it goes in the apikey
// header only, and the gateway turns it into the service role. Sent as a
// bearer token too, it would be rejected as an invalid JWT. The legacy
// service_role key is a JWT and goes in both headers, as Supabase's own
// clients send it.
func (c *Client) do(req *http.Request) ([]byte, error) {
	req.Header.Set("apikey", c.key)
	if !strings.HasPrefix(c.key, "sb_secret_") {
		req.Header.Set("Authorization", "Bearer "+c.key)
	}
	res, err := c.http.Do(req)
	if err != nil {
		// err names the URL, which holds no key: the key is in a header.
		return nil, fmt.Errorf("storage: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	if err != nil {
		return nil, fmt.Errorf("storage: read response: %w", err)
	}
	if res.StatusCode/100 == 2 {
		return body, nil
	}
	apiErr := &APIError{Status: res.StatusCode, Code: strconv.Itoa(res.StatusCode), Message: http.StatusText(res.StatusCode)}
	var e struct {
		StatusCode string `json:"statusCode"`
		Error      string `json:"error"`
		Message    string `json:"message"`
	}
	if json.Unmarshal(body, &e) == nil {
		if e.StatusCode != "" {
			apiErr.Code = e.StatusCode
		}
		switch {
		case e.Error != "" && e.Message != "":
			apiErr.Message = e.Error + ": " + e.Message
		case e.Message != "":
			apiErr.Message = e.Message
		case e.Error != "":
			apiErr.Message = e.Error
		}
	}
	return nil, apiErr
}

// objectPath escapes each segment of bucket/path for the URL.
func objectPath(bucket, path string) string {
	segments := strings.Split(path, "/")
	for i, s := range segments {
		segments[i] = url.PathEscape(s)
	}
	return url.PathEscape(bucket) + "/" + strings.Join(segments, "/")
}

// redact drops the token from a signed link before it goes into an error.
func redact(link string) string {
	if i := strings.Index(link, "?"); i >= 0 {
		return link[:i] + "?…"
	}
	return link
}
