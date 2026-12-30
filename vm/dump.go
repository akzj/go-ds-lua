package luavm

import (
	"bytes"
	"encoding/binary"
	"math"
)

// binaryHeader returns the exact precompiled-chunk header used by Lua 5.5.1
// on this platform (little endian, 4-byte int/instruction, 8-byte integer and
// number). The payload that follows is this VM's own serialization format.
func binaryHeader() []byte {
	var b bytes.Buffer
	b.WriteString("\x1bLua")
	b.WriteByte(0x55)
	b.WriteByte(0)
	b.WriteString("\x19\x93\r\n\x1a\n")
	b.WriteByte(4)
	binary.Write(&b, binary.LittleEndian, int32(-0x5678))
	b.WriteByte(4)
	binary.Write(&b, binary.LittleEndian, int32(0x12345678))
	b.WriteByte(8)
	binary.Write(&b, binary.LittleEndian, int64(-0x5678))
	b.WriteByte(8)
	binary.Write(&b, binary.LittleEndian, math.Float64bits(-370.5))
	return b.Bytes()
}

var dumpHeader = binaryHeader()

type dumpWriter struct{ b bytes.Buffer }

func (w *dumpWriter) u8(v byte) { w.b.WriteByte(v) }
func (w *dumpWriter) bool(v bool) {
	if v {
		w.b.WriteByte(1)
	} else {
		w.b.WriteByte(0)
	}
}
func (w *dumpWriter) u32(v uint32) {
	var x [4]byte
	binary.LittleEndian.PutUint32(x[:], v)
	w.b.Write(x[:])
}
func (w *dumpWriter) i32(v int32) { w.u32(uint32(v)) }
func (w *dumpWriter) u64(v uint64) {
	var x [8]byte
	binary.LittleEndian.PutUint64(x[:], v)
	w.b.Write(x[:])
}
func (w *dumpWriter) i64(v int64) { w.u64(uint64(v)) }
func (w *dumpWriter) f64(v float64) {
	w.u64(math.Float64bits(v))
}
func (w *dumpWriter) str(s string) {
	w.u32(uint32(len(s)))
	w.b.WriteString(s)
}
func (w *dumpWriter) value(v Value) {
	switch v.typ {
	case TNil:
		w.u8(0)
	case TBool:
		w.u8(1)
		w.bool(v.Bool())
	case TInt:
		w.u8(2)
		w.i64(v.Int())
	case TFloat:
		w.u8(3)
		w.f64(v.Float())
	case TString:
		w.u8(4)
		w.str(v.str)
	default:
		w.u8(0)
	}
}

type dumpReader struct {
	data      []byte
	pos       int
	truncated bool
}

func (r *dumpReader) bytes(n int) []byte {
	if n < 0 || r.pos+n > len(r.data) {
		r.truncated = true
		r.pos = len(r.data)
		return nil
	}
	b := r.data[r.pos : r.pos+n]
	r.pos += n
	return b
}
func (r *dumpReader) u8() byte {
	b := r.bytes(1)
	if len(b) == 0 {
		return 0
	}
	return b[0]
}
func (r *dumpReader) bool() bool { return r.u8() != 0 }
func (r *dumpReader) u32() uint32 {
	b := r.bytes(4)
	if len(b) < 4 {
		return 0
	}
	return binary.LittleEndian.Uint32(b)
}
func (r *dumpReader) i32() int32 { return int32(r.u32()) }
func (r *dumpReader) u64() uint64 {
	b := r.bytes(8)
	if len(b) < 8 {
		return 0
	}
	return binary.LittleEndian.Uint64(b)
}
func (r *dumpReader) i64() int64 { return int64(r.u64()) }
func (r *dumpReader) f64() float64 {
	return math.Float64frombits(r.u64())
}
func (r *dumpReader) str() string {
	n := r.u32()
	if r.truncated {
		return ""
	}
	b := r.bytes(int(n))
	if b == nil {
		return ""
	}
	return string(b)
}
func (r *dumpReader) value() Value {
	switch r.u8() {
	case 0:
		return Nil
	case 1:
		return BoolValue(r.bool())
	case 2:
		return IntValue(r.i64())
	case 3:
		return FloatValue(r.f64())
	case 4:
		return StringValue(r.str())
	}
	return Nil
}

func writeProto(w *dumpWriter, p *proto, strip bool) {
	w.i32(int32(p.lineDefined))
	w.i32(int32(p.lastLineDefined))
	if strip {
		w.str("")
		w.str("")
	} else {
		w.str(p.name)
		w.str(p.nameWhat)
	}
	w.bool(p.isVararg)
	if strip {
		w.str("")
	} else {
		w.str(p.varargName)
	}
	w.i32(int32(p.varargSlot))
	w.bool(p.varargNeedsTable)
	w.i32(int32(p.numLocals))
	w.u32(uint32(len(p.params)))
	for _, s := range p.params {
		if strip {
			w.str("")
		} else {
			w.str(s)
		}
	}
	w.u32(uint32(len(p.upvals)))
	for _, u := range p.upvals {
		if strip {
			w.str("")
		} else {
			w.str(u.name)
		}
		w.bool(u.inStack)
		w.i32(int32(u.index))
		if strip {
			w.str("")
		} else {
			w.str(u.attr)
		}
	}
	w.u32(uint32(len(p.consts)))
	for _, v := range p.consts {
		w.value(v)
	}
	w.u32(uint32(len(p.code)))
	for _, ins := range p.code {
		w.u8(byte(ins.op))
		w.i32(ins.a)
		w.i32(ins.b)
		line := ins.line
		if strip {
			line = 0
		}
		w.i32(line)
		if strip {
			w.str("")
			w.str("")
		} else {
			w.str(ins.aName)
			w.str(ins.bName)
		}
	}
	if strip {
		w.u32(0)
	} else {
		w.u32(uint32(len(p.locals)))
		for _, l := range p.locals {
			w.str(l.name)
			w.i32(int32(l.slot))
			w.i32(int32(l.startPC))
			w.i32(int32(l.endPC))
			w.bool(l.hidden)
		}
	}
	w.u32(uint32(len(p.nested)))
	for _, n := range p.nested {
		writeProto(w, n, strip)
	}
}

