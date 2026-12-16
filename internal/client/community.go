package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// Description is a pack's free-text description, as the server stores it.
// At is nil when no description has been set.
type Description struct {
	Text string     `json:"text"`
	By   string     `json:"by"`
	At   *time.Time `json:"at"`
}

// Comment is one comment on a shared pack.
type Comment struct {
	ID     int64     `json:"id"`
	Author string    `json:"author"`
	Text   string    `json:"text"`
	At     time.Time `json:"at"`
}

// Community is what GET /api/packs/{id}/community returns: the pack's
// description and its comments, oldest first.
type Community struct {
	Description Description `json:"description"`
	Comments    []Comment   `json:"comments"`
}

// ChangeItem is a mod or resource file added or removed in a version.
type ChangeItem struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// ChangeUpdate is a mod or resource file whose contents changed between two versions.
type ChangeUpdate struct {
	Name string `json:"name"`
	From string `json:"from"`
	To   string `json:"to"`
}

// ChangelogEntry describes one version of a pack, computed by the server from
// the stored manifests. Changelog returns them newest first.
type ChangelogEntry struct {
	Version      int            `json:"version"`
	PublishedAt  time.Time      `json:"published_at"`
	PublishedBy  string         `json:"published_by"`
	Note         string         `json:"note"`
	Initial      bool           `json:"initial"`
	TotalFiles   int            `json:"total_files"`
	Added        []ChangeItem   `json:"added"`
	Removed      []ChangeItem   `json:"removed"`
	Updated      []ChangeUpdate `json:"updated"`
	OtherChanged int            `json:"other_changed"`
}

// descriptionBody is the body of PUT /api/packs/{id}/description.
type descriptionBody struct {
	Text   string `json:"text"`
	Author string `json:"author"`
}

// commentBody is the body of POST /api/packs/{id}/comments.
type commentBody struct {
	Text   string `json:"text"`
	Author string `json:"author"`
}

func packPath(packID string) string {
	return "/api/packs/" + url.PathEscape(packID)
}

// Community returns a shared pack's description and comments. A pack with
// nothing stored yet gives an empty description and no comments.
func (c *Client) Community(ctx context.Context, packID string) (Community, error) {
	resp, err := c.do(ctx, http.MethodGet, packPath(packID)+"/community", nil, 0, "")
	if err != nil {
		return Community{}, err
	}
	defer resp.Body.Close()
	if err := checkStatus(resp, http.StatusOK); err != nil {
		return Community{}, err
	}
	var out Community
	return out, json.NewDecoder(resp.Body).Decode(&out)
}

// SetDescription replaces a pack's description. An empty text clears it.
func (c *Client) SetDescription(ctx context.Context, packID, text, author string) (Description, error) {
	resp, err := c.sendJSON(ctx, http.MethodPut, packPath(packID)+"/description", descriptionBody{Text: text, Author: author})
	if err != nil {
		return Description{}, err
	}
	defer resp.Body.Close()
	if err := checkStatus(resp, http.StatusOK); err != nil {
		return Description{}, err
	}
	var out Description
	return out, json.NewDecoder(resp.Body).Decode(&out)
}

// AddComment posts a comment on a shared pack and returns it as stored.
func (c *Client) AddComment(ctx context.Context, packID, text, author string) (Comment, error) {
	resp, err := c.sendJSON(ctx, http.MethodPost, packPath(packID)+"/comments", commentBody{Text: text, Author: author})
	if err != nil {
		return Comment{}, err
	}
	defer resp.Body.Close()
	if err := checkStatus(resp, http.StatusCreated); err != nil {
		return Comment{}, err
	}
	var out Comment
	return out, json.NewDecoder(resp.Body).Decode(&out)
}

// DeleteComment removes one comment. A comment that does not exist gives an
// *Error with status 404.
func (c *Client) DeleteComment(ctx context.Context, packID string, id int64) error {
	path := packPath(packID) + "/comments/" + strconv.FormatInt(id, 10)
	resp, err := c.do(ctx, http.MethodDelete, path, nil, 0, "")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return checkStatus(resp, http.StatusNoContent)
}

// Changelog returns one entry per version of a shared pack, newest first.
func (c *Client) Changelog(ctx context.Context, packID string) ([]ChangelogEntry, error) {
	resp, err := c.do(ctx, http.MethodGet, packPath(packID)+"/changelog", nil, 0, "")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if err := checkStatus(resp, http.StatusOK); err != nil {
		return nil, err
	}
	var out []ChangelogEntry
	return out, json.NewDecoder(resp.Body).Decode(&out)
}
