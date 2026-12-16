package mcservers

import (
	"bytes"
	"encoding/binary"
	"reflect"
	"strings"
	"testing"
)

// Helpers that write NBT by hand, so the fixtures do not depend on the codec.

func nstr(s string) []byte { return append(binary.BigEndian.AppendUint16(nil, uint16(len(s))), s...) }

func named(typ byte, name string, payload ...[]byte) []byte {
	out := append([]byte{typ}, nstr(name)...)
	for _, p := range payload {
		out = append(out, p...)
	}
	return out
}

func i32(v int32) []byte { return binary.BigEndian.AppendUint32(nil, uint32(v)) }
func i64(v int64) []byte { return binary.BigEndian.AppendUint64(nil, uint64(v)) }

func cat(parts ...[]byte) []byte { return bytes.Join(parts, nil) }

// entry builds a server list entry (a compound body, ending with its end tag).
func entry(name, ip string, extra ...[]byte) []byte {
	return cat(append([][]byte{
		named(tagByte, "hidden", []byte{0}),
		named(tagString, "icon", nstr("data:image/png;base64,AAAA")),
		named(tagString, "ip", nstr(ip)),
		named(tagString, "name", nstr(name)),
	}, append(extra, []byte{tagEnd})...)...)
}

// fixture is a servers.dat as the game writes it: two servers with an icon, a
// hidden flag, unknown tags, and root tags after the list.
func fixture() []byte {
	first := entry("Family", "mc.example.test:25565",
		named(tagByte, "acceptTextures", []byte{1}),
		named(tagCompound, "extra", named(tagInt, "n", i32(7)), named(tagFloat, "f", i32(0x7fc00001)), []byte{tagEnd}),
	)
	second := cat(
		named(tagString, "name", nstr("Other")),
		named(tagString, "ip", nstr("other.test")),
		named(tagLong, "long", i64(-1234567890123)),
		[]byte{tagEnd},
	)
	return cat(
		[]byte{tagCompound}, nstr(""),
		[]byte{tagList}, nstr("servers"), []byte{tagCompound}, i32(2), first, second,
		named(tagInt, "DataVersion", i32(3955)),
		named(tagShort, "s", binary.BigEndian.AppendUint16(nil, 0xfffe)),
		named(tagDouble, "d", binary.BigEndian.AppendUint64(nil, 0x400921fb54442d18)),
		named(tagByteArray, "ba", i32(3), []byte{1, 2, 3}),
		named(tagIntArray, "ia", i32(2), i32(5), i32(-6)),
		named(tagLongArray, "la", i32(1), i64(9)),
		[]byte{tagEnd},
	)
}

func TestRoundTripIsByteIdentical(t *testing.T) {
	raw := fixture()
	f, err := parseNBT(raw)
	if err != nil {
		t.Fatal(err)
	}
	out, err := encodeNBT(f)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out, raw) {
		t.Fatalf("round trip changed the bytes:\n got %x\nwant %x", out, raw)
	}
}

func TestRoundTripKeepsOrderAndUnknownTags(t *testing.T) {
	f, err := parseNBT(fixture())
	if err != nil {
		t.Fatal(err)
	}
	var rootNames []string
	for _, tg := range f.root {
		rootNames = append(rootNames, tg.name)
	}
	if got, want := strings.Join(rootNames, ","), "servers,DataVersion,s,d,ba,ia,la"; got != want {
		t.Errorf("root tag order = %s, want %s", got, want)
	}
	servers := f.root[0].value.(list)
	first := servers.items[0].(compound)
	var names []string
	for _, tg := range first {
		names = append(names, tg.name)
	}
	if got, want := strings.Join(names, ","), "hidden,icon,ip,name,acceptTextures,extra"; got != want {
		t.Errorf("entry tag order = %s, want %s", got, want)
	}
	extra := first[5].value.(compound)
	if extra[1].value != uint32(0x7fc00001) {
		t.Errorf("float bits = %x, want 7fc00001", extra[1].value)
	}
}

