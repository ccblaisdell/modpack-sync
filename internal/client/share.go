package client

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"time"

	"github.com/ccblaisdell/modpack-sync/internal/modinfo"
)

// Request statuses, as the server stores them.
const (
	RequestPending    = "pending"
	RequestPublishing = "publishing"
	RequestDone       = "done"
	RequestFailed     = "failed"
)

// PCInstance is one instance on a PC, as the PC reports it to the server.
type PCInstance struct {
	Launcher         string     `json:"launcher"`
	Name             string     `json:"name"`
	Minecraft        string     `json:"minecraft"`
	Loader           string     `json:"loader"`
	LoaderVersion    string     `json:"loader_version"`
	PackID           string     `json:"pack_id,omitempty"`
	InstalledVersion int        `json:"installed_version,omitempty"`
	Modified         time.Time  `json:"modified"`
	ModsCount        int        `json:"mods_count"`
	ModsHash         string     `json:"mods_hash,omitempty"`
	ModsStoredHash   string     `json:"mods_stored_hash,omitempty"`
	LastPlayed       *time.Time `json:"last_played,omitempty"`
	Created          *time.Time `json:"created,omitempty"`
	Worlds           int        `json:"worlds"`
	SizeBytes        int64      `json:"size_bytes"`
	MemoryMB         int        `json:"memory_mb,omitempty"`
}

// PCInventory is the body of PUT /api/pcs/{pc_id}: a PC's name and instances.
type PCInventory struct {
	PCName     string       `json:"pc_name"`
	AppVersion string       `json:"app_version"`
	Instances  []PCInstance `json:"instances"`
}

// PC is one entry of GET /api/pcs.
type PC struct {
	PCID       string       `json:"pc_id"`
	PCName     string       `json:"pc_name"`
	LastSeen   time.Time    `json:"last_seen"`
	AppVersion string       `json:"app_version"`
	Instances  []PCInstance `json:"instances"`
}

