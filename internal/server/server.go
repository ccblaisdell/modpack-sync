// Package server implements the Pack Share HTTP API: a content-addressed blob
// store plus versioned pack manifests, with a publish token guarding writes.
package server

import (
	"crypto/sha256"
	"log/slog"
	"net/http"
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
}

// Server is an http.Handler serving the Pack Share API.
type Server struct {
	dir         string
	tokenDigest [32]byte // sha256 of the publish token; compared in constant time
	notifier    Notifier
	log         *slog.Logger
	maxBlob     int64
	publishMu   sync.Mutex // serializes version assignment on publish
	reqMu       sync.Mutex // serializes publish-request writes and dedupe
	modsMu      sync.Mutex // serializes stored mod lists and their index
	now         func() time.Time
	mux         *http.ServeMux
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
	s := &Server{
		dir:         cfg.DataDir,
		tokenDigest: sha256.Sum256([]byte(token)),
		notifier:    cfg.Notifier,
		log:         log,
		maxBlob:     maxBlob,
		now:         time.Now,
		mux:         http.NewServeMux(),
	}
	s.mux.HandleFunc("GET /api/packs", s.handleListPacks)
	s.mux.HandleFunc("GET /api/packs/{id}/versions", s.handleListVersions)
	s.mux.HandleFunc("GET /api/packs/{id}/versions/latest", s.handleGetLatest)
	s.mux.HandleFunc("GET /api/packs/{id}/versions/{n}", s.handleGetVersion)
	s.mux.HandleFunc("POST /api/packs/{id}/versions", s.handlePublish)
	s.mux.HandleFunc("DELETE /api/packs/{id}", s.handleUnsharePack)
	s.mux.HandleFunc("GET /api/unshared", s.handleListUnshared)
	s.mux.HandleFunc("GET /api/blobs/{sha}", s.handleGetBlob) // also serves HEAD
	s.mux.HandleFunc("POST /api/blobs/{sha}", s.handlePutBlob)
	s.mux.HandleFunc("PUT /api/pcs/{pc_id}", s.handlePutPC)
	s.mux.HandleFunc("PUT /api/pcs/{pc_id}/mods/{instance_key}", s.handlePutMods)
	s.mux.HandleFunc("GET /api/pcs/{pc_id}/mods/{instance_key}", s.handleGetMods)
	s.mux.HandleFunc("GET /api/pcs", s.handleListPCs)
	s.mux.HandleFunc("PUT /api/hosts/{host_id}", s.handlePutHost)
	s.mux.HandleFunc("GET /api/hosts", s.handleListHosts)
	s.mux.HandleFunc("POST /api/requests", s.handleCreateRequest)
	s.mux.HandleFunc("GET /api/requests", s.handleListRequests)
	s.mux.HandleFunc("PATCH /api/requests/{id}", s.handlePatchRequest)
	return s, nil
}

// ServeHTTP makes Server an http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}
