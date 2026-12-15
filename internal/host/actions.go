package host

import (
	"context"
	"net/http"
	"path"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

// actorHeader names the PC whose app sent a request. The apps send it on every call.
const actorHeader = "X-PackShare-PC"

// defaultActor names a request that does not say which PC sent it.
const defaultActor = "someone"

const (
	maxActorChars   = 60
	maxNameChars    = 80
	maxCommandChars = 80
	maxErrorChars   = 100
)

// requestActor returns the PC named by the request, cleaned for the event feed.
func requestActor(r *http.Request) string {
	if a := cleanText(r.Header.Get(actorHeader), maxActorChars); a != "" {
		return a
	}
	return defaultActor
}

// cleanText trims s, drops characters that are not printable, and keeps at most limit characters.
func cleanText(s string, limit int) string {
	var b strings.Builder
	n := 0
	for _, r := range strings.TrimSpace(s) {
		if n == limit {
			break
		}
		if !unicode.IsPrint(r) {
			continue
		}
		b.WriteRune(r)
		n++
	}
	return strings.TrimSpace(b.String())
}

// fixed adapts an operation whose event text does not depend on its outcome.
func fixed(text string, fn func(context.Context) error) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) { return text, fn(ctx) }
}

// recordAction adds an "action" event for a write. text follows the actor's name,
// and " (failed: ...)" is appended when err is set.
func (a *Agent) recordAction(actor, text string, err error) {
	line := actor + " " + text
	if err != nil {
		line += " (failed: " + cleanText(err.Error(), maxErrorChars) + ")"
	}
	a.watch.noteAction(a.now(), actor, line)
}

// syncText names the pack a sync ran: its name and version from the state after
// the sync, or the pack ID when the state has no pack.
func syncText(packID string, s State) string {
	label := packID
	if s.PackID != "" {
		if s.Name != "" {
			label = cleanText(s.Name, maxNameChars)
		}
		if s.Version > 0 {
			label += " v" + strconv.Itoa(s.Version)
		}
	}
	return "ran " + label + " on the server"
}

// accessText is the event text for one whitelist, op or ban change.
func accessText(action, name string) string {
	switch action {
	case "whitelist_add":
		return "added " + name + " to the whitelist"
	case "whitelist_remove":
		return "removed " + name + " from the whitelist"
	case "op":
		return "made " + name + " an operator"
	case "deop":
		return "removed operator " + name
	case "ban":
		return "banned " + name
	case "pardon":
		return "unbanned " + name
	}
	return "changed access for " + name
}

// propertiesText lists the settings a change touched, sorted.
func propertiesText(values map[string]string) string {
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, cleanText(k, maxNameChars))
	}
	sort.Strings(keys)
	return "changed server settings: " + strings.Join(keys, ", ")
}

func scheduleText(s Schedule) string {
	if !s.Enabled {
		return "turned the daily restart off"
	}
	return "turned the daily restart on at " + cleanText(s.At, 5)
}

func followText(follow bool) string {
	if follow {
		return "set the server's pack to follow new versions"
	}
	return "pinned the server's pack"
}

func excludeText(rel string, excluded bool) string {
	jar := cleanText(path.Base(rel), maxNameChars)
	if excluded {
		return "excluded " + jar + " from the server"
	}
	return "included " + jar + " on the server"
}

func commandText(command string) string {
	return "ran a console command: " + cleanText(command, maxCommandChars)
}
