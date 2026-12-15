package host

import (
	"context"
	"fmt"
	"os/exec"
	"sort"
	"strconv"
	"strings"
)

// Runner runs an external command. The real one calls docker; tests use a fake.
type Runner interface {
	Run(ctx context.Context, dir, name string, args ...string) (string, error)
}

// ExecRunner runs commands with os/exec.
type ExecRunner struct{}

// Run executes name in dir and returns its combined output.
func (ExecRunner) Run(ctx context.Context, dir, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// JavaImageTag picks the itzg image that matches a Minecraft version. Java 21 is
// needed from 1.20.5, Java 17 from 1.18, and Java 8 before that.
func JavaImageTag(minecraft string) string {
	parts := strings.Split(minecraft, ".")
	if len(parts) < 2 {
		return "java21"
	}
	minor, err := strconv.Atoi(parts[1])
	if err != nil {
		return "java21"
	}
	patch := 0
	if len(parts) > 2 {
		patch, _ = strconv.Atoi(parts[2])
	}
	switch {
	case minor > 20, minor == 20 && patch >= 5:
		return "java21"
	case minor >= 18:
		return "java17"
	default:
		return "java8"
	}
}

// RenderCompose returns the compose file that runs one itzg container. env holds
// the loader and version settings from ItzgEnv. Keys are written in sorted order
// so the file only changes when the settings do.
func RenderCompose(cfg Config, env map[string]string) string {
	all := map[string]string{
		"MEMORY":      cfg.Memory,
		"ONLINE_MODE": "TRUE",
		"ENABLE_RCON": "true",
		// Sleep the server after 10 minutes with nobody online. A player who connects wakes it.
		"ENABLE_AUTOPAUSE":      "true",
		"AUTOPAUSE_TIMEOUT_EST": "600",
		"RCON_PASSWORD_FILE":    "/run/secrets/rcon",
	}
	for k, v := range env {
		all[k] = v
	}
	keys := make([]string, 0, len(all))
	for k := range all {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var b strings.Builder
	b.WriteString("# Written by packshare-host. Edit the pack, not this file.\n")
	b.WriteString("services:\n")
	b.WriteString("  mc:\n")
	fmt.Fprintf(&b, "    image: itzg/minecraft-server:%s\n", JavaImageTag(env["VERSION"]))
	fmt.Fprintf(&b, "    container_name: %s\n", cfg.ContainerName)
	b.WriteString("    restart: unless-stopped\n")
	// A modded world can take longer than Docker's default 10 seconds to save on stop.
	// The default kill would cut the save off and risk corrupting the world.
	b.WriteString("    stop_grace_period: 2m\n")
	b.WriteString("    stdin_open: true\n")
	b.WriteString("    tty: true\n")
	b.WriteString("    ports:\n")
	fmt.Fprintf(&b, "      - \"%d:25565\"\n", cfg.Port)
	// RCON stays on this machine: the host agent talks to it, nothing else does.
	fmt.Fprintf(&b, "      - \"127.0.0.1:%d:25575\"\n", cfg.RCONPort)
	b.WriteString("    environment:\n")
	for _, k := range keys {
		fmt.Fprintf(&b, "      %s: %s\n", k, strconv.Quote(all[k]))
	}
	b.WriteString("    volumes:\n")
	b.WriteString("      - ./data:/data\n")
	b.WriteString("      - ./rcon.password:/run/secrets/rcon:ro\n")
	return b.String()
}
