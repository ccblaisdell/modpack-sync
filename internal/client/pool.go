package client

import (
	"context"
	"errors"
	"io"
	"sync"
	"time"

	"github.com/ccblaisdell/modpack-sync/internal/manifest"
)

// API is the set of server calls that sync and publish make. *Client and *Pool
// both implement it.
type API interface {
	ListPacks(ctx context.Context) ([]PackSummary, error)
	LatestManifest(ctx context.Context, packID string) (manifest.Manifest, error)
	HasBlob(ctx context.Context, sha string) (bool, error)
	UploadBlob(ctx context.Context, sha string, r io.Reader, size int64) error
	FetchBlob(ctx context.Context, sha string, w io.Writer) error
	Publish(ctx context.Context, m manifest.Manifest) (manifest.Manifest, error)
	Unshare(ctx context.Context, packID string) (Unshared, error)
	ListUnshared(ctx context.Context) ([]Unshared, error)
	PutPC(ctx context.Context, pcID string, inv PCInventory) (PC, error)
	PutPCMods(ctx context.Context, pcID, instanceKey string, body ModsBody) error
	GetPCMods(ctx context.Context, pcID, instanceKey string) (ModsBody, error)
	PackVersions(ctx context.Context, packID string) ([]VersionSummary, error)
	ListPCs(ctx context.Context) ([]PC, error)
	CreateRequest(ctx context.Context, in NewShareRequest) (ShareRequest, error)
	ListRequests(ctx context.Context, pcID string) ([]ShareRequest, error)
	PatchRequest(ctx context.Context, id string, p RequestPatch) (ShareRequest, error)
}

// Defaults for a Pool's timing.
const (
	DefaultProbeTimeout = 3 * time.Second
	DefaultRecheckEvery = 5 * time.Minute
)

// Pool sends each call to one of several servers: the primary first, then the
// fallbacks. The first server whose GET /api/packs answers in time is used until
// it fails. While on a fallback, the primary is probed again every RecheckEvery,
// so the pool moves back once the primary is reachable.
type Pool struct {
	// ProbeTimeout bounds each probe. Zero means DefaultProbeTimeout.
	ProbeTimeout time.Duration
	// RecheckEvery is how often the primary is probed while on a fallback. Zero means DefaultRecheckEvery.
	RecheckEvery time.Duration
	// Now is the clock. Nil means time.Now.
	Now func() time.Time

	clients []*Client

	mu      sync.Mutex
	cur     int       // index of the chosen server; -1 means choose again on the next call
	last    int       // index of the server used by the most recent call
	checked time.Time // when the primary or the choice was last probed
}

// NewPool returns a pool over servers, primary first. servers must not be empty.
func NewPool(servers []string, token string) *Pool {
	p := &Pool{cur: -1}
	for _, s := range servers {
		p.clients = append(p.clients, New(s, token))
	}
	return p
}

func (p *Pool) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

func (p *Pool) probeTimeout() time.Duration {
	if p.ProbeTimeout > 0 {
		return p.ProbeTimeout
	}
	return DefaultProbeTimeout
}

func (p *Pool) recheckEvery() time.Duration {
	if p.RecheckEvery > 0 {
		return p.RecheckEvery
	}
	return DefaultRecheckEvery
}

// SetPCName makes every server call carry this PC's name (see PCHeader). Call it
// before the pool is shared between goroutines.
func (p *Pool) SetPCName(name string) {
	for _, c := range p.clients {
		c.PCName = name
	}
}

// Active reports the URL of the server the latest call used, and whether that
// is a fallback rather than the primary.
func (p *Pool) Active() (url string, fallback bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.clients[p.last].BaseURL, p.last > 0
}

// probe reports whether base answers GET /api/packs with a valid pack list in time.
func (p *Pool) probe(ctx context.Context, c *Client) bool {
	pctx, cancel := context.WithTimeout(ctx, p.probeTimeout())
	defer cancel()
	_, err := c.ListPacks(pctx)
	return err == nil
}

// selectFirst probes the servers in priority order and returns the first that
// answers. It returns 0 when none did, so the call fails with a real error.
func (p *Pool) selectFirst(ctx context.Context) int {
	for i, c := range p.clients {
		if p.probe(ctx, c) {
			return i
		}
	}
	return 0
}

