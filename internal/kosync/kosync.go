// Package kosync is a client for KOReader sync (kosync) servers: it pushes
// reading progress to an OPDS source that also runs a kosync endpoint, and
// hashes documents the way KOReader does.
package kosync

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
)

// Accept is the vendor media type every kosync request declares.
const Accept = "application/vnd.koreader.v1+json"

// Client talks to one kosync server with one user's credentials. The zero
// value is not usable; use New.
type Client struct {
	// BaseURL is the server root, for example "https://sync.example.com".
	BaseURL string
	// Username is the kosync account name (x-auth-user).
	Username string
	// Password is the account password. It is never sent on the wire; only
	// its MD5 goes into x-auth-key, as KOReader's plugin does.
	Password string

	HTTP *http.Client
}

// New returns a client for server with the given credentials. serverURL may
// have a trailing slash.
func New(serverURL, username, password string) *Client {
	return &Client{
		BaseURL:  string(bytes.TrimSuffix([]byte(serverURL), []byte("/"))),
		Username: username,
		Password: password,
		HTTP:     http.DefaultClient,
	}
}

func (c *Client) client() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return http.DefaultClient
}

// AuthKey returns the x-auth-key credential: the lowercase hexadecimal MD5
// of the password.
func AuthKey(password string) string {
	sum := md5.Sum([]byte(password))
	return hex.EncodeToString(sum[:])
}

// Progress is one reading position, as pushed by PUT /syncs/progress.
type Progress struct {
	// Document is the opaque document id: KOReader's partial MD5 of the
	// file contents. The reference server rejects ids containing a colon.
	Document string
	// Progress is the position inside the document as a string (an XPath
	// for EPUBs, a page number for PDFs), exactly as the reader reports it.
	Progress string
	// Percentage is the position in [0, 1].
	Percentage float64
	// Device is a human-readable device name, "Floox" for this server.
	Device string
	// DeviceID identifies the pushing device; may be empty.
	DeviceID string
}

// ErrUnknownDocument is a push for a file the server does not have.
var ErrUnknownDocument = errors.New("kosync: the server has no file with this hash")

// Push writes progress with PUT /syncs/progress. On success it returns the
// server's timestamp for the update (Unix seconds).
func (c *Client) Push(ctx context.Context, p Progress) (int64, error) {
	body := struct {
		Document   string  `json:"document"`
		Progress   string  `json:"progress"`
		Percentage float64 `json:"percentage"`
		Device     string  `json:"device"`
		DeviceID   string  `json:"device_id,omitempty"`
	}{
		Document:   p.Document,
		Progress:   p.Progress,
		Percentage: p.Percentage,
		Device:     p.Device,
		DeviceID:   p.DeviceID,
	}
	if p.Document == "" {
		return 0, fmt.Errorf("kosync: document is required")
	}
	buf, err := json.Marshal(body)
	if err != nil {
		return 0, err
	}
	resp, err := c.do(ctx, http.MethodPut, "/syncs/progress", bytes.NewReader(buf))
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return 0, ErrUnknownDocument
	}
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("kosync: PUT %s: %s", "/syncs/progress", resp.Status)
	}
	var out struct {
		Document  string `json:"document"`
		Timestamp int64  `json:"timestamp"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&out); err != nil {
		return 0, fmt.Errorf("kosync: decoding PUT response: %w", err)
	}
	// Grimmory saves the progress but answers without the document.
	if out.Document != "" && out.Document != p.Document {
		return out.Timestamp, fmt.Errorf("kosync: server echoed document %q", out.Document)
	}
	return out.Timestamp, nil
}

// Authorize checks the credentials with GET /users/auth, the endpoint behind
// a "Test connection" button. It returns nil when the server accepts them.
func (c *Client) Authorize(ctx context.Context) error {
	resp, err := c.do(ctx, http.MethodGet, "/users/auth", nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	// A web app answers unknown paths with its own page and a 200.
	var answer map[string]any
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&answer) != nil {
		return &UnauthorizedError{Status: resp.Status}
	}
	// Grimmory accepts the login while its sync is off, but not progress.
	probe, err := c.do(ctx, http.MethodGet, "/syncs/progress/00000000000000000000000000000000", nil)
	if err != nil {
		return err
	}
	defer probe.Body.Close()
	if probe.StatusCode == http.StatusUnauthorized || probe.StatusCode == http.StatusForbidden {
		return &UnauthorizedError{Status: probe.Status}
	}
	return nil
}

// UnauthorizedError reports a rejected credential check.
type UnauthorizedError struct{ Status string }

func (e *UnauthorizedError) Error() string {
	return "kosync: credentials rejected: " + e.Status
}

func (c *Client) do(ctx context.Context, method, path string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", Accept)
	req.Header.Set("x-auth-user", c.Username)
	req.Header.Set("x-auth-key", AuthKey(c.Password))
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return c.client().Do(req)
}

// PartialMD5 computes KOReader's partial content digest of a file with the
// given size: twelve 1024-byte samples at exponentially spaced offsets (0,
// 1024, 4096, …, 1073741824), concatenated in offset order and hashed once.
// The loop stops at the first offset at or beyond EOF, and a final short
// sample is truncated, not padded; at most 12 KiB of the file is ever read.
//
// The first offset is 0, not 256: KOReader's loop runs i = -1..10 and its
// LuaJIT bit.lshift masks the negative shift to 30 bits, which overflows to
// zero. The resulting digests are pinned by KOReader's own test suite and by
// the golden vectors in kosync-conformance SPEC.md §8.
func PartialMD5(r io.ReaderAt, size int64) (string, error) {
	h := md5.New()
	buf := make([]byte, 1024)
	offset := int64(0)
	for i := -1; i <= 10; i++ {
		if i >= 0 {
			offset = 1024 << (2 * i)
		}
		if offset >= size {
			break
		}
		n, err := r.ReadAt(buf, offset)
		if n > 0 {
			h.Write(buf[:n])
		}
		if err != nil && err != io.EOF {
			return "", err
		}
		if n == 0 {
			break
		}
	}
	sum := h.Sum(nil)
	return hex.EncodeToString(sum[:]), nil
}

// ParseServerURL validates a kosync server URL a user typed into Settings.
func ParseServerURL(s string) (string, error) {
	u, err := url.Parse(s)
	if err != nil {
		return "", fmt.Errorf("kosync: invalid server URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("kosync: server URL must be http or https")
	}
	if u.Host == "" {
		return "", fmt.Errorf("kosync: server URL has no host")
	}
	return u.String(), nil
}