func TestParseRejectsBadInput(t *testing.T) {
	good := fixture()
	cases := map[string][]byte{
		"empty":             {},
		"root not compound": cat([]byte{tagList}, nstr(""), []byte{tagEnd}),
		"trailing bytes":    append(append([]byte(nil), good...), 0),
		"unknown tag":       cat([]byte{tagCompound}, nstr(""), []byte{99}, nstr("x"), []byte{tagEnd}),
		"list end with elements": cat([]byte{tagCompound}, nstr(""),
			[]byte{tagList}, nstr("l"), []byte{tagEnd}, i32(2), []byte{tagEnd}),
		"list elem type unknown": cat([]byte{tagCompound}, nstr(""),
			[]byte{tagList}, nstr("l"), []byte{99}, i32(0), []byte{tagEnd}),
		"huge list count": cat([]byte{tagCompound}, nstr(""),
			[]byte{tagList}, nstr("l"), []byte{tagCompound}, i32(0x7fffffff), []byte{tagEnd}),
		"negative list count": cat([]byte{tagCompound}, nstr(""),
			[]byte{tagList}, nstr("l"), []byte{tagCompound}, i32(-1), []byte{tagEnd}),
		"byte array longer than the file": cat([]byte{tagCompound}, nstr(""),
			named(tagByteArray, "b", i32(1000), []byte{1}), []byte{tagEnd}),
		"int array count overflow": cat([]byte{tagCompound}, nstr(""),
			named(tagIntArray, "i", i32(0x40000000)), []byte{tagEnd}),
		"too deep": nested(maxDepth + 1),
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := parseNBT(raw); err == nil {
				t.Fatal("parseNBT succeeded, want an error")
			}
		})
	}
	// Every truncation of a good file is an error, never a panic.
	for n := 0; n < len(good); n++ {
		if _, err := parseNBT(good[:n]); err == nil {
			t.Fatalf("truncated to %d bytes parsed without error", n)
		}
	}
}

func TestDepthCapIsSixteen(t *testing.T) {
	if _, err := parseNBT(nested(maxDepth)); err != nil {
		t.Errorf("depth %d: %v", maxDepth, err)
	}
	if _, err := parseNBT(nested(maxDepth + 1)); err == nil {
		t.Errorf("depth %d parsed, want an error", maxDepth+1)
	}
}

// nested returns a root compound with levels compounds nested in it, one in another.
func nested(levels int) []byte {
	b := cat([]byte{tagCompound}, nstr(""))
	for i := 1; i < levels; i++ {
		b = append(b, named(tagCompound, "c")...)
	}
	return append(b, bytes.Repeat([]byte{tagEnd}, levels)...)
}

func TestMutatedInputNeverPanics(t *testing.T) {
	good := fixture()
	for i := range good {
		for _, v := range []byte{0x00, 0x7f, 0xff} {
			bad := append([]byte(nil), good...)
			bad[i] = v
			if f, err := parseNBT(bad); err == nil {
				if _, err := encodeNBT(f); err != nil {
					t.Fatalf("byte %d = %x parsed but would not encode: %v", i, v, err)
				}
			}
		}
	}
}

func TestEncodeRejectsWrongValueTypes(t *testing.T) {
	cases := map[string]compound{
		"int as string":  {{name: "a", typ: tagInt, value: "x"}},
		"list not list":  {{name: "a", typ: tagList, value: 3}},
		"unknown type":   {{name: "a", typ: 42, value: 3}},
		"list end items": {{name: "a", typ: tagList, value: list{elem: tagEnd, items: []any{int8(1)}}}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := encodeNBT(nbtFile{root: c}); err == nil {
				t.Fatal("encodeNBT succeeded, want an error")
			}
		})
	}
}

func TestEncodeDecodeValues(t *testing.T) {
	root := compound{
		{name: "b", typ: tagByte, value: int8(-3)},
		{name: "s", typ: tagShort, value: int16(-300)},
		{name: "i", typ: tagInt, value: int32(-70000)},
		{name: "l", typ: tagLong, value: int64(1 << 40)},
		{name: "f", typ: tagFloat, value: uint32(0x3f800000)},
		{name: "d", typ: tagDouble, value: uint64(0x3ff0000000000000)},
		{name: "ba", typ: tagByteArray, value: []byte{9, 8}},
		{name: "str", typ: tagString, value: "héllo"},
		{name: "ia", typ: tagIntArray, value: []int32{1, -1}},
		{name: "la", typ: tagLongArray, value: []int64{-5}},
		{name: "li", typ: tagList, value: list{elem: tagString, items: []any{"a", "b"}}},
	}
	raw, err := encodeNBT(nbtFile{rootName: "root", root: root})
	if err != nil {
		t.Fatal(err)
	}
	got, err := parseNBT(raw)
	if err != nil {
		t.Fatal(err)
	}
	if got.rootName != "root" || !reflect.DeepEqual(got.root, root) {
		t.Errorf("decoded %+v, want %+v", got, root)
	}
}
