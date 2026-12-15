package desktop

import (
	"context"
	"encoding/json"
	"net/http"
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

// HostEvent is one alert from a host.
type HostEvent struct {
	ID   int       `json:"id"`
	At   time.Time `json:"at"`
	Kind string    `json:"kind"`
	Text string    `json:"text"`
}

// hostWatch keeps the latest metrics per host and the newest alert each host has
// already shown, so each alert is announced once.
type hostWatch struct {
	mu      sync.Mutex
	metrics map[string]HostMetrics
	seen    map[string]int
	online  map[string]bool
}

func (s *Service) hostMetricsFor(hostID string) *HostMetrics {
	s.hw.mu.Lock()
	defer s.hw.mu.Unlock()
	if m, ok := s.hw.metrics[hostID]; ok {
		return &m
	}
	return nil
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
	for _, e := range events {
		if e.ID > s.hw.seen[hostID] {
			s.hw.seen[hostID] = e.ID
		}
		if known {
			announce = append(announce, name+": "+e.Text)
		}
	}
	s.hw.mu.Unlock()
	for _, text := range announce {
		s.notify(text)
	}
}
