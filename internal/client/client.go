// Package client is the HTTP client for the Pack Share server API.
package client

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
	"unicode"

	"github.com/ccblaisdell/modpack-sync/internal/manifest"
)

// PackSummary is one entry of GET /api/packs.
type PackSummary struct {
	PackID        string          `json:"pack_id"`
	Name          string          `json:"name"`
	Launcher      string          `json:"launcher"`
	LatestVersion int             `json:"latest_version"`
	Note          string          `json:"note"`
	PublishedBy   string          `json:"published_by"`
	PublishedAt   time.Time       `json:"published_at"`
	Minecraft     string          `json:"minecraft"`
	Loader        manifest.Loader `json:"loader"`
}

// Unshared is one entry of GET /api/unshared, and the answer to Unshare.
type Unshared struct {
	PackID     string    `json:"pack_id"`
	Name       string    `json:"name"`
	Launcher   string    `json:"launcher"`
	UnsharedAt time.Time `json:"unshared_at"`
}

// PCHeader is the request header that names the PC (or host) a request comes from.
// The server records it as the actor of an activity entry.
const PCHeader = "X-PackShare-PC"

// MaxNameLen is the longest PC name the server keeps for a request header.
const MaxNameLen = 60

// CleanName makes s safe to send as a PC name header: control and other
// non-printable characters are dropped, surrounding spaces are trimmed, and the
// result is cut to MaxNameLen characters.
func CleanName(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return -1
	}, s)
	s = strings.TrimSpace(s)
	if rs := []rune(s); len(rs) > MaxNameLen {
		s = strings.TrimSpace(string(rs[:MaxNameLen]))
	}
	return s
}

// Client talks to one Pack Share server. Token is only needed for writes.
type Client struct {
	BaseURL string
	Token   string
	// PCName, if set, is sent as the PCHeader on every request.
	PCName string
	HTTP   *http.Client
}

// New returns a client for baseURL, for example http://192.168.1.2:8765.
func New(baseURL, token string) *Client {
	// The default transport keeps only 2 idle connections per host, which would
	// close and reopen connections constantly when files download in parallel.
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.MaxIdleConnsPerHost = 16
	return &Client{
		BaseURL: strings.TrimRight(baseURL, "/"),
		Token:   token,
		HTTP:    &http.Client{Timeout: 10 * time.Minute, Transport: tr},
	}
}

// Error is a non-2xx response from the server.
type Error struct {
	Status int
	Msg    string
}

func (e *Error) Error() string {
	return fmt.Sprintf("server returned %d: %s", e.Status, e.Msg)
}

func (c *Client) do(ctx context.Context, method, path string, body io.Reader, size int64, contentType string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, body)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.ContentLength = size
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	if name := CleanName(c.PCName); name != "" {
		req.Header.Set(PCHeader, name)
	}
	return c.HTTP.Do(req)
}

// checkStatus turns a non-2xx response into an *Error and drains the body.
func checkStatus(resp *http.Response, ok ...int) error {
	for _, code := range ok {
		if resp.StatusCode == code {
			return nil
		}
	}
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	msg := strings.TrimSpace(string(data))
	var parsed struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(data, &parsed) == nil && parsed.Error != "" {
		msg = parsed.Error
	}
	return &Error{Status: resp.StatusCode, Msg: msg}
}

// ListPacks returns every pack with its latest version.
func (c *Client) ListPacks(ctx context.Context) ([]PackSummary, error) {
	resp, err := c.do(ctx, http.MethodGet, "/api/packs", nil, 0, "")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if err := checkStatus(resp, http.StatusOK); err != nil {
		return nil, err
	}
	var out []PackSummary
	return out, json.NewDecoder(resp.Body).Decode(&out)
}

// LatestManifest returns the newest manifest of a pack.
func (c *Client) LatestManifest(ctx context.Context, packID string) (manifest.Manifest, error) {
	resp, err := c.do(ctx, http.MethodGet, "/api/packs/"+url.PathEscape(packID)+"/versions/latest", nil, 0, "")
	if err != nil {
		return manifest.Manifest{}, err
	}
	defer resp.Body.Close()
	if err := checkStatus(resp, http.StatusOK); err != nil {
		return manifest.Manifest{}, err
	}
	var m manifest.Manifest
	return m, json.NewDecoder(resp.Body).Decode(&m)
}

