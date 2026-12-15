package desktop

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strconv"
	"sync"
	"time"
)

// hostWatchEvery is how often the PC app asks each host for metrics and alerts.
const hostWatchEvery = 30 * time.Second

// HostMetrics is a host's latest sample, for the gauges.
type HostMetrics struct {
	At                time.Time `json:"at"`
	Container         string    `json:"container"`
	Restarts          int       `json:"restarts"`
	TPS               float64   `json:"tps"`
	ContainerMemBytes int64     `json:"container_mem_bytes"`
	MemTotalBytes     int64     `json:"mem_total_bytes"`
	MemAvailBytes     int64     `json:"mem_avail_bytes"`
	DiskFreeBytes     int64     `json:"disk_free_bytes"`
	DiskTotalBytes    int64     `json:"disk_total_bytes"`
	Load1             float64   `json:"load1"`
	TempC             float64   `json:"temp_c"`
	Paused            bool      `json:"paused"`
	FollowUpdates     bool      `json:"follow_updates"`
}

// HostEvent is one alert or action from a host. Kind "action" is a write a PC
// asked for; Actor names that PC.
type HostEvent struct {
	ID    int       `json:"id"`
	At    time.Time `json:"at"`
	Kind  string    `json:"kind"`
	Actor string    `json:"actor,omitempty"`
	Text  string    `json:"text"`
}

// hostFeedMax is how many recent events are kept per host for the server feed.
const hostFeedMax = 50

// hostWatch keeps the latest metrics per host, the newest alert each host has
// already shown so each alert is announced once, and each host's recent events.
type hostWatch struct {
	mu      sync.Mutex
	metrics map[string]HostMetrics
	seen    map[string]int
	online  map[string]bool
	events  map[string][]HostEvent // newest first, at most hostFeedMax
}

func (s *Service) hostMetricsFor(hostID string) *HostMetrics {
	s.hw.mu.Lock()
	defer s.hw.mu.Unlock()
	if m, ok := s.hw.metrics[hostID]; ok {
		return &m
	}
	return nil
}

// hostEventsFor returns a copy of a host's recent events, newest first.
func (s *Service) hostEventsFor(hostID string) []HostEvent {
	s.hw.mu.Lock()
	defer s.hw.mu.Unlock()
	return append([]HostEvent(nil), s.hw.events[hostID]...)
}

// mergeHostEvents adds the incoming events that cur does not have yet, and returns
// the new feed (newest first, capped at hostFeedMax) with the events that were
// added, in the order they came.
func mergeHostEvents(cur, incoming []HostEvent) (feed, added []HostEvent) {
	have := make(map[int]bool, len(cur)+len(incoming))
	for _, e := range cur {
		have[e.ID] = true
	}
	for _, e := range incoming {
		if !have[e.ID] {
			have[e.ID] = true
			added = append(added, e)
		}
	}
	feed = append(append([]HostEvent(nil), cur...), added...)
	sort.SliceStable(feed, func(i, j int) bool { return feed[i].ID > feed[j].ID })
	if len(feed) > hostFeedMax {
		feed = feed[:hostFeedMax]
	}
	return feed, added
}

// watchHosts polls the online hosts until ctx is done.
func (s *Service) watchHosts(ctx context.Context) {
	t := time.NewTicker(hostWatchEvery)
	defer t.Stop()
	for {
		s.pollHosts(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// pollHosts fetches metrics and new alerts from each online host once, and
// announces a host that stops reporting. The first poll of a host only records
// its current alerts, so old ones are not announced.
func (s *Service) pollHosts(ctx context.Context) {
	recs, err := s.cli.ListHosts(ctx)
	if err != nil {
		return
	}
	for _, rec := range recs {
		online := time.Since(rec.LastSeen) < hostOnlineFor
		s.hw.mu.Lock()
		was, known := s.hw.online[rec.HostID]
		s.hw.online[rec.HostID] = online
		s.hw.mu.Unlock()
		if !online {
			if known && was {
				s.notify(rec.Name + " has stopped reporting. Is the machine on?")
			}
			continue
		}
		s.pollHost(ctx, rec.HostID, rec.Name)
	}
}

func (s *Service) pollHost(ctx context.Context, hostID, name string) {
	rec, err := s.hostTarget(ctx, hostID)
	if err != nil {
		return
	}
	if resp, err := s.callHost(ctx, rec, http.MethodGet, "/api/metrics", nil, "", false, hostHTTP); err == nil {
		var m HostMetrics
		if resp.StatusCode == http.StatusOK && json.NewDecoder(resp.Body).Decode(&m) == nil {
			s.hw.mu.Lock()
			s.hw.metrics[hostID] = m
			s.hw.mu.Unlock()
		}
		resp.Body.Close()
	}

	s.hw.mu.Lock()
	since, known := s.hw.seen[hostID]
	s.hw.mu.Unlock()
	resp, err := s.callHost(ctx, rec, http.MethodGet, "/api/events?since="+strconv.Itoa(since), nil, "", false, hostHTTP)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	var events []HostEvent
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&events) != nil {
		return
	}
	var announce []string
	s.hw.mu.Lock()
	// Only events newer than the newest one seen so far are new. Older ones that
	// have left the feed must not come back as news.
	var fresh []HostEvent
	for _, e := range events {
		if e.ID > s.hw.seen[hostID] {
			fresh = append(fresh, e)
			s.hw.seen[hostID] = e.ID
		}
	}
	feed, added := mergeHostEvents(s.hw.events[hostID], fresh)
	s.hw.events[hostID] = feed
	// The first poll fills the feed but announces nothing. Actions are not
	// announced: they would notify every PC, including the one that asked.
	if known {
		for _, e := range added {
			if e.Kind == "action" {
				continue
			}
			announce = append(announce, name+": "+e.Text)
		}
	}
	s.hw.mu.Unlock()
	for _, text := range announce {
		s.notify(text)
	}
}
