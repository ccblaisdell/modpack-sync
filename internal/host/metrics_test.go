package host

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestParseTPS(t *testing.T) {
	if v := parseTPS("Overall: 20.000 TPS (1.087 ms/tick)\n"); v != 20 {
		t.Errorf("tps = %v", v)
	}
	if v := parseTPS("Overall: Mean tick time: 2.345 ms. Mean TPS: 20.000\n"); v != 20 {
		t.Errorf("forge tps = %v", v)
	}
	if v := parseTPS("no such thing"); v != 0 {
		t.Errorf("unknown tps = %v", v)
	}
}

func TestTPSCommand(t *testing.T) {
	cases := map[string]string{
		"NEOFORGE": "neoforge tps",
		"FORGE":    "forge tps",
		"FABRIC":   "",
		"QUILT":    "",
		"":         "",
	}
	for loader, want := range cases {
		if got := tpsCommand(loader); got != want {
			t.Errorf("tpsCommand(%q) = %q, want %q", loader, got, want)
		}
	}
}

func TestParseMemUsage(t *testing.T) {
	if v := parseMemUsage("5.37GiB / 15.02GiB"); v < 5.7e9 || v > 5.8e9 {
		t.Errorf("mem = %d", v)
	}
	if v := parseMemUsage("512MiB / 1GiB"); v != 512<<20 {
		t.Errorf("mib = %d", v)
	}
	if v := parseMemUsage("junk"); v != 0 {
		t.Errorf("junk = %d", v)
	}
}

func TestParseMemInfoAndLoad(t *testing.T) {
	total, avail := parseMemInfo("MemTotal:       16000000 kB\nMemFree: 1 kB\nMemAvailable:    8000000 kB\n")
	if total != 16000000*1024 || avail != 8000000*1024 {
		t.Errorf("meminfo = %d %d", total, avail)
	}
	if v := parseLoad1("0.52 0.40 0.31 1/300 999\n"); v != 0.52 {
		t.Errorf("load = %v", v)
	}
}

func TestReadTempTakesHighestZone(t *testing.T) {
	dir := t.TempDir()
	for name, v := range map[string]string{"thermal_zone0": "66000\n", "thermal_zone1": "33200\n"} {
		os.MkdirAll(filepath.Join(dir, name), 0o755)
		os.WriteFile(filepath.Join(dir, name, "temp"), []byte(v), 0o644)
	}
	if v := readTemp(dir); v != 66 {
		t.Errorf("temp = %v, want 66", v)
	}
}

func TestCollectMetricsWhenContainerAbsent(t *testing.T) {
	run := &fakeRunner{inspectErr: os.ErrNotExist}
	h := &Host{Cfg: DefaultConfig(t.TempDir()), Runner: run}
	m := h.CollectMetrics(context.Background())
	if m.Container != "absent" || m.TPS != 0 {
		t.Errorf("metrics = %+v", m)
	}
	if m.DiskTotalBytes == 0 {
		t.Error("disk space not read")
	}
}
