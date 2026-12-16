package mcservers

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// A codec for the uncompressed, big-endian NBT that servers.dat is stored in.
// Unlike the read-only gzip reader in internal/host, this one round-trips: it
// keeps every tag, in its original order, so that writing back an unchanged
// tree gives the original bytes. Compounds are ordered slices of tags for that
// reason. Floats are kept as their raw bits for the same reason.

// NBT tag types.
const (
	tagEnd byte = iota
	tagByte
	tagShort
	tagInt
	tagLong
	tagFloat
	tagDouble
	tagByteArray
	tagString
	tagList
	tagCompound
	tagIntArray
	tagLongArray
)

const (
	maxDepth = 16 // nesting of compounds and lists, the root compound counting as 1
)

var errMalformed = errors.New("malformed NBT")

// tag is one named value in a compound.
//
// The Go type of value depends on typ:
//
//	tagByte       int8
//	tagShort      int16
//	tagInt        int32
//	tagLong       int64
//	tagFloat      uint32 (raw IEEE 754 bits)
//	tagDouble     uint64 (raw IEEE 754 bits)
//	tagByteArray  []byte
//	tagString     string (the bytes as stored, not checked for modified UTF-8)
//	tagList       list
//	tagCompound   compound
//	tagIntArray   []int32
//	tagLongArray  []int64
type tag struct {
	name  string
	typ   byte
	value any
}

// compound is the content of a TAG_Compound: its tags in file order.
type compound []tag

// list is the content of a TAG_List: elem is the element type, and items hold
// values of that type. An empty list may have elem tagEnd.
type list struct {
	elem  byte
	items []any
}

// nbtFile is a whole servers.dat: the root compound's name and its content.
type nbtFile struct {
	rootName string
	root     compound
}

// parseNBT parses an uncompressed NBT file. Every length is checked against the
// bytes left, so bad input gives an error, never a panic or a huge allocation.
func parseNBT(raw []byte) (nbtFile, error) {
	r := &nbtReader{b: raw}
	typ, err := r.u8()
	if err != nil {
		return nbtFile{}, err
	}
	if typ != tagCompound {
		return nbtFile{}, fmt.Errorf("%w: the root is not a compound", errMalformed)
	}
	name, err := r.str()
	if err != nil {
		return nbtFile{}, err
	}
	root, err := r.compound(1)
	if err != nil {
		return nbtFile{}, err
	}
	if r.remaining() != 0 {
		return nbtFile{}, fmt.Errorf("%w: %d bytes after the root", errMalformed, r.remaining())
	}
	return nbtFile{rootName: name, root: root}, nil
}

// encodeNBT writes f as an uncompressed NBT file.
func encodeNBT(f nbtFile) ([]byte, error) {
	w := &nbtWriter{}
	w.b = append(w.b, tagCompound)
	if err := w.str(f.rootName); err != nil {
		return nil, err
	}
	if err := w.compound(f.root, 1); err != nil {
		return nil, err
	}
	return w.b, nil
}

// minSize is the fewest bytes one value of typ can take, used to reject list and
// array counts that cannot fit in what is left.
func minSize(typ byte) int {
	switch typ {
	case tagByte, tagCompound:
		return 1
	case tagShort, tagString:
		return 2
	case tagInt, tagFloat, tagByteArray, tagIntArray, tagList:
		return 4
	case tagLong, tagDouble, tagLongArray:
		return 8
	}
	return 0
}

// nbtReader reads a slice with bounds checks.
type nbtReader struct {
	b   []byte
	off int
}

func (r *nbtReader) remaining() int { return len(r.b) - r.off }

func (r *nbtReader) take(n int) ([]byte, error) {
	if n < 0 || n > r.remaining() {
		return nil, fmt.Errorf("%w: need %d bytes at offset %d, have %d", errMalformed, n, r.off, r.remaining())
	}
	out := r.b[r.off : r.off+n]
	r.off += n
	return out, nil
}

func (r *nbtReader) u8() (byte, error) {
	b, err := r.take(1)
	if err != nil {
		return 0, err
	}
	return b[0], nil
}

func (r *nbtReader) u16() (uint16, error) {
	b, err := r.take(2)
	if err != nil {
		return 0, err
	}
	return binary.BigEndian.Uint16(b), nil
}

