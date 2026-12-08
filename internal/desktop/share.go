package desktop

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ccblaisdell/modpack-sync/internal/client"
	"github.com/ccblaisdell/modpack-sync/internal/launcher"
)

// AppVersion is reported to the server with the PC's inventory. It matches the
// Pack Share server add-on's release, since both ship from this repository.
const AppVersion = "0.3.0"

// onlineWithin is how recently a PC must have reported to count as on.
const onlineWithin = 3 * time.Minute

// requestEvery is how often this PC looks for publish requests from other PCs.
const requestEvery = 10 * time.Second

// staleAfter is how long a request may stay "publishing" before it is taken to
// have been cut short. Requests run one at a time, so this only happens after a restart.
const staleAfter = 5 * time.Minute

// maxFailureMessage keeps a failure message short enough for a card.
const maxFailureMessage = 300

// PCView is another PC on the Pack Share page: its instances, and whether it is on.
type PCView struct {
	PCID       string           `json:"pc_id"`
	Name       string           `json:"name"`
	LastSeen   time.Time        `json:"last_seen"`
	Online     bool             `json:"online"`
	AppVersion string           `json:"app_version,omitempty"`
	Instances  []RemoteInstance `json:"instances"`
}

// RemoteInstance is one instance on another PC. Shared is true when its pack is
// on the server now.
type RemoteInstance struct {
	Launcher         string    `json:"launcher"`
	Name             string    `json:"name"`
	Instance         string    `json:"instance"` // "<launcher>/<name>"
	Minecraft        string    `json:"minecraft"`
	Loader           string    `json:"loader"`
	LoaderVersion    string    `json:"loader_version"`
	Modified         time.Time `json:"modified"`
	ModsCount        int       `json:"mods_count"`
	PackID           string    `json:"pack_id,omitempty"`
	Shared           bool      `json:"shared"`
	PublishedVersion int       `json:"published_version,omitempty"`
}

// pcViews turns the server's PC list into the other PCs, with shared flags taken
// from the pack list. This PC is left out.
func (s *Service) pcViews(pcs []client.PC, latest map[string]client.PackSummary, now time.Time) []PCView {
	out := []PCView{}
	for _, p := range pcs {
		if p.PCID == s.opts.Config.PCID {
			continue
		}
		v := PCView{
			PCID:       p.PCID,
			Name:       p.PCName,
			LastSeen:   p.LastSeen,
			Online:     now.Sub(p.LastSeen) < onlineWithin,
			AppVersion: p.AppVersion,
			Instances:  []RemoteInstance{},
		}
		for _, in := range p.Instances {
			ri := RemoteInstance{
				Launcher:      in.Launcher,
				Name:          in.Name,
				Instance:      in.Launcher + "/" + in.Name,
				Minecraft:     in.Minecraft,
				Loader:        in.Loader,
				LoaderVersion: in.LoaderVersion,
				Modified:      in.Modified,
				ModsCount:     in.ModsCount,
				PackID:        in.PackID,
			}
			if pk, ok := latest[in.PackID]; ok && in.PackID != "" {
				ri.Shared = true
				ri.PublishedVersion = pk.LatestVersion
			}
			v.Instances = append(v.Instances, ri)
		}
		out = append(out, v)
	}
	return out
}

// inventory describes this PC's instances, for the server's PC list.
func (s *Service) inventory() client.PCInventory {
	insts := s.localInstances(s.opts.Launchers(), nil)
	out := make([]client.PCInstance, 0, len(insts))
	for _, v := range insts {
		out = append(out, client.PCInstance{
			Launcher:      v.Launcher,
			Name:          v.Name,
			Minecraft:     v.Minecraft,
			Loader:        v.LoaderType,
			LoaderVersion: v.LoaderVersion,
			PackID:        v.PackID,
			Modified:      v.Modified,
			ModsCount:     countMods(v.dir),
		})
	}
	return client.PCInventory{PCName: s.opts.Config.PCName, AppVersion: AppVersion, Instances: out}
}

// countMods counts the .jar files in an instance's mods folder. Disabled jars do not count.
func countMods(instDir string) int {
	if instDir == "" {
		return 0
	}
	entries, err := os.ReadDir(filepath.Join(instDir, "mods"))
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(strings.ToLower(e.Name()), ".jar") {
			n++
		}
	}
	return n
}

