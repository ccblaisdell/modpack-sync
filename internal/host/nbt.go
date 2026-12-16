package host

import (
	"compress/gzip"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
)

// A minimal reader for the gzip-compressed NBT that level.dat is stored in. It
// reads the whole file into memory, within a size cap, then parses it with
// bounds checks, so bad input gives an error and never a panic.

// NBT tag types.
const (
	nbtEnd byte = iota
	nbtByte
	nbtShort
	nbtInt
	nbtLong
	nbtFloat
	nbtDouble
	nbtByteArray
	nbtString
	nbtList
	nbtCompound
	nbtIntArray
	nbtLongArray
)

const (
	maxNBTDepth = 32       // nesting of compounds and lists
	maxNBTBytes = 64 << 20 // the uncompressed size
)

var errNBT = errors.New("not a readable NBT file")

// readNBTFile returns the root compound of a gzip-compressed NBT file. Values are
// map[string]any for compounds, []any for lists, []int32 and []int64 for arrays,
// []byte for byte arrays, and the Go scalar type for the rest.
func readNBTFile(p string) (map[string]any, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errNBT, err)
	}
	defer gz.Close()
	raw, err := io.ReadAll(io.LimitReader(gz, maxNBTBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errNBT, err)
	}
	if len(raw) > maxNBTBytes {
		return nil, fmt.Errorf("%w: larger than %d MiB uncompressed", errNBT, maxNBTBytes>>20)
	}
	return parseNBT(raw)
}

// parseNBT parses an uncompressed NBT blob whose root is a named compound.
func parseNBT(raw []byte) (map[string]any, error) {
	p := &nbtParser{b: raw}
	typ, err := p.u8()
	if err != nil {
		return nil, err
	}
	if typ != nbtCompound {
		return nil, fmt.Errorf("%w: the root is not a compound", errNBT)
	}
	if _, err := p.str(); err != nil {
		return nil, err
	}
	v, err := p.payload(nbtCompound, 0)
	if err != nil {
		return nil, err
	}
	return v.(map[string]any), nil
}

type nbtParser struct {
	b   []byte
	off int
}

func (p *nbtParser) take(n int) ([]byte, error) {
	if n < 0 || n > len(p.b)-p.off {
		return nil, fmt.Errorf("%w: truncated", errNBT)
	}
	out := p.b[p.off : p.off+n]
	p.off += n
	return out, nil
}

func (p *nbtParser) u8() (byte, error) {
	b, err := p.take(1)
	if err != nil {
		return 0, err
	}
	return b[0], nil
}

func (p *nbtParser) u16() (uint16, error) {
	b, err := p.take(2)
	if err != nil {
		return 0, err
	}
	return binary.BigEndian.Uint16(b), nil
}

func (p *nbtParser) u32() (uint32, error) {
	b, err := p.take(4)
	if err != nil {
		return 0, err
	}
	return binary.BigEndian.Uint32(b), nil
}

func (p *nbtParser) u64() (uint64, error) {
	b, err := p.take(8)
	if err != nil {
		return 0, err
	}
	return binary.BigEndian.Uint64(b), nil
}

func (p *nbtParser) str() (string, error) {
	n, err := p.u16()
	if err != nil {
		return "", err
	}
	b, err := p.take(int(n))
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// count reads a length prefix for an array or list whose elements take at least
// minSize bytes each. A length that cannot fit in what is left is an error, so a
// bad length never makes a large allocation.
func (p *nbtParser) count(minSize int) (int, error) {
	n32, err := p.u32()
	if err != nil {
		return 0, err
	}
	n := int(int32(n32))
	if n < 0 || n > (len(p.b)-p.off)/minSize {
		return 0, fmt.Errorf("%w: a length runs past the end", errNBT)
	}
	return n, nil
}

// payload reads the value of a tag of type typ. depth counts the compounds and
// lists the value is inside; the value itself is one level deeper.
func (p *nbtParser) payload(typ byte, depth int) (any, error) {
	switch typ {
	case nbtByte:
		b, err := p.u8()
		return int8(b), err
	case nbtShort:
		v, err := p.u16()
		return int16(v), err
	case nbtInt:
		v, err := p.u32()
		return int32(v), err
	case nbtLong:
		v, err := p.u64()
		return int64(v), err
	case nbtFloat:
		v, err := p.u32()
		return math.Float32frombits(v), err
	case nbtDouble:
		v, err := p.u64()
		return math.Float64frombits(v), err
	case nbtByteArray:
		n, err := p.count(1)
		if err != nil {
			return nil, err
		}
		b, err := p.take(n)
		return b, err
	case nbtString:
		return p.str()
	case nbtList:
		if depth+1 > maxNBTDepth {
			return nil, fmt.Errorf("%w: nested deeper than %d", errNBT, maxNBTDepth)
		}
		elem, err := p.u8()
		if err != nil {
			return nil, err
		}
		n, err := p.count(1)
		if err != nil {
			return nil, err
		}
		if n > 0 && elem == nbtEnd {
			return nil, fmt.Errorf("%w: list of end tags", errNBT)
		}
		out := make([]any, 0, n)
		for i := 0; i < n; i++ {
			v, err := p.payload(elem, depth+1)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	case nbtCompound:
		if depth+1 > maxNBTDepth {
			return nil, fmt.Errorf("%w: nested deeper than %d", errNBT, maxNBTDepth)
		}
		out := map[string]any{}
		for {
			t, err := p.u8()
			if err != nil {
				return nil, err
			}
			if t == nbtEnd {
				return out, nil
			}
			name, err := p.str()
			if err != nil {
				return nil, err
			}
			v, err := p.payload(t, depth+1)
			if err != nil {
				return nil, err
			}
			out[name] = v
		}
	case nbtIntArray:
		n, err := p.count(4)
		if err != nil {
			return nil, err
		}
		out := make([]int32, n)
		for i := range out {
			v, err := p.u32()
			if err != nil {
				return nil, err
			}
			out[i] = int32(v)
		}
		return out, nil
	case nbtLongArray:
		n, err := p.count(8)
		if err != nil {
			return nil, err
		}
		out := make([]int64, n)
		for i := range out {
			v, err := p.u64()
			if err != nil {
				return nil, err
			}
			out[i] = int64(v)
		}
		return out, nil
	}
	return nil, fmt.Errorf("%w: unknown tag type %d", errNBT, typ)
}

// readSpawn returns the world spawn from a level.dat file. Minecraft up to 1.21.8
// stores it as Data.SpawnX and Data.SpawnZ. From 1.21.9 it is Data.spawn.pos, an
// int array of x, y, z. Both are read; the newer one wins if both are there.
func readSpawn(levelDat string) (x, z int, err error) {
	root, err := readNBTFile(levelDat)
	if err != nil {
		return 0, 0, err
	}
	data, ok := root["Data"].(map[string]any)
	if !ok {
		return 0, 0, errors.New("level.dat has no Data compound")
	}
	if sp, ok := data["spawn"].(map[string]any); ok {
		if pos, ok := sp["pos"].([]int32); ok && len(pos) == 3 {
			return int(pos[0]), int(pos[2]), nil
		}
	}
	sx, okX := data["SpawnX"].(int32)
	sz, okZ := data["SpawnZ"].(int32)
	if okX && okZ {
		return int(sx), int(sz), nil
	}
	return 0, 0, errors.New("level.dat has no spawn position")
}
