// Package server implements the Pack Share HTTP API: a content-addressed blob
// store plus versioned pack manifests, with a publish token guarding writes.
package server

import (
	"crypto/sha256"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const defaultMaxBlobSize = 512 << 20 // 512 MiB

// Config holds the settings for New.
type Config struct {
	// DataDir holds blobs/, packs/ and publish-token. Required.
	DataDir string
	// PublishToken, if set, is written to <DataDir>/publish-token and used.
	// If empty, the token is read from that file, or generated if it is missing.
	PublishToken string
	// Notifier is called after each successful publish. Optional.
	Notifier Notifier
	// Logger defaults to slog.Default().
	Logger *slog.Logger
	// MaxBlobSize caps one uploaded blob. Defaults to 512 MiB.
	MaxBlobSize int64
	// ReplicaOf, if set, makes this server a read-only backup of the primary
	// at that base URL (for example http://packshare.example.test:8765). Writes answer 503.
	// Mirror it with RunReplica.
	ReplicaOf string
	// ReplicaEvery is how often a replica syncs. Defaults to 5 minutes.
	ReplicaEvery time.Duration
}

// Server is an http.Handler serving the Pack Share API.
type Server struct {
	dir           string
	tokenDigest   [32]byte // sha256 of the publish token; compared in constant time
	notifier      Notifier
	log           *slog.Logger
	maxBlob       int64
	publishMu     sync.Mutex // serializes version assignment on publish
	reqMu         sync.Mutex // serializes publish-request writes and dedupe
	modsMu        sync.Mutex // serializes stored mod lists and their index
	hostMu        sync.Mutex // serializes host reports and their change records
	activityMu    sync.Mutex // serializes appends to, trims of and reads of the activity log
	communityMu   sync.Mutex // serializes read-modify-write of packs/<id>/community.json
	activityNext  int64      // id of the next activity entry
	activityLines int        // lines in the activity log
	now           func() time.Time
	mux           *http.ServeMux
	replicaOf     string // primary base URL; empty when this is not a replica
	replicaEvery  time.Duration
	replica       replicaState
}

// New prepares the data directory, loads or creates the publish token, and
// returns a ready Server.
func New(cfg Config) (*Server, error) {
	if cfg.DataDir == "" {
		return nil, errNoDataDir
	}
	log := cfg.Logger
	if log == nil {
		log = slog.Default()
	}
	token, err := loadOrCreateToken(cfg.DataDir, cfg.PublishToken, log)
	if err != nil {
		return nil, err
	}
	if err := ensureDirs(cfg.DataDir); err != nil {
		return nil, err
	}
	maxBlob := cfg.MaxBlobSize
	if maxBlob <= 0 {
		maxBlob = defaultMaxBlobSize
	}
	replicaOf, err := parseReplicaOf(cfg.ReplicaOf)
	if err != nil {
		return nil, err
	}
	every := cfg.ReplicaEvery
	if every <= 0 {
		every = defaultReplicaEvery
	}
	s := &Server{
		dir:          cfg.DataDir,
		tokenDigest:  sha256.Sum256([]byte(token)),
		notifier:     cfg.Notifier,
		log:          log,
		maxBlob:      maxBlob,
		now:          time.Now,
		mux:          http.NewServeMux(),
		replicaOf:    replicaOf,
		replicaEvery: every,
	}
	s.mux.HandleFunc("GET /api/packs", s.handleListPacks)
	s.mux.HandleFunc("GET /api/packs/{id}/versions", s.handleListVersions)
	s.mux.HandleFunc("GET /api/packs/{id}/versions/latest", s.handleGetLatest)
	s.mux.HandleFunc("GET /api/packs/{id}/versions/{n}", s.handleGetVersion)
	s.mux.HandleFunc("GET /api/packs/{id}/community", s.handleGetCommunity)
	s.mux.HandleFunc("GET /api/packs/{id}/changelog", s.handleGetChangelog)
	s.writeRoute("PUT /api/packs/{id}/description", s.handlePutDescription)
	s.writeRoute("POST /api/packs/{id}/comments", s.handlePostComment)
	s.writeRoute("DELETE /api/packs/{id}/comments/{cid}", s.handleDeleteComment)
	s.writeRoute("POST /api/packs/{id}/versions", s.handlePublish)
	s.writeRoute("DELETE /api/packs/{id}", s.handleUnsharePack)
	s.mux.HandleFunc("GET /api/unshared", s.handleListUnshared)
	s.mux.HandleFunc("GET /api/blobs/{sha}", s.handleGetBlob) // also serves HEAD
	s.writeRoute("POST /api/blobs/{sha}", s.handlePutBlob)
	s.writeRoute("PUT /api/pcs/{pc_id}", s.handlePutPC)
	s.writeRoute("PUT /api/pcs/{pc_id}/mods/{instance_key}", s.handlePutMods)
	s.mux.HandleFunc("GET /api/pcs/{pc_id}/mods/{instance_key}", s.handleGetMods)
	s.mux.HandleFunc("GET /api/pcs", s.handleListPCs)
	s.writeRoute("PUT /api/hosts/{host_id}", s.handlePutHost)
	s.mux.HandleFunc("GET /api/hosts", s.handleListHosts)
	s.writeRoute("POST /api/requests", s.handleCreateRequest)
	s.mux.HandleFunc("GET /api/requests", s.handleListRequests)
	s.writeRoute("PATCH /api/requests/{id}", s.handlePatchRequest)
	s.mux.HandleFunc("GET /api/replica", s.handleReplicaStatus)
	s.mux.HandleFunc("GET /api/activity", s.handleListActivity)
	next, lines, err := scanActivity(s.activityPath())
	if err != nil {
		return nil, err
	}
	s.activityNext, s.activityLines = next, lines
	return s, nil
}

// writeRoute registers a route that changes data. On a replica the route is
// wrapped so it answers 503 before any handler or auth check runs. This is the
// only place that enforces read-only mode.
func (s *Server) writeRoute(pattern string, h http.HandlerFunc) {
	if s.replicaOf != "" {
		h = refuseReplicaWrite
	}
	s.mux.HandleFunc(pattern, h)
}

// parseReplicaOf checks a primary base URL and returns it without a trailing slash.
// An empty string means this server is not a replica.
func parseReplicaOf(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("replica-of must be an http or https URL, got %q", raw)
	}
	return strings.TrimRight(raw, "/"), nil
}

// ServeHTTP makes Server an http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}
