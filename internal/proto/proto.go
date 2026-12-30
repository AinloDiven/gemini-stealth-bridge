// Package proto implements a minimal protobuf wire-format encoder and decoder.
package proto

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
)

// Wire types defined by the protobuf binary wire format.
const (
	WireVarint  = 0
	WireFixed64 = 1
	WireBytes   = 2
	WireFixed32 = 5
)

// AppendVarint appends a base-128 varint to buf.
func AppendVarint(buf []byte, v uint64) []byte {
	for v >= 0x80 {
		buf = append(buf, byte(v)|0x80)
		v >>= 7
	}
	return append(buf, byte(v))
}

// AppendTag appends a protobuf field tag (field number + wire type) to buf.
func AppendTag(buf []byte, field, wire int) []byte {
	return AppendVarint(buf, uint64(field)<<3|uint64(wire))
}

// AppendBytes appends a length-delimited byte slice field to buf.
func AppendBytes(buf []byte, field int, b []byte) []byte {
	buf = AppendTag(buf, field, WireBytes)
	buf = AppendVarint(buf, uint64(len(b)))
	return append(buf, b...)
}

// AppendString appends a length-delimited string field to buf.
func AppendString(buf []byte, field int, s string) []byte {
	buf = AppendTag(buf, field, WireBytes)
	buf = AppendVarint(buf, uint64(len(s)))
	return append(buf, s...)
}

// AppendFixed64 appends a 64-bit little-endian fixed-width field to buf.
func AppendFixed64(buf []byte, field int, v uint64) []byte {
	buf = AppendTag(buf, field, WireFixed64)
	var b [8]byte
	binary.LittleEndian.PutUint64(b[:], v)
	return append(buf, b[:]...)
}

// AppendFloat32 appends a 32-bit little-endian IEEE 754 float field to buf.
func AppendFloat32(buf []byte, field int, v float32) []byte {
	buf = AppendTag(buf, field, WireFixed32)
	var b [4]byte
	binary.LittleEndian.PutUint32(b[:], math.Float32bits(v))
	return append(buf, b[:]...)
}

// Writer builds a protobuf message incrementally.
type Writer struct{ buf []byte }

// Bytes returns the encoded protobuf bytes.
func (w *Writer) Bytes() []byte { return w.buf }

// Varint appends a raw varint to the buffer.
func (w *Writer) Varint(v uint64) {
	w.buf = AppendVarint(w.buf, v)
}

func (w *Writer) tag(field, wire int) {
	w.buf = AppendTag(w.buf, field, wire)
}

// Uint writes a varint field.
func (w *Writer) Uint(field int, v uint64) {
	w.tag(field, WireVarint)
	w.Varint(v)
}

// String writes a length-delimited string field.
func (w *Writer) String(field int, s string) {
	w.buf = AppendString(w.buf, field, s)
}

// Raw writes a length-delimited raw byte slice field.
func (w *Writer) Raw(field int, b []byte) {
	w.buf = AppendBytes(w.buf, field, b)
}

// Fixed64 writes a 64-bit fixed-width field.
func (w *Writer) Fixed64(field int, v uint64) {
	w.buf = AppendFixed64(w.buf, field, v)
}

// Float32 writes a 32-bit float field.
func (w *Writer) Float32(field int, v float32) {
	w.buf = AppendFloat32(w.buf, field, v)
}

// Message writes a nested message built by fn.
func (w *Writer) Message(field int, fn func(*Writer)) {
	var sub Writer
	fn(&sub)
	w.Raw(field, sub.buf)
}

// Field is one decoded protobuf field.
type Field struct {
	Num   int
	Wire  int
	Var   uint64
	Bytes []byte
}

// Fixed64 decodes the field payload as a little-endian uint64.
func (f Field) Fixed64() (uint64, bool) {
	if f.Wire != WireFixed64 || len(f.Bytes) != 8 {
		return 0, false
	}
	return binary.LittleEndian.Uint64(f.Bytes), true
}

// Float32 decodes the field payload as a little-endian float32.
func (f Field) Float32() (float32, bool) {
	if f.Wire != WireFixed32 || len(f.Bytes) != 4 {
		return 0, false
	}
	return math.Float32frombits(binary.LittleEndian.Uint32(f.Bytes)), true
}

// ErrTruncated is returned when a protobuf message ends unexpectedly.
var ErrTruncated = errors.New("proto: truncated message")

// Parse is an alias for Decode.
func Parse(b []byte) ([]Field, error) {
	return Decode(b)
}

// Decode parses a protobuf message into top-level fields.
func Decode(b []byte) ([]Field, error) {
	var out []Field
	pos := 0
	for pos < len(b) {
		tag, n := binary.Uvarint(b[pos:])
		if n <= 0 {
			return out, ErrTruncated
		}
		pos += n
		num := int(tag >> 3)
		if num <= 0 {
			return out, fmt.Errorf("proto: invalid field number %d", num)
		}
		wire := int(tag & 7)
		f := Field{Num: num, Wire: wire}
		switch wire {
		case WireVarint:
			v, n := binary.Uvarint(b[pos:])
			if n <= 0 {
				return out, ErrTruncated
			}
			pos += n
			f.Var = v
		case WireFixed64:
			if pos+8 > len(b) {
				return out, ErrTruncated
			}
			f.Bytes = b[pos : pos+8]
			pos += 8
		case WireBytes:
			l, n := binary.Uvarint(b[pos:])
			if n <= 0 {
				return out, ErrTruncated
			}
			pos += n
			if l > uint64(len(b)-pos) {
				return out, ErrTruncated
			}
			f.Bytes = b[pos : pos+int(l)]
			pos += int(l)
		case WireFixed32:
			if pos+4 > len(b) {
				return out, ErrTruncated
			}
			f.Bytes = b[pos : pos+4]
			pos += 4
		default:
			return out, fmt.Errorf("proto: unsupported wire type %d", wire)
		}
		out = append(out, f)
	}
	return out, nil
}

// Get returns the first field with the given field number.
func Get(fields []Field, num int) (Field, bool) {
	for _, f := range fields {
		if f.Num == num {
			return f, true
		}
	}
	return Field{}, false
}

// GetAll returns all fields matching the given field number in wire order.
func GetAll(fields []Field, num int) []Field {
	var out []Field
	for _, f := range fields {
		if f.Num == num {
			out = append(out, f)
		}
	}
	return out
}

// SubMessage decodes the bytes of the first field num as a nested message.
func SubMessage(fields []Field, num int) ([]Field, bool, error) {
	f, ok := Get(fields, num)
	if !ok {
		return nil, false, nil
	}
	if f.Wire != WireBytes {
		return nil, true, fmt.Errorf("proto: field %d is wire type %d, want bytes", num, f.Wire)
	}
	sub, err := Decode(f.Bytes)
	return sub, true, err
}
