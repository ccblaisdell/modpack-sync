package host

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

// nbtHeader is a tag's type byte and name.
func nbtHeader(typ byte, name string) []byte {
	return append([]byte{typ, byte(len(name) >> 8), byte(len(name))}, name...)
}

func nbtIntTag(name string, v int32) []byte {
	return binary.BigEndian.AppendUint32(nbtHeader(nbtInt, name), uint32(v))
}

func nbtStringTag(name, v string) []byte {
	b := nbtHeader(nbtString, name)
	b = binary.BigEndian.AppendUint16(b, uint16(len(v)))
	return append(b, v...)
}

func nbtIntArrayTag(name string, vals ...int32) []byte {
	b := binary.BigEndian.AppendUint32(nbtHeader(nbtIntArray, name), uint32(len(vals)))
	for _, v := range vals {
		b = binary.BigEndian.AppendUint32(b, uint32(v))
	}
	return b
}

// nbtCompoundTag is a compound tag holding the given encoded tags.
func nbtCompoundTag(name string, fields ...[]byte) []byte {
	b := nbtHeader(nbtCompound, name)
	for _, f := range fields {
		b = append(b, f...)
	}
	return append(b, nbtEnd)
}

// nbtLegacySpawn is a root compound with Data.SpawnX/Y/Z, as up to Minecraft 1.21.8 wrote it.
func nbtLegacySpawn(x, y, z int32) []byte {
	return nbtCompoundTag("", nbtCompoundTag("Data",
		nbtIntTag("SpawnX", x), nbtIntTag("SpawnY", y), nbtIntTag("SpawnZ", z)))
}

// nbtPosSpawn is a root compound with Data.spawn.pos, as 1.21.9 and later write it.
func nbtPosSpawn(x, y, z int32) []byte {
	return nbtCompoundTag("", nbtCompoundTag("Data",
		nbtCompoundTag("spawn", nbtIntArrayTag("pos", x, y, z), nbtStringTag("dimension", "minecraft:overworld"))))
}

func gzipBytes(t *testing.T, raw []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	if _, err := gz.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// writeLevelDat writes raw as a gzip-compressed level.dat at p, making its folder.
func writeLevelDat(t *testing.T, p string, raw []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, gzipBytes(t, raw), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestReadSpawnLayouts(t *testing.T) {
	dir := t.TempDir()
	cases := map[string][]byte{
		"legacy": nbtLegacySpawn(-130, 70, 45),
		"pos":    nbtPosSpawn(-130, 70, 45),
	}
	for what, raw := range cases {
		p := filepath.Join(dir, what+".dat")
		writeLevelDat(t, p, raw)
		x, z, err := readSpawn(p)
		if err != nil {
			t.Errorf("%s: %v", what, err)
			continue
		}
		if x != -130 || z != 45 {
			t.Errorf("%s: spawn = %d %d, want -130 45", what, x, z)
		}
	}
}

func TestReadSpawnMissingPosition(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "level.dat")
	writeLevelDat(t, p, nbtCompoundTag("", nbtCompoundTag("Data", nbtIntTag("Version", 1))))
	if _, _, err := readSpawn(p); err == nil {
		t.Error("no spawn: want error")
	}
	if _, _, err := readSpawn(filepath.Join(dir, "absent.dat")); err == nil {
		t.Error("missing file: want error")
	}
}

// nestedCompounds is n compounds inside one another, with the innermost empty.
func nestedCompounds(n int) []byte {
	if n == 0 {
		return nbtCompoundTag("x")
	}
	return nbtCompoundTag("x", nestedCompounds(n-1))
}

func TestReadSpawnRejectsBadInput(t *testing.T) {
	badLength := append(nbtHeader(nbtCompound, ""), nbtHeader(nbtByteArray, "b")...)
	cases := map[string][]byte{
		"not gzip":               []byte("level.dat contents"),
		"root not a compound":    gzipBytes(t, nbtIntTag("", 5)),
		"root with unknown type": gzipBytes(t, []byte{99, 0, 0}),
		"too deep":               gzipBytes(t, nbtCompoundTag("", nestedCompounds(40))),
		"huge length":            gzipBytes(t, append(badLength, 0x7f, 0xff, 0xff, 0xff)),
		"negative length":        gzipBytes(t, append(append([]byte(nil), badLength...), 0xff, 0xff, 0xff, 0xff)),
		"list of ends":           gzipBytes(t, nbtCompoundTag("", append(nbtHeader(nbtList, "l"), nbtEnd, 0, 0, 0, 2))),
	}
	dir := t.TempDir()
	for what, data := range cases {
		p := filepath.Join(dir, "x.dat")
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, _, err := readSpawn(p); err == nil {
			t.Errorf("%s: want error", what)
		}
	}
}

// Every shorter prefix of a valid file is truncated, so it must fail, and none may panic.
func TestNBTTruncatedAndGarbageNeverPanic(t *testing.T) {
	raw := nbtPosSpawn(5, 64, 6)
	for n := 0; n < len(raw); n++ {
		if _, err := parseNBT(raw[:n]); err == nil {
			t.Errorf("prefix of %d bytes parsed without error", n)
		}
	}
	garbage := [][]byte{
		{0x0a, 0x00, 0x00, 0x0a, 0x00, 0x00, 0x09, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00},
		{0x0a, 0x00, 0x00, 0x0b, 0xff, 0xff, 0xff, 0xff},
		bytes.Repeat([]byte{0x0a, 0x7f, 0xff}, 50),
	}
	for i, g := range garbage {
		if _, err := parseNBT(g); err == nil {
			t.Errorf("garbage %d parsed without error", i)
		}
	}
}

func TestReadSpawnRejectsTruncatedGzip(t *testing.T) {
	gz := gzipBytes(t, nbtLegacySpawn(1, 2, 3))
	p := filepath.Join(t.TempDir(), "level.dat")
	if err := os.WriteFile(p, gz[:len(gz)/2], 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readSpawn(p); err == nil {
		t.Error("truncated gzip: want error")
	}
}