// pushInventory sends this PC's instances to the server, so other PCs can see
// them and ask for a publish. It does nothing on a PC without a publish token.
func (s *Service) pushInventory(ctx context.Context) {
	if s.opts.Config.PublishToken == "" || s.opts.Config.PCID == "" {
		return
	}
	inv := s.inventory()
	pctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := s.cli.PutPC(pctx, s.opts.Config.PCID, inv); err != nil {
		s.opts.Logger.Warn("cannot send this PC's packs to the server", "err", err)
	}
}

// requestLoop looks for publish requests for this PC every few seconds, until ctx is done.
func (s *Service) requestLoop(ctx context.Context) {
	if s.opts.Config.PublishToken == "" || s.opts.Config.PCID == "" {
		return
	}
	ticker := time.NewTicker(requestEvery)
	defer ticker.Stop()
	for {
		s.checkRequests(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// checkRequests runs the pending publish requests for this PC, one at a time.
func (s *Service) checkRequests(ctx context.Context) {
	if s.opts.Config.PublishToken == "" || s.opts.Config.PCID == "" {
		return
	}
	lctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	reqs, err := s.cli.ListRequests(lctx, s.opts.Config.PCID)
	cancel()
	if err != nil {
		s.opts.Logger.Debug("cannot check for publish requests", "err", err)
		return
	}
	for _, r := range reqs {
		if ctx.Err() != nil {
			return
		}
		switch r.Status {
		case client.RequestPending:
			s.runRequest(ctx, r)
		case client.RequestPublishing:
			// This loop runs one request at a time, so a publishing request that
			// has sat this long was cut short by a restart.
			if time.Since(r.UpdatedAt) > staleAfter {
				s.finishRequest(ctx, r.ID, client.RequestPatch{
					Status:  client.RequestFailed,
					Message: "Interrupted before it finished. Try again.",
				})
			}
		}
	}
}

// runRequest publishes one requested instance and reports the outcome to the server.
func (s *Service) runRequest(ctx context.Context, r client.ShareRequest) {
	if _, err := s.cli.PatchRequest(ctx, r.ID, client.RequestPatch{Status: client.RequestPublishing}); err != nil {
		s.opts.Logger.Warn("cannot mark a publish request as started", "id", r.ID, "err", err)
		return
	}
	if _, err := launcher.Find(s.opts.Launchers(), r.Instance); err != nil {
		s.finishRequest(ctx, r.ID, client.RequestPatch{
			Status:  client.RequestFailed,
			Message: "This PC can no longer find " + r.Instance + ".",
		})
		return
	}
	res, err := s.Publish(ctx, PublishRequest{Instance: r.Instance, Note: r.Note})
	if err != nil {
		s.opts.Logger.Warn("publish request failed", "id", r.ID, "instance", r.Instance, "err", err)
		msg := err.Error()
		if len(msg) > maxFailureMessage {
			msg = msg[:maxFailureMessage]
		}
		s.finishRequest(ctx, r.ID, client.RequestPatch{Status: client.RequestFailed, Message: msg})
		return
	}
	s.finishRequest(ctx, r.ID, client.RequestPatch{
		Status:  client.RequestDone,
		PackID:  res.PackID,
		Version: res.Version,
	})
	who := r.RequestedBy
	if who == "" {
		who = "Someone"
	}
	s.notify(fmt.Sprintf("%s shared %s from this PC", who, res.Name))
}

// finishRequest reports a request's final status. A publish has already happened
// by now, so a failed report is retried a few times rather than dropped.
func (s *Service) finishRequest(ctx context.Context, id string, p client.RequestPatch) {
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
		}
		if _, err = s.cli.PatchRequest(ctx, id, p); err == nil {
			return
		}
	}
	s.opts.Logger.Warn("cannot report a publish request's result", "id", id, "err", err)
}

// RequestPublish asks another PC to publish one of its instances. The request
// is answered by that PC within about ten seconds, once it is on.
func (s *Service) RequestPublish(ctx context.Context, pcID, instance, note string) (client.ShareRequest, error) {
	if s.opts.Config.PublishToken == "" {
		return client.ShareRequest{}, errors.New("this PC has no publish token; add publish_token to config.json")
	}
	pcID = strings.TrimSpace(pcID)
	instance = strings.TrimSpace(instance)
	if pcID == "" || instance == "" {
		return client.ShareRequest{}, errors.New("pc_id and instance are required")
	}
	return s.cli.CreateRequest(ctx, client.NewShareRequest{
		PCID:        pcID,
		Instance:    instance,
		Note:        strings.TrimSpace(note),
		RequestedBy: s.opts.Config.PCName,
	})
}
