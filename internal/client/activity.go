package client

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"time"
)

// Activity is one entry of the server's activity log, as GET /api/activity returns it.
type Activity struct {
	ID       int64     `json:"id"`
	At       time.Time `json:"at"`
	Kind     string    `json:"kind"`
	Actor    string    `json:"actor,omitempty"`
	PackID   string    `json:"pack_id,omitempty"`
	PackName string    `json:"pack_name,omitempty"`
	Version  int       `json:"version,omitempty"`
	PC       string    `json:"pc,omitempty"`
	Host     string    `json:"host,omitempty"`
	Text     string    `json:"text"`
	Added    []string  `json:"added,omitempty"`
	Removed  []string  `json:"removed,omitempty"`
}

// ListActivity returns the newest activity entries, newest first. A limit of 0
// asks for the server's default.
func (c *Client) ListActivity(ctx context.Context, limit int) ([]Activity, error) {
	path := "/api/activity"
	if limit > 0 {
		path += "?limit=" + strconv.Itoa(limit)
	}
	resp, err := c.do(ctx, http.MethodGet, path, nil, 0, "")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if err := checkStatus(resp, http.StatusOK); err != nil {
		return nil, err
	}
	var out []Activity
	return out, json.NewDecoder(resp.Body).Decode(&out)
}