// pick returns the index and client to use for the next call.
func (p *Pool) pick(ctx context.Context) (int, *Client) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	switch {
	case p.cur < 0:
		p.cur = p.selectFirst(ctx)
		p.checked = now
	case p.cur > 0 && now.Sub(p.checked) >= p.recheckEvery():
		// On a fallback: see whether the primary is back.
		if p.probe(ctx, p.clients[0]) {
			p.cur = 0
		}
		p.checked = now
	}
	p.last = p.cur
	return p.cur, p.clients[p.cur]
}

// reset forgets the choice after server idx failed, so the next call probes again.
func (p *Pool) reset(idx int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cur == idx {
		p.cur = -1
	}
}

// unreachable reports whether err means the server did not answer, as opposed
// to answering with an error status, or the caller giving up.
func unreachable(ctx context.Context, err error) bool {
	if err == nil || ctx.Err() != nil {
		return false
	}
	var apiErr *Error
	return !errors.As(err, &apiErr)
}

// call runs fn on the chosen server. If the server could not be reached and
// retry is set, the pool probes again and runs fn once more on the new choice.
// retry must only be set when fn can run twice, so not for uploads or downloads.
func call[T any](ctx context.Context, p *Pool, retry bool, fn func(*Client) (T, error)) (T, error) {
	idx, c := p.pick(ctx)
	out, err := fn(c)
	if !unreachable(ctx, err) {
		return out, err
	}
	p.reset(idx)
	if !retry {
		return out, err
	}
	_, c = p.pick(ctx)
	return fn(c)
}

// ListPacks is Client.ListPacks on the chosen server.
func (p *Pool) ListPacks(ctx context.Context) ([]PackSummary, error) {
	return call(ctx, p, true, func(c *Client) ([]PackSummary, error) { return c.ListPacks(ctx) })
}

// LatestManifest is Client.LatestManifest on the chosen server.
func (p *Pool) LatestManifest(ctx context.Context, packID string) (manifest.Manifest, error) {
	return call(ctx, p, true, func(c *Client) (manifest.Manifest, error) { return c.LatestManifest(ctx, packID) })
}

// Manifest is Client.Manifest on the chosen server.
func (p *Pool) Manifest(ctx context.Context, packID string, version int) (manifest.Manifest, error) {
	return call(ctx, p, true, func(c *Client) (manifest.Manifest, error) { return c.Manifest(ctx, packID, version) })
}

// HasBlob is Client.HasBlob on the chosen server.
func (p *Pool) HasBlob(ctx context.Context, sha string) (bool, error) {
	return call(ctx, p, true, func(c *Client) (bool, error) { return c.HasBlob(ctx, sha) })
}

// UploadBlob is Client.UploadBlob on the chosen server. It is not retried, because r is read once.
func (p *Pool) UploadBlob(ctx context.Context, sha string, r io.Reader, size int64) error {
	_, err := call(ctx, p, false, func(c *Client) (struct{}, error) {
		return struct{}{}, c.UploadBlob(ctx, sha, r, size)
	})
	return err
}

// FetchBlob is Client.FetchBlob on the chosen server. It is not retried, because w may already have data.
func (p *Pool) FetchBlob(ctx context.Context, sha string, w io.Writer) error {
	_, err := call(ctx, p, false, func(c *Client) (struct{}, error) {
		return struct{}{}, c.FetchBlob(ctx, sha, w)
	})
	return err
}

// Publish is Client.Publish on the chosen server. It is not retried, so a
// version is never published twice.
func (p *Pool) Publish(ctx context.Context, m manifest.Manifest) (manifest.Manifest, error) {
	return call(ctx, p, false, func(c *Client) (manifest.Manifest, error) { return c.Publish(ctx, m) })
}

// Unshare is Client.Unshare on the chosen server.
func (p *Pool) Unshare(ctx context.Context, packID string) (Unshared, error) {
	return call(ctx, p, true, func(c *Client) (Unshared, error) { return c.Unshare(ctx, packID) })
}

// ListUnshared is Client.ListUnshared on the chosen server.
func (p *Pool) ListUnshared(ctx context.Context) ([]Unshared, error) {
	return call(ctx, p, true, func(c *Client) ([]Unshared, error) { return c.ListUnshared(ctx) })
}

// PutPC is Client.PutPC on the chosen server. Sending the same inventory twice is harmless, so it may retry.
func (p *Pool) PutPC(ctx context.Context, pcID string, inv PCInventory) (PC, error) {
	return call(ctx, p, true, func(c *Client) (PC, error) { return c.PutPC(ctx, pcID, inv) })
}

