package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/ccblaisdell/modpack-sync/internal/client"
	"github.com/ccblaisdell/modpack-sync/internal/manifest"
)

const defaultReplicaEvery = 5 * time.Minute

// replicaReadOnlyMsg is the body of the 503 that a replica sends for any write.
const replicaReadOnlyMsg = "This is a read-only backup of the Pack Share server. The main server is not reachable right now, so publishing and other changes have to wait."

// replicaState is what GET /api/replica reports about the last sync.
type replicaState struct {
	mu       sync.Mutex
	lastSync time.Time // zero until a sync fully succeeds
	lastErr  string    // error from the most recent attempt, empty on success
}

// replicaStatus is the body of GET /api/replica.
type replicaStatus struct {
	Primary   string     `json:"primary"`
	LastSync  *time.Time `json:"last_sync"`
	LastError string     `json:"last_error"`
	Packs     int        `json:"packs"`
}

// refuseReplicaWrite answers a write on a replica with 503.
func refuseReplicaWrite(w http.ResponseWriter, r *http.Request) {
	writeError(w, http.StatusServiceUnavailable, replicaReadOnlyMsg)
}

// RunReplica mirrors the primary now and then every ReplicaEvery, until ctx is
// done. It returns at once if this server is not a replica. Errors are logged
// and the loop goes on.
func (s *Server) RunReplica(ctx context.Context) {
	if s.replicaOf == "" {
		return
	}
	ticker := time.NewTicker(s.replicaEvery)
	defer ticker.Stop()
	for {
		s.replicaTick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// replicaTick runs one sync and logs the outcome. A panic is logged too, so a
// bad response from the primary cannot stop the replica.
func (s *Server) replicaTick(ctx context.Context) {
	defer func() {
		if p := recover(); p != nil {
			s.log.Error("replica sync panicked", "panic", p)
			s.recordReplica(fmt.Errorf("sync panicked: %v", p))
		}
	}()
	if err := s.SyncReplica(ctx); err != nil {
		s.log.Error("replica sync failed", "primary", s.replicaOf, "err", err)
		return
	}
	s.log.Info("replica synced", "primary", s.replicaOf)
}

// SyncReplica mirrors the primary once and records the result for GET /api/replica.
// Work on one pack or PC that fails is skipped; the returned error joins them all.
func (s *Server) SyncReplica(ctx context.Context) error {
	if s.replicaOf == "" {
		return errors.New("this server is not a replica")
	}
	err := s.syncReplica(ctx)
	s.recordReplica(err)
	return err
}

func (s *Server) recordReplica(err error) {
	s.replica.mu.Lock()
	defer s.replica.mu.Unlock()
	if err == nil {
		s.replica.lastSync = time.Now().UTC().Truncate(time.Second)
		s.replica.lastErr = ""
		return
	}
	s.replica.lastErr = err.Error()
}

func (s *Server) syncReplica(ctx context.Context) error {
	c := client.New(s.replicaOf, "")

	packs, err := c.ListPacks(ctx)
	if err != nil {
		return fmt.Errorf("listing packs: %w", err)
	}
	var errs []error
	remote := make(map[string]bool, len(packs))
	for _, p := range packs {
		if !manifest.ValidPackID(p.PackID) {
			errs = append(errs, fmt.Errorf("primary listed invalid pack id %q", p.PackID))
			continue
		}
		remote[p.PackID] = true
		if err := s.mirrorPack(ctx, c, p.PackID); err != nil {
			errs = append(errs, fmt.Errorf("pack %s: %w", p.PackID, err))
			continue
		}
		if err := s.mirrorCommunity(ctx, c, p.PackID); err != nil {
			errs = append(errs, fmt.Errorf("community of pack %s: %w", p.PackID, err))
		}
	}

	// A pack the primary no longer lists was unshared there. Unshare it here too.
	local, err := s.localPackIDs()
	if err != nil {
		errs = append(errs, err)
	}
	for _, id := range local {
		if remote[id] {
			continue
		}
		if err := s.unshareMirrored(id); err != nil {
			errs = append(errs, fmt.Errorf("unsharing pack %s: %w", id, err))
		}
	}

	if err := s.mirrorPCs(ctx, c); err != nil {
		errs = append(errs, err)
	}
	if err := s.mirrorHosts(ctx, c); err != nil {
		errs = append(errs, err)
	}
	if err := s.mirrorActivity(ctx, c); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// mirrorPack stores every version of a pack that is not stored yet, oldest first.
// It stops at the first failed version, so a later sync retries from there.
func (s *Server) mirrorPack(ctx context.Context, c *client.Client, id string) error {
	versions, err := c.PackVersions(ctx, id)
	if err != nil {
		return err
	}
	sort.Slice(versions, func(i, j int) bool { return versions[i].Version < versions[j].Version })
	for _, v := range versions {
		if _, err := os.Stat(filepath.Join(s.packDir(id), fmt.Sprintf("%d.json", v.Version))); err == nil {
			continue
		}
		m, err := c.Manifest(ctx, id, v.Version)
		if err != nil {
			return fmt.Errorf("version %d: %w", v.Version, err)
		}
		if err := s.mirrorVersion(ctx, c, id, v.Version, m); err != nil {
			return fmt.Errorf("version %d: %w", v.Version, err)
		}
	}
	return nil
}

// mirrorVersion fetches the blobs a manifest needs and then writes the manifest.
// The manifest is written last, so a failed blob leaves no partial version behind.
func (s *Server) mirrorVersion(ctx context.Context, c *client.Client, id string, n int, m manifest.Manifest) error {
	if m.PackID != id || m.Version != n {
		return fmt.Errorf("primary sent pack %q version %d, want %q version %d", m.PackID, m.Version, id, n)
	}
	sizes := make(map[string]int64, len(m.Files))
	for _, f := range m.Files {
		if !manifest.ValidSHA256(f.SHA256) || f.Size < 0 {
			return fmt.Errorf("file %q has an invalid sha256 or size", f.Path)
		}
		if prev, ok := sizes[f.SHA256]; ok && prev != f.Size {
			return fmt.Errorf("sha256 %s is listed with two sizes", f.SHA256)
		}
		sizes[f.SHA256] = f.Size
	}
	for sha, size := range sizes {
		if _, err := os.Stat(s.blobPath(sha)); err == nil {
			continue
		}
		if err := s.mirrorBlob(ctx, c, sha, size); err != nil {
			return fmt.Errorf("blob %s: %w", sha, err)
		}
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.packDir(id), 0o755); err != nil {
		return err
	}
	return writeFileAtomic(s.packDir(id), fmt.Sprintf("%d.json", n), data, 0o644)
}

// mirrorBlob downloads one blob and stores it only if its size and SHA-256 match.
// The download is piped straight into storeBlob, which does the checks.
func (s *Server) mirrorBlob(ctx context.Context, c *client.Client, sha string, size int64) error {
	pr, pw := io.Pipe()
	go func() {
		pw.CloseWithError(c.FetchBlob(ctx, sha, pw))
	}()
	_, err := s.storeBlob(sha, pr, size)
	pr.CloseWithError(err) // unblocks the download if storing stopped early
	return err
}

// localPackIDs lists the valid pack folders under packs/.
func (s *Server) localPackIDs() ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(s.dir, "packs"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, e := range entries {
		if e.IsDir() && manifest.ValidPackID(e.Name()) {
			ids = append(ids, e.Name())
		}
	}
	return ids, nil
}

// unshareMirrored moves a pack out of packs/ the same way the unshare handler
// does, by calling unsharePack directly. No notification is sent: the primary
// already sent one.
func (s *Server) unshareMirrored(id string) error {
	s.publishMu.Lock()
	defer s.publishMu.Unlock()
	_, err := s.unsharePack(id, time.Now())
	return err
}

// mirrorPCs stores each PC record from the primary, overwriting the local copy.
// Mod lists are not mirrored.
func (s *Server) mirrorPCs(ctx context.Context, c *client.Client) error {
	pcs, err := c.ListPCs(ctx)
	if err != nil {
		return fmt.Errorf("listing PCs: %w", err)
	}
	for _, pc := range pcs {
		if !manifest.ValidPCID(pc.PCID) {
			continue
		}
		data, err := json.MarshalIndent(pc, "", "  ")
		if err != nil {
			return err
		}
		if err := writeFileAtomic(filepath.Join(s.dir, "pcs"), pc.PCID+".json", data, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// mirrorHosts stores each host record from the primary, overwriting the local copy.
func (s *Server) mirrorHosts(ctx context.Context, c *client.Client) error {
	hosts, err := c.ListHosts(ctx)
	if err != nil {
		return fmt.Errorf("listing hosts: %w", err)
	}
	for _, h := range hosts {
		if !manifest.ValidPackID(h.HostID) {
			continue
		}
		data, err := json.MarshalIndent(h, "", "  ")
		if err != nil {
			return err
		}
		if err := writeFileAtomic(filepath.Join(s.dir, "hosts"), h.HostID+".json", data, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// handleReplicaStatus reports the replica's last sync. A server that is not a
// replica has no such status, so it answers 404.
func (s *Server) handleReplicaStatus(w http.ResponseWriter, r *http.Request) {
	if s.replicaOf == "" {
		writeError(w, http.StatusNotFound, "this server is not a replica")
		return
	}
	s.replica.mu.Lock()
	var lastSync *time.Time
	if !s.replica.lastSync.IsZero() {
		t := s.replica.lastSync
		lastSync = &t
	}
	lastErr := s.replica.lastErr
	s.replica.mu.Unlock()

	ids, err := s.localPackIDs()
	if err != nil {
		s.serverError(w, err)
		return
	}
	packs := 0
	for _, id := range ids {
		n, err := s.latestVersion(id)
		if err != nil {
			s.serverError(w, err)
			return
		}
		if n > 0 {
			packs++
		}
	}
	writeJSON(w, http.StatusOK, replicaStatus{
		Primary:   s.replicaOf,
		LastSync:  lastSync,
		LastError: lastErr,
		Packs:     packs,
	})
}

// fetchCommunity reads a pack's description and comments from the primary. It
// returns errNoPack if the primary does not have the pack.
func fetchCommunity(ctx context.Context, c *client.Client, id string) (Community, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+"/api/packs/"+id+"/community", nil)
	if err != nil {
		return Community{}, err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return Community{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return Community{}, errNoPack
	}
	if resp.StatusCode != http.StatusOK {
		return Community{}, fmt.Errorf("primary answered %d for the community file", resp.StatusCode)
	}
	var out Community
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&out); err != nil {
		return Community{}, err
	}
	if out.Comments == nil {
		out.Comments = []Comment{}
	}
	return out, nil
}

// mirrorCommunity replaces the local description and comments of a pack with the
// primary's. A pack that is gone on either side is skipped; the unshare sync handles it.
func (s *Server) mirrorCommunity(ctx context.Context, c *client.Client, id string) error {
	remote, err := fetchCommunity(ctx, c, id)
	if errors.Is(err, errNoPack) {
		return nil
	}
	if err != nil {
		return err
	}
	next := int64(1)
	for _, cm := range remote.Comments {
		next = max(next, cm.ID+1)
	}
	cf := communityFile{Community: remote, NextCommentID: next}
	err = s.updateCommunity(id, func(local *communityFile) error {
		*local = cf
		return nil
	})
	if errors.Is(err, errNoPack) {
		return nil
	}
	return err
}
