package host

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Metrics is a snapshot of the server and the machine it runs on. Fields that
// could not be read are zero.
type Metrics struct {
	At                time.Time `json:"at"`
	Container         string    `json:"container"` // docker state: running, exited, absent
	Restarts          int       `json:"restarts"`  // docker restart count
	TPS               float64   `json:"tps"`
	ContainerMemBytes int64     `json:"container_mem_bytes"`
	MemTotalBytes     int64     `json:"mem_total_bytes"`
	MemAvailBytes     int64     `json:"mem_avail_bytes"`
	DiskFreeBytes     int64     `json:"disk_free_bytes"`
	DiskTotalBytes    int64     `json:"disk_total_bytes"`
	Load1             float64   `json:"load1"`
	TempC             float64   `json:"temp_c"`
	Players           []string  `json:"players"`        // nil when the list could not be read
	Paused            bool      `json:"paused"`         // asleep under auto-pause; uses almost no CPU
	FollowUpdates     bool      `json:"follow_updates"` // the pack follows new versions (not pinned)
}

// CollectMetrics gathers a snapshot. Each part is read on its own, so one
// failure does not hide the rest.
func (h *Host) CollectMetrics(ctx context.Context) Metrics {
	m := Metrics{At: h.now(), Container: "absent", Paused: h.Paused()}
	state, err := LoadState(h.stateFile())
	if err == nil && state.PackID != "" {
		m.FollowUpdates = h.FollowEnabled(state.PackID)
	}

	if out, err := h.Runner.Run(ctx, h.Cfg.Root, "docker", "inspect", "-f", "{{.State.Status}} {{.RestartCount}}", h.Cfg.ContainerName); err == nil {
		fields := strings.Fields(out)
		if len(fields) == 2 {
			m.Container = fields[0]
			m.Restarts, _ = strconv.Atoi(fields[1])
		}
	}
	if m.Container == "running" {
		if out, err := h.Runner.Run(ctx, h.Cfg.Root, "docker", "stats", "--no-stream", "--format", "{{.MemUsage}}", h.Cfg.ContainerName); err == nil {
			m.ContainerMemBytes = parseMemUsage(out)
		}
		if cmd := tpsCommand(state.Env["TYPE"]); cmd != "" {
			if out, err := h.rconCall(ctx, cmd); err == nil {
				m.TPS = parseTPS(out)
			}
		}
		if names, err := h.Players(ctx); err == nil {
			m.Players = names
		}
	}

	if b, err := os.ReadFile("/proc/meminfo"); err == nil {
		m.MemTotalBytes, m.MemAvailBytes = parseMemInfo(string(b))
	}
	if b, err := os.ReadFile("/proc/loadavg"); err == nil {
		m.Load1 = parseLoad1(string(b))
	}
	if total, free, ok := diskSpace(h.Cfg.Root); ok {
		m.DiskTotalBytes, m.DiskFreeBytes = total, free
	}
	m.TempC = readTemp("/sys/class/thermal")
	return m
}

// tpsCommand returns the RCON command that reports TPS for a loader type from
// the itzg TYPE variable. Fabric and Quilt have no built-in command, so it
// returns "" and the caller skips the call.
func tpsCommand(loaderType string) string {
	switch loaderType {
	case "NEOFORGE":
		return "neoforge tps"
	case "FORGE":
		return "forge tps"
	default:
		return ""
	}
}

var (
	// tpsRE matches the NeoForge "Overall: 20.000 TPS" line or the Forge
	// "Mean TPS: 20.000" figure, whichever comes first.
	tpsRE     = regexp.MustCompile(`Overall: ([0-9.]+) TPS|Mean TPS: ([0-9.]+)`)
	memRE     = regexp.MustCompile(`^\s*([0-9.]+)\s*([KMGT]?i?B)`)
	memLineRE = regexp.MustCompile(`(?m)^(MemTotal|MemAvailable):\s+(\d+)\s+kB`)
)

// parseTPS reads the ticks per second from the server's tps reply, in either
// the NeoForge or the Forge format.
func parseTPS(out string) float64 {
	m := tpsRE.FindStringSubmatch(out)
	if m == nil {
		return 0
	}
	num := m[1]
	if num == "" {
		num = m[2]
	}
	v, _ := strconv.ParseFloat(num, 64)
	return v
}

// parseMemUsage reads the first figure of docker's "5.37GiB / 15.02GiB".
func parseMemUsage(s string) int64 {
	m := memRE.FindStringSubmatch(s)
	if m == nil {
		return 0
	}
	v, _ := strconv.ParseFloat(m[1], 64)
	mult := map[string]float64{"B": 1, "KiB": 1 << 10, "MiB": 1 << 20, "GiB": 1 << 30, "TiB": 1 << 40,
		"KB": 1e3, "MB": 1e6, "GB": 1e9, "TB": 1e12}[m[2]]
	if mult == 0 {
		return 0
	}
	return int64(v * mult)
}

// parseMemInfo reads MemTotal and MemAvailable (kB) from /proc/meminfo.
func parseMemInfo(s string) (total, avail int64) {
	for _, m := range memLineRE.FindAllStringSubmatch(s, -1) {
		kb, _ := strconv.ParseInt(m[2], 10, 64)
		if m[1] == "MemTotal" {
			total = kb * 1024
		} else {
			avail = kb * 1024
		}
	}
	return total, avail
}

// parseLoad1 reads the one-minute load average from /proc/loadavg.
func parseLoad1(s string) float64 {
	f := strings.Fields(s)
	if len(f) == 0 {
		return 0
	}
	v, _ := strconv.ParseFloat(f[0], 64)
	return v
}

// diskSpace returns the size and free space of the file system holding dir.
func diskSpace(dir string) (total, free int64, ok bool) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, 0, false
	}
	bs := int64(st.Bsize)
	return int64(st.Blocks) * bs, int64(st.Bavail) * bs, true
}

// readTemp returns the highest thermal zone temperature in Celsius, or 0 if none can be read.
func readTemp(dir string) float64 {
	zones, err := filepath.Glob(filepath.Join(dir, "thermal_zone*", "temp"))
	if err != nil {
		return 0
	}
	var max float64
	for _, z := range zones {
		b, err := os.ReadFile(z)
		if err != nil {
			continue
		}
		v, err := strconv.ParseFloat(strings.TrimSpace(string(b)), 64)
		if err != nil {
			continue
		}
		if c := v / 1000; c > max {
			max = c
		}
	}
	return max
}

// Paused reports whether the server is asleep under auto-pause. The image writes
// the marker file into the data folder when it pauses and removes it on resume.
func (h *Host) Paused() bool {
	_, err := os.Stat(filepath.Join(h.dataDir(), ".paused"))
	return err == nil
}
