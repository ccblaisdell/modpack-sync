package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Access is who is whitelisted, opped and banned on the server.
type Access struct {
	Whitelist []string `json:"whitelist"`
	Ops       []string `json:"ops"`
	Banned    []string `json:"banned"`
}

var playerNameRE = regexp.MustCompile(`^[A-Za-z0-9_]{1,16}$`)

// accessCommands maps each change to the server command that makes it. The server
// writes its own JSON files, so the host never edits them.
var accessCommands = map[string]string{
	"whitelist_add":    "whitelist add %s",
	"whitelist_remove": "whitelist remove %s",
	"op":               "op %s",
	"deop":             "deop %s",
	"ban":              "ban %s",
	"pardon":           "pardon %s",
}

// readNames returns the "name" fields of one of the server's JSON lists.
func readNames(file string) ([]string, error) {
	b, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return []string{}, nil
	}
	if err != nil {
		return nil, err
	}
	var entries []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(b, &entries); err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Base(file), err)
	}
	out := []string{}
	for _, e := range entries {
		if e.Name != "" {
			out = append(out, e.Name)
		}
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i]) < strings.ToLower(out[j]) })
	return out, nil
}

// ListAccess reads the whitelist, ops and bans from the server's data folder.
func (h *Host) ListAccess() (Access, error) {
	var a Access
	var err error
	if a.Whitelist, err = readNames(filepath.Join(h.dataDir(), "whitelist.json")); err != nil {
		return a, err
	}
	if a.Ops, err = readNames(filepath.Join(h.dataDir(), "ops.json")); err != nil {
		return a, err
	}
	if a.Banned, err = readNames(filepath.Join(h.dataDir(), "banned-players.json")); err != nil {
		return a, err
	}
	return a, nil
}

// ChangeAccess runs one whitelist, op or ban change on the running server. The
// server must be running, since the change goes through its console.
func (h *Host) ChangeAccess(ctx context.Context, action, name string) (string, error) {
	tmpl, ok := accessCommands[action]
	if !ok {
		return "", fmt.Errorf("unknown action %q", action)
	}
	if !playerNameRE.MatchString(name) {
		return "", errors.New("a Minecraft name is 1-16 letters, digits or _")
	}
	return h.rconCall(ctx, fmt.Sprintf(tmpl, name))
}