func (r *nbtReader) u32() (uint32, error) {
	b, err := r.take(4)
	if err != nil {
		return 0, err
	}
	return binary.BigEndian.Uint32(b), nil
}

func (r *nbtReader) u64() (uint64, error) {
	b, err := r.take(8)
	if err != nil {
		return 0, err
	}
	return binary.BigEndian.Uint64(b), nil
}

func (r *nbtReader) str() (string, error) {
	n, err := r.u16()
	if err != nil {
		return "", err
	}
	b, err := r.take(int(n))
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// count reads a signed 32-bit length of elements that each take at least size
// bytes, and checks that many of them could fit in the bytes left.
func (r *nbtReader) count(size int) (int, error) {
	v, err := r.u32()
	if err != nil {
		return 0, err
	}
	n := int(int32(v))
	if n < 0 {
		return 0, fmt.Errorf("%w: negative length %d", errMalformed, n)
	}
	if int64(n)*int64(size) > int64(r.remaining()) {
		return 0, fmt.Errorf("%w: length %d is more than the %d bytes left", errMalformed, n, r.remaining())
	}
	return n, nil
}

// compound reads the tags of a compound up to its end tag. depth is the
// compound's own depth.
func (r *nbtReader) compound(depth int) (compound, error) {
	if depth > maxDepth {
		return nil, fmt.Errorf("%w: nested deeper than %d", errMalformed, maxDepth)
	}
	var c compound
	for {
		typ, err := r.u8()
		if err != nil {
			return nil, err
		}
		if typ == tagEnd {
			return c, nil
		}
		if typ > tagLongArray {
			return nil, fmt.Errorf("%w: unknown tag type %d", errMalformed, typ)
		}
		name, err := r.str()
		if err != nil {
			return nil, err
		}
		v, err := r.payload(typ, depth)
		if err != nil {
			return nil, fmt.Errorf("tag %q: %w", name, err)
		}
		c = append(c, tag{name: name, typ: typ, value: v})
	}
}

// list reads a list. depth is the list's own depth.
func (r *nbtReader) list(depth int) (list, error) {
	if depth > maxDepth {
		return list{}, fmt.Errorf("%w: nested deeper than %d", errMalformed, maxDepth)
	}
	elem, err := r.u8()
	if err != nil {
		return list{}, err
	}
	if elem > tagLongArray {
		return list{}, fmt.Errorf("%w: unknown list element type %d", errMalformed, elem)
	}
	n, err := r.count(minSize(elem))
	if err != nil {
		return list{}, err
	}
	if n > 0 && elem == tagEnd {
		return list{}, fmt.Errorf("%w: %d elements of type end", errMalformed, n)
	}
	items := make([]any, 0, n)
	for i := 0; i < n; i++ {
		v, err := r.payload(elem, depth)
		if err != nil {
			return list{}, err
		}
		items = append(items, v)
	}
	return list{elem: elem, items: items}, nil
}

// payload reads the value of a tag of type typ. depth is the depth of the
// compound or list that holds it.
func (r *nbtReader) payload(typ byte, depth int) (any, error) {
	switch typ {
	case tagByte:
		v, err := r.u8()
		return int8(v), err
	case tagShort:
		v, err := r.u16()
		return int16(v), err
	case tagInt:
		v, err := r.u32()
		return int32(v), err
	case tagLong:
		v, err := r.u64()
		return int64(v), err
	case tagFloat:
		return r.u32()
	case tagDouble:
		return r.u64()
	case tagByteArray:
		n, err := r.count(1)
		if err != nil {
			return nil, err
		}
		b, err := r.take(n)
		if err != nil {
			return nil, err
		}
		return append([]byte(nil), b...), nil
	case tagString:
		return r.str()
	case tagList:
		return r.list(depth + 1)
	case tagCompound:
		return r.compound(depth + 1)
	case tagIntArray:
		n, err := r.count(4)
		if err != nil {
			return nil, err
		}
		out := make([]int32, n)
		for i := range out {
			v, err := r.u32()
			if err != nil {
				return nil, err
			}
			out[i] = int32(v)
		}
		return out, nil
	case tagLongArray:
		n, err := r.count(8)
		if err != nil {
			return nil, err
		}
		out := make([]int64, n)
		for i := range out {
			v, err := r.u64()
			if err != nil {
				return nil, err
			}
			out[i] = int64(v)
		}
		return out, nil
	}
	return nil, fmt.Errorf("%w: unknown tag type %d", errMalformed, typ)
}

// nbtWriter appends NBT to a buffer. It is the inverse of nbtReader.
type nbtWriter struct {
	b []byte
}

func (w *nbtWriter) str(s string) error {
	if len(s) > 0xFFFF {
		return fmt.Errorf("string of %d bytes is too long for NBT", len(s))
	}
	w.b = binary.BigEndian.AppendUint16(w.b, uint16(len(s)))
	w.b = append(w.b, s...)
	return nil
}

func (w *nbtWriter) compound(c compound, depth int) error {
	if depth > maxDepth {
		return fmt.Errorf("nested deeper than %d", maxDepth)
	}
	for _, t := range c {
		w.b = append(w.b, t.typ)
		if err := w.str(t.name); err != nil {
			return err
		}
		if err := w.payload(t.typ, t.value, depth); err != nil {
			return fmt.Errorf("tag %q: %w", t.name, err)
		}
	}
	w.b = append(w.b, tagEnd)
	return nil
}

func (w *nbtWriter) list(l list, depth int) error {
	if depth > maxDepth {
		return fmt.Errorf("nested deeper than %d", maxDepth)
	}
	if l.elem > tagLongArray {
		return fmt.Errorf("unknown list element type %d", l.elem)
	}
	if len(l.items) > 0 && l.elem == tagEnd {
		return errors.New("list of type end has elements")
	}
	w.b = append(w.b, l.elem)
	w.b = binary.BigEndian.AppendUint32(w.b, uint32(int32(len(l.items))))
	for _, v := range l.items {
		if err := w.payload(l.elem, v, depth); err != nil {
			return err
		}
	}
	return nil
}

// payload writes v, which must be the Go type that typ calls for. depth is the
// depth of the compound or list that holds it.
func (w *nbtWriter) payload(typ byte, v any, depth int) error {
	mismatch := func() error { return fmt.Errorf("value %T does not match tag type %d", v, typ) }
	switch typ {
	case tagByte:
		x, ok := v.(int8)
		if !ok {
			return mismatch()
		}
		w.b = append(w.b, byte(x))
	case tagShort:
		x, ok := v.(int16)
		if !ok {
			return mismatch()
		}
		w.b = binary.BigEndian.AppendUint16(w.b, uint16(x))
	case tagInt:
		x, ok := v.(int32)
		if !ok {
			return mismatch()
		}
		w.b = binary.BigEndian.AppendUint32(w.b, uint32(x))
	case tagLong:
		x, ok := v.(int64)
		if !ok {
			return mismatch()
		}
		w.b = binary.BigEndian.AppendUint64(w.b, uint64(x))
	case tagFloat:
		x, ok := v.(uint32)
		if !ok {
			return mismatch()
		}
		w.b = binary.BigEndian.AppendUint32(w.b, x)
	case tagDouble:
		x, ok := v.(uint64)
		if !ok {
			return mismatch()
		}
		w.b = binary.BigEndian.AppendUint64(w.b, x)
	case tagByteArray:
		x, ok := v.([]byte)
		if !ok {
			return mismatch()
		}
		w.b = binary.BigEndian.AppendUint32(w.b, uint32(int32(len(x))))
		w.b = append(w.b, x...)
	case tagString:
		x, ok := v.(string)
		if !ok {
			return mismatch()
		}
		return w.str(x)
	case tagList:
		x, ok := v.(list)
		if !ok {
			return mismatch()
		}
		return w.list(x, depth+1)
	case tagCompound:
		x, ok := v.(compound)
		if !ok {
			return mismatch()
		}
		return w.compound(x, depth+1)
	case tagIntArray:
		x, ok := v.([]int32)
		if !ok {
			return mismatch()
		}
		w.b = binary.BigEndian.AppendUint32(w.b, uint32(int32(len(x))))
		for _, e := range x {
			w.b = binary.BigEndian.AppendUint32(w.b, uint32(e))
		}
	case tagLongArray:
		x, ok := v.([]int64)
		if !ok {
			return mismatch()
		}
		w.b = binary.BigEndian.AppendUint32(w.b, uint32(int32(len(x))))
		for _, e := range x {
			w.b = binary.BigEndian.AppendUint64(w.b, uint64(e))
		}
	default:
		return fmt.Errorf("unknown tag type %d", typ)
	}
	return nil
}