// ShareRequest asks one PC to publish one of its instances. It is what
// GET /api/requests returns, and what POST /api/requests answers with.
type ShareRequest struct {
	ID          string    `json:"id"`
	PCID        string    `json:"pc_id"`
	Instance    string    `json:"instance"`
	Note        string    `json:"note"`
	RequestedBy string    `json:"requested_by"`
	Status      string    `json:"status"`
	Message     string    `json:"message,omitempty"`
	PackID      string    `json:"pack_id,omitempty"`
	Version     int       `json:"version,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// NewShareRequest is the body of POST /api/requests.
type NewShareRequest struct {
	PCID        string `json:"pc_id"`
	Instance    string `json:"instance"`
	Note        string `json:"note"`
	RequestedBy string `json:"requested_by"`
}

// RequestPatch is the body of PATCH /api/requests/{id}.
type RequestPatch struct {
	Status  string `json:"status"`
	Message string `json:"message,omitempty"`
	PackID  string `json:"pack_id,omitempty"`
	Version int    `json:"version,omitempty"`
}

// sendJSON sends v as a JSON body. The response is returned for the caller to check.
func (c *Client) sendJSON(ctx context.Context, method, path string, v any) (*http.Response, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return c.do(ctx, method, path, bytes.NewReader(data), int64(len(data)), "application/json")
}

// PutPC sends this PC's inventory. The server stamps it as seen now, and answers
// with the record it stored, including each instance's ModsStoredHash.
func (c *Client) PutPC(ctx context.Context, pcID string, inv PCInventory) (PC, error) {
	resp, err := c.sendJSON(ctx, http.MethodPut, "/api/pcs/"+url.PathEscape(pcID), inv)
	if err != nil {
		return PC{}, err
	}
	defer resp.Body.Close()
	if err := checkStatus(resp, http.StatusOK); err != nil {
		return PC{}, err
	}
	var out PC
	return out, json.NewDecoder(resp.Body).Decode(&out)
}

// PutPCMods stores one instance's mod list on the server.
func (c *Client) PutPCMods(ctx context.Context, pcID, instanceKey string, body ModsBody) error {
	resp, err := c.sendJSON(ctx, http.MethodPut,
		"/api/pcs/"+url.PathEscape(pcID)+"/mods/"+url.PathEscape(instanceKey), body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return checkStatus(resp, http.StatusOK)
}

// GetPCMods returns the mod list a PC last sent for one instance. A list that
// was never sent gives an *Error with status 404.
func (c *Client) GetPCMods(ctx context.Context, pcID, instanceKey string) (ModsBody, error) {
	resp, err := c.do(ctx, http.MethodGet,
		"/api/pcs/"+url.PathEscape(pcID)+"/mods/"+url.PathEscape(instanceKey), nil, 0, "")
	if err != nil {
		return ModsBody{}, err
	}
	defer resp.Body.Close()
	if err := checkStatus(resp, http.StatusOK); err != nil {
		return ModsBody{}, err
	}
	var out ModsBody
	return out, json.NewDecoder(resp.Body).Decode(&out)
}

// ModsBody is a mod list as the server stores it: the list's hash and its entries.
type ModsBody struct {
	ModsHash string        `json:"mods_hash"`
	Mods     []modinfo.Mod `json:"mods"`
}

// VersionSummary is one entry of GET /api/packs/{id}/versions.
type VersionSummary struct {
	Version     int       `json:"version"`
	PublishedAt time.Time `json:"published_at"`
	PublishedBy string    `json:"published_by"`
	Note        string    `json:"note"`
	Files       int       `json:"files"`
}

// PackVersions lists every version of a pack, newest first, without file lists.
func (c *Client) PackVersions(ctx context.Context, packID string) ([]VersionSummary, error) {
	resp, err := c.do(ctx, http.MethodGet, "/api/packs/"+url.PathEscape(packID)+"/versions", nil, 0, "")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if err := checkStatus(resp, http.StatusOK); err != nil {
		return nil, err
	}
	var out []VersionSummary
	return out, json.NewDecoder(resp.Body).Decode(&out)
}

// ListPCs returns every PC that has reported, by name.
func (c *Client) ListPCs(ctx context.Context) ([]PC, error) {
	resp, err := c.do(ctx, http.MethodGet, "/api/pcs", nil, 0, "")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if err := checkStatus(resp, http.StatusOK); err != nil {
		return nil, err
	}
	var out []PC
	return out, json.NewDecoder(resp.Body).Decode(&out)
}

// CreateRequest asks a PC to publish one of its instances. If that PC already
// has a pending or publishing request for the instance, the existing one comes back.
func (c *Client) CreateRequest(ctx context.Context, in NewShareRequest) (ShareRequest, error) {
	resp, err := c.sendJSON(ctx, http.MethodPost, "/api/requests", in)
	if err != nil {
		return ShareRequest{}, err
	}
	defer resp.Body.Close()
	if err := checkStatus(resp, http.StatusOK, http.StatusCreated); err != nil {
		return ShareRequest{}, err
	}
	var out ShareRequest
	return out, json.NewDecoder(resp.Body).Decode(&out)
}

// ListRequests returns requests from the last 7 days, newest first. An empty
// pcID lists every PC's requests.
func (c *Client) ListRequests(ctx context.Context, pcID string) ([]ShareRequest, error) {
	path := "/api/requests"
	if pcID != "" {
		path += "?pc_id=" + url.QueryEscape(pcID)
	}
	resp, err := c.do(ctx, http.MethodGet, path, nil, 0, "")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if err := checkStatus(resp, http.StatusOK); err != nil {
		return nil, err
	}
	var out []ShareRequest
	return out, json.NewDecoder(resp.Body).Decode(&out)
}

// PatchRequest updates a request's status, and its pack and version when it is done.
func (c *Client) PatchRequest(ctx context.Context, id string, p RequestPatch) (ShareRequest, error) {
	resp, err := c.sendJSON(ctx, http.MethodPatch, "/api/requests/"+url.PathEscape(id), p)
	if err != nil {
		return ShareRequest{}, err
	}
	defer resp.Body.Close()
	if err := checkStatus(resp, http.StatusOK); err != nil {
		return ShareRequest{}, err
	}
	var out ShareRequest
	return out, json.NewDecoder(resp.Body).Decode(&out)
}