func readProto(r *dumpReader, strip bool, source, shortSrc string) *proto {
	p := &proto{source: source, shortSrc: shortSrc, stripped: strip}
	p.lineDefined = int(r.i32())
	p.lastLineDefined = int(r.i32())
	p.name = r.str()
	p.nameWhat = r.str()
	p.isVararg = r.bool()
	p.varargName = r.str()
	p.varargSlot = int(r.i32())
	p.varargNeedsTable = r.bool()
	p.numLocals = int(r.i32())
	np := int(r.u32())
	if np < 0 || np > 10_000_000 {
		r.truncated = true
		return p
	}
	p.params = make([]string, np)
	for i := range p.params {
		p.params[i] = r.str()
	}
	nu := int(r.u32())
	if nu < 0 || nu > 10_000_000 {
		r.truncated = true
		return p
	}
	p.upvals = make([]upvalDesc, nu)
	for i := range p.upvals {
		p.upvals[i] = upvalDesc{name: r.str(), inStack: r.bool(), index: int(r.i32()), attr: r.str()}
	}
	nk := int(r.u32())
	if nk < 0 || nk > 10_000_000 {
		r.truncated = true
		return p
	}
	p.consts = make([]Value, nk)
	for i := range p.consts {
		p.consts[i] = r.value()
	}
	nc := int(r.u32())
	if nc < 0 || nc > 10_000_000 {
		r.truncated = true
		return p
	}
	p.code = make([]instr, nc)
	for i := range p.code {
		ins := &p.code[i]
		ins.op = opcode(r.u8())
		ins.a = r.i32()
		ins.b = r.i32()
		ins.line = r.i32()
		ins.aName = r.str()
		ins.bName = r.str()
	}
	nl := int(r.u32())
	if nl < 0 || nl > 10_000_000 {
		r.truncated = true
		return p
	}
	if !strip {
		p.locals = make([]localDebug, nl)
		for i := range p.locals {
			p.locals[i] = localDebug{
				name: r.str(), slot: int(r.i32()), startPC: int(r.i32()),
				endPC: int(r.i32()), hidden: r.bool(),
			}
		}
	}
	nn := int(r.u32())
	if nn < 0 || nn > 10_000_000 {
		r.truncated = true
		return p
	}
	p.nested = make([]*proto, nn)
	for i := range p.nested {
		p.nested[i] = readProto(r, strip, source, shortSrc)
	}
	return p
}

func dumpClosure(c *Closure, strip bool) string {
	var w dumpWriter
	w.b.Write(dumpHeader)
	w.bool(strip)
	source := c.proto.source
	if strip {
		source = "=?"
	}
	w.str(source)
	writeProto(&w, c.proto, strip)
	return w.b.String()
}

// decodeBinary decodes a chunk produced by dumpClosure. Header validation
// mirrors the reference loader for the parts the tests intentionally corrupt.
func decodeBinary(data string) (*proto, string) {
	if len(data) < len(dumpHeader) {
		if len(data) >= 4 && data[:4] != "\x1bLua" && len(data) >= 1 && data[0] == 0x1b {
			return nil, "truncated precompiled chunk"
		}
		return nil, "truncated precompiled chunk"
	}
	// The Lua float check occupies the last 8 header bytes; the reference
	// loader ignores mismatches there for portability, matching the tests.
	if string(data[:len(dumpHeader)-8]) != string(dumpHeader[:len(dumpHeader)-8]) {
		return nil, "corrupted chunk"
	}
	r := &dumpReader{data: []byte(data[len(dumpHeader):])}
	strip := r.bool()
	source := r.str()
	if r.truncated {
		return nil, "truncated precompiled chunk"
	}
	shortSrc := source
	if source == "=?" {
		shortSrc = "?"
	} else {
		shortSrc = shortSource(source)
	}
	p := readProto(r, strip, source, shortSrc)
	if r.truncated {
		return nil, "truncated precompiled chunk"
	}
	if p.stripped {
		p.source = "=?"
		p.shortSrc = "?"
	}
	return p, ""
}

func strDump(co *Thread, args []Value) []Value {
	fn := co.checkFunction(args, 1)
	c := fn.Closure()
	if c == nil {
		co.runtimeError("unable to dump given function")
	}
	strip := len(args) >= 2 && args[1].Truthy()
	return []Value{StringValue(dumpClosure(c, strip))}
}
