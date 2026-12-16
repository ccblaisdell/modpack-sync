package desktop

import (
	"context"
	"net"
	"net/url"
	"time"

	"github.com/ccblaisdell/modpack-sync/internal/launcher"
	"github.com/ccblaisdell/modpack-sync/internal/mcservers"
)

// hostServerPort is the Minecraft port the family servers listen on.
const hostServerPort = "25565"

// hostEntry is one Minecraft host as it goes into an instance's server list.
type hostEntry struct {
	name string // the host's name, as the server reports it
	addr string // the address players type
}

// hostServerAddr is the address players type to reach a host: the host's
// machine on the Minecraft port, the same address the Hosts list shows. It
// reports false when the URL has no hostname.
func hostServerAddr(rawURL string) (string, bool) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Hostname() == "" {
		return "", false
	}
	return net.JoinHostPort(u.Hostname(), hostServerPort), true
}

// ensureHostServers makes sure every instance that is not running lists each
// recently seen Minecraft host, so the host shows on the Multiplayer screen even
// when LAN discovery misses it. Entries are added or re-addressed, never removed.
// Problems are logged, but they never stop the sync pass.
func (s *Service) ensureHostServers(ctx context.Context) {
	if !s.opts.Config.AddHostServersEnabled() {
		return
	}
	recs, err := s.cli.ListHosts(ctx)
	if err != nil {
		return // the sync pass has already reported an unreachable server
	}
	var entries []hostEntry
	for _, rec := range recs {
		if time.Since(rec.LastSeen) >= hostOnlineFor {
			continue
		}
		addr, ok := hostServerAddr(rec.URL)
		if !ok {
			continue
		}
		entries = append(entries, hostEntry{name: rec.Name, addr: addr})
	}
	if len(entries) == 0 {
		return
	}
	for _, l := range s.opts.Launchers() {
		insts, err := l.Instances()
		if err != nil {
			continue // localInstances already reports this
		}
		for _, inst := range insts {
			if ctx.Err() != nil {
				return
			}
			// A running game reads servers.dat when it starts and may rewrite
			// it when it quits, so leave it alone.
			running, err := s.opts.Running(inst.Dir)
			if err != nil || running {
				continue
			}
			s.addHostServersTo(inst, entries)
		}
	}
}

// addHostServersTo adds each host to one instance's server list.
func (s *Service) addHostServersTo(inst launcher.Instance, entries []hostEntry) {
	label := inst.Launcher + "/" + inst.Name
	for _, e := range entries {
		changed, err := mcservers.EnsureServer(inst.Dir, e.name, e.addr)
		if err != nil {
			s.logHostServerError(inst.Dir, label, err)
			return
		}
		if changed {
			s.opts.Logger.Info("added server to the multiplayer list", "instance", label, "server", e.name, "address", e.addr)
		}
	}
	s.hsMu.Lock()
	delete(s.hsErrs, inst.Dir)
	s.hsMu.Unlock()
}

// logHostServerError logs an error for an instance, but only when it differs
// from the one last logged for that instance, so it does not repeat every pass.
func (s *Service) logHostServerError(dir, label string, err error) {
	msg := err.Error()
	s.hsMu.Lock()
	prev, seen := s.hsErrs[dir]
	s.hsErrs[dir] = msg
	s.hsMu.Unlock()
	if !seen || prev != msg {
		s.opts.Logger.Warn("cannot add the family server to the multiplayer list", "instance", label, "err", err)
	}
}