// PutPCMods is Client.PutPCMods on the chosen server. Storing the same list twice is harmless, so it may retry.
func (p *Pool) PutPCMods(ctx context.Context, pcID, instanceKey string, body ModsBody) error {
	_, err := call(ctx, p, true, func(c *Client) (struct{}, error) {
		return struct{}{}, c.PutPCMods(ctx, pcID, instanceKey, body)
	})
	return err
}

// GetPCMods is Client.GetPCMods on the chosen server.
func (p *Pool) GetPCMods(ctx context.Context, pcID, instanceKey string) (ModsBody, error) {
	return call(ctx, p, true, func(c *Client) (ModsBody, error) { return c.GetPCMods(ctx, pcID, instanceKey) })
}

// PackVersions is Client.PackVersions on the chosen server.
func (p *Pool) PackVersions(ctx context.Context, packID string) ([]VersionSummary, error) {
	return call(ctx, p, true, func(c *Client) ([]VersionSummary, error) { return c.PackVersions(ctx, packID) })
}

// ListPCs is Client.ListPCs on the chosen server.
func (p *Pool) ListPCs(ctx context.Context) ([]PC, error) {
	return call(ctx, p, true, func(c *Client) ([]PC, error) { return c.ListPCs(ctx) })
}

// CreateRequest is Client.CreateRequest on the chosen server. It returns the existing request for a duplicate, so it may retry.
func (p *Pool) CreateRequest(ctx context.Context, in NewShareRequest) (ShareRequest, error) {
	return call(ctx, p, true, func(c *Client) (ShareRequest, error) { return c.CreateRequest(ctx, in) })
}

// ListRequests is Client.ListRequests on the chosen server.
func (p *Pool) ListRequests(ctx context.Context, pcID string) ([]ShareRequest, error) {
	return call(ctx, p, true, func(c *Client) ([]ShareRequest, error) { return c.ListRequests(ctx, pcID) })
}

// PatchRequest is Client.PatchRequest on the chosen server. Setting the same status again is harmless, so it may retry.
func (p *Pool) PatchRequest(ctx context.Context, id string, rp RequestPatch) (ShareRequest, error) {
	return call(ctx, p, true, func(c *Client) (ShareRequest, error) { return c.PatchRequest(ctx, id, rp) })
}

// PutHost is Client.PutHost on the chosen server.
func (p *Pool) PutHost(ctx context.Context, hostID string, rep HostReport) (HostRecord, error) {
	return call(ctx, p, true, func(c *Client) (HostRecord, error) { return c.PutHost(ctx, hostID, rep) })
}

// ListActivity is Client.ListActivity on the chosen server.
func (p *Pool) ListActivity(ctx context.Context, limit int) ([]Activity, error) {
	return call(ctx, p, true, func(c *Client) ([]Activity, error) { return c.ListActivity(ctx, limit) })
}

// ListHosts is Client.ListHosts on the chosen server.
func (p *Pool) ListHosts(ctx context.Context) ([]HostRecord, error) {
	return call(ctx, p, true, func(c *Client) ([]HostRecord, error) { return c.ListHosts(ctx) })
}

// Community is Client.Community on the chosen server.
func (p *Pool) Community(ctx context.Context, packID string) (Community, error) {
	return call(ctx, p, true, func(c *Client) (Community, error) { return c.Community(ctx, packID) })
}

// SetDescription is Client.SetDescription on the chosen server. Setting the same text again is harmless, so it may retry.
func (p *Pool) SetDescription(ctx context.Context, packID, text, author string) (Description, error) {
	return call(ctx, p, true, func(c *Client) (Description, error) { return c.SetDescription(ctx, packID, text, author) })
}

// AddComment is Client.AddComment on the chosen server. It is not retried, so a comment is never posted twice.
func (p *Pool) AddComment(ctx context.Context, packID, text, author string) (Comment, error) {
	return call(ctx, p, false, func(c *Client) (Comment, error) { return c.AddComment(ctx, packID, text, author) })
}

// DeleteComment is Client.DeleteComment on the chosen server. Deleting twice only changes a 204 to a 404, so it may retry.
func (p *Pool) DeleteComment(ctx context.Context, packID string, id int64) error {
	_, err := call(ctx, p, true, func(c *Client) (struct{}, error) {
		return struct{}{}, c.DeleteComment(ctx, packID, id)
	})
	return err
}

// Changelog is Client.Changelog on the chosen server.
func (p *Pool) Changelog(ctx context.Context, packID string) ([]ChangelogEntry, error) {
	return call(ctx, p, true, func(c *Client) ([]ChangelogEntry, error) { return c.Changelog(ctx, packID) })
}
