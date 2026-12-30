package proto

import (
	"bytes"
	"errors"
	"math"
	"testing"
)

func TestRoundTripWriterAndAppendHelpers(t *testing.T) {
	var w Writer
	w.Uint(1, 42)
	w.String(2, "hello 世界")
	w.Raw(3, []byte{0x01, 0x02, 0x03})
	w.Fixed64(4, 0x0102030405060708)
	w.Float32(5, 3.25)
	w.Message(6, func(sub *Writer) {
		sub.Uint(1, 999999)
		sub.String(2, "nested")
	})

	var raw []byte
	raw = AppendTag(raw, 1, WireVarint)
	raw = AppendVarint(raw, 42)
	raw = AppendString(raw, 2, "hello 世界")
	raw = AppendBytes(raw, 3, []byte{0x01, 0x02, 0x03})
	raw = AppendFixed64(raw, 4, 0x0102030405060708)
	raw = AppendFloat32(raw, 5, 3.25)
	var sub []byte
	sub = AppendTag(sub, 1, WireVarint)
	sub = AppendVarint(sub, 999999)
	sub = AppendString(sub, 2, "nested")
	raw = AppendBytes(raw, 6, sub)

	if !bytes.Equal(w.Bytes(), raw) {
		t.Fatalf("Writer bytes %x != Append helpers %x", w.Bytes(), raw)
	}

	fields, err := Parse(w.Bytes())
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	if f, ok := Get(fields, 1); !ok || f.Var != 42 {
		t.Fatalf("field 1 = %+v, ok=%v", f, ok)
	}
	if f, ok := Get(fields, 2); !ok || string(f.Bytes) != "hello 世界" {
		t.Fatalf("field 2 = %q, ok=%v", f.Bytes, ok)
	}
	if f, ok := Get(fields, 3); !ok || !bytes.Equal(f.Bytes, []byte{1, 2, 3}) {
		t.Fatalf("field 3 = %x, ok=%v", f.Bytes, ok)
	}
	if f, ok := Get(fields, 4); !ok {
		t.Fatal("missing field 4")
	} else if v, ok := f.Fixed64(); !ok || v != 0x0102030405060708 {
		t.Fatalf("field 4 Fixed64 = %x, ok=%v", v, ok)
	}
	if f, ok := Get(fields, 5); !ok {
		t.Fatal("missing field 5")
	} else if v, ok := f.Float32(); !ok || math.Abs(float64(v-3.25)) > 1e-6 {
		t.Fatalf("field 5 Float32 = %v, ok=%v", v, ok)
	}
	subFields, ok, err := SubMessage(fields, 6)
	if err != nil || !ok {
		t.Fatalf("SubMessage(6): ok=%v err=%v", ok, err)
	}
	if f, ok := Get(subFields, 1); !ok || f.Var != 999999 {
		t.Fatalf("sub field 1 = %+v, ok=%v", f, ok)
	}
	if f, ok := Get(subFields, 2); !ok || string(f.Bytes) != "nested" {
		t.Fatalf("sub field 2 = %q, ok=%v", f.Bytes, ok)
	}
}

func TestRepeatedFieldsAndErrors(t *testing.T) {
	var w Writer
	w.String(1, "a")
	w.String(1, "b")
	fields, err := Decode(w.Bytes())
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	all := GetAll(fields, 1)
	if len(all) != 2 || string(all[0].Bytes) != "a" || string(all[1].Bytes) != "b" {
		t.Fatalf("GetAll = %+v", all)
	}

	// Truncated varint, fixed64, fixed32, length-delimited
	for _, bad := range [][]byte{
		{0x08},                   // tag 1 varint, no value
		{0x08, 0x80},             // unterminated varint
		{0x09, 1, 2, 3},          // fixed64 truncated
		{0x0d, 1, 2},             // fixed32 truncated
		{0x12, 0x05, 'a', 'b'},   // bytes length 5, only 2 present
	} {
		if _, err := Decode(bad); !errors.Is(err, ErrTruncated) {
			t.Errorf("Decode(%x) err = %v, want ErrTruncated", bad, err)
		}
	}

	// Unsupported wire type
	if _, err := Decode([]byte{0x0b}); err == nil {
		t.Error("expected error for wire type 3")
	}
	// Field number 0 is invalid in protobuf
	if _, err := Decode([]byte{0x00, 0x01}); err == nil {
		t.Error("expected error for field 0")
	}
}