// Manifest returns one version of a pack.
func (c *Client) Manifest(ctx context.Context, packID string, version int) (manifest.Manifest, error) {
	path := "/api/packs/" + url.PathEscape(packID) + "/versions/" + strconv.Itoa(version)
	resp, err := c.do(ctx, http.MethodGet, path, nil, 0, "")
	if err != nil {
		return manifest.Manifest{}, err
	}
	defer resp.Body.Close()
	if err := checkStatus(resp, http.StatusOK); err != nil {
		return manifest.Manifest{}, err
	}
	var m manifest.Manifest
	return m, json.NewDecoder(resp.Body).Decode(&m)
}

// HasBlob reports whether the server already stores the blob (HEAD request).
func (c *Client) HasBlob(ctx context.Context, sha string) (bool, error) {
	resp, err := c.do(ctx, http.MethodHead, "/api/blobs/"+sha, nil, 0, "")
	if err != nil {
		return false, err
	}
	resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		return true, nil
	case http.StatusNotFound:
		return false, nil
	default:
		return false, checkStatus(resp, http.StatusOK)
	}
}

// UploadBlob sends size bytes from r as the blob sha. The server verifies the hash.
func (c *Client) UploadBlob(ctx context.Context, sha string, r io.Reader, size int64) error {
	resp, err := c.do(ctx, http.MethodPost, "/api/blobs/"+sha, r, size, "application/octet-stream")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return checkStatus(resp, http.StatusCreated, http.StatusOK)
}

// FetchBlob writes the blob sha to w.
func (c *Client) FetchBlob(ctx context.Context, sha string, w io.Writer) error {
	resp, err := c.do(ctx, http.MethodGet, "/api/blobs/"+sha, nil, 0, "")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if err := checkStatus(resp, http.StatusOK); err != nil {
		return err
	}
	_, err = io.Copy(w, resp.Body)
	return err
}

// Publish sends a manifest as the next version of its pack and returns the
// stored manifest, with the version number and publish time the server assigned.
func (c *Client) Publish(ctx context.Context, m manifest.Manifest) (manifest.Manifest, error) {
	data, err := json.Marshal(m)
	if err != nil {
		return manifest.Manifest{}, err
	}
	resp, err := c.do(ctx, http.MethodPost, "/api/packs/"+url.PathEscape(m.PackID)+"/versions",
		bytes.NewReader(data), int64(len(data)), "application/json")
	if err != nil {
		return manifest.Manifest{}, err
	}
	defer resp.Body.Close()
	if err := checkStatus(resp, http.StatusCreated); err != nil {
		return manifest.Manifest{}, err
	}
	var stored manifest.Manifest
	return stored, json.NewDecoder(resp.Body).Decode(&stored)
}

// Unshare stops sharing a pack. The server keeps its data, so the pack is gone
// from ListPacks but can be published again under the same ID.
func (c *Client) Unshare(ctx context.Context, packID string) (Unshared, error) {
	resp, err := c.do(ctx, http.MethodDelete, "/api/packs/"+url.PathEscape(packID), nil, 0, "")
	if err != nil {
		return Unshared{}, err
	}
	defer resp.Body.Close()
	if err := checkStatus(resp, http.StatusOK); err != nil {
		return Unshared{}, err
	}
	var out Unshared
	return out, json.NewDecoder(resp.Body).Decode(&out)
}

// ListUnshared returns the packs unshared in the last 30 days, newest first.
func (c *Client) ListUnshared(ctx context.Context) ([]Unshared, error) {
	resp, err := c.do(ctx, http.MethodGet, "/api/unshared", nil, 0, "")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if err := checkStatus(resp, http.StatusOK); err != nil {
		return nil, err
	}
	var out []Unshared
	return out, json.NewDecoder(resp.Body).Decode(&out)
}
