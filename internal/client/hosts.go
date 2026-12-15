package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"time"
)

// HostReport is a Minecraft host's status, sent with PUT /api/hosts/{host_id}.
// URL is where PC apps reach the host's API.
type HostReport struct {
	Name      string `json:"name"`
	URL       string `json:"url"`
	State     string `json:"state"`
	Busy      string `json:"busy,omitempty"`
	LastError string `json:"last_error,omitempty"`
	PackID    string `json:"pack_id,omitempty"`
	Version   int    `json:"version,omitempty"`
	PackName  string `json:"pack_name,omitempty"`
	World     string `json:"world,omitempty"`
}

// HostRecord is one entry of GET /api/hosts.
type HostRecord struct {
	HostID   string    `json:"host_id"`
	LastSeen time.Time `json:"last_seen"`
	HostReport
}

// PutHost reports a host's status. The server stamps it as seen now.
func (c *Client) PutHost(ctx context.Context, hostID string, rep HostReport) (HostRecord, error) {
	resp, err := c.sendJSON(ctx, http.MethodPut, "/api/hosts/"+url.PathEscape(hostID), rep)
	if err != nil {
		return HostRecord{}, err
	}
	defer resp.Body.Close()
	if err := checkStatus(resp, http.StatusOK); err != nil {
		return HostRecord{}, err
	}
	var out HostRecord
	return out, json.NewDecoder(resp.Body).Decode(&out)
}

// ListHosts returns every host that has reported.
func (c *Client) ListHosts(ctx context.Context) ([]HostRecord, error) {
	resp, err := c.do(ctx, http.MethodGet, "/api/hosts", nil, 0, "")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if err := checkStatus(resp, http.StatusOK); err != nil {
		return nil, err
	}
	var out []HostRecord
	return out, json.NewDecoder(resp.Body).Decode(&out)
}
