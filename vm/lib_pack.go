package luavm

import (
	"encoding/binary"
	"math"
	"runtime"
	"strings"
)

// This file implements the binary packing functions of the string library:
// string.pack, string.unpack and string.packsize. It is a port of the
// corresponding code in lstrlib.c.

// Maximum size for the binary representation of an integer (MAXINTSIZE).
const packMaxIntSize = 16

// packMaxSize is MAX_SIZE from llimits.h. On every platform where size_t and
// lua_Integer have the same size (all 64-bit targets) this is LUA_MAXINTEGER.
const packMaxSize = uint64(math.MaxInt64)

// packNativeLittle reports whether the machine is little endian.
var packNativeLittle = func() bool {
	var b [2]byte
	binary.NativeEndian.PutUint16(b[:], 0x0102)
	return b[0] == 0x02
}()

// packNativeMaxAlign mirrors the alignment of C's union LUAI_MAXALIGN (and
// therefore of the dummy struct used by getoption in lstrlib.c). On 64-bit
// Darwin/Linux with amd64 the long double member makes it 16; on arm64 (and
// on Windows amd64, where long double is 8 bytes) it is 8.
var packNativeMaxAlign = func() uint64 {
	switch runtime.GOOS + "/" + runtime.GOARCH {
	case "darwin/amd64", "linux/amd64", "freebsd/amd64", "openbsd/amd64",
		"netbsd/amd64", "dragonfly/amd64", "solaris/amd64":
		return 16
	}
	return 8
}()

// packOption enumerates the KOption values of lstrlib.c.
type packOption int

const (
	packOptInt packOption = iota
	packOptUint
	packOptFloat
	packOptNumber
	packOptDouble
	packOptChar
	packOptString
	packOptZstr
	packOptPadding
	packOptPadAlign
	packOptNop
)

// packHeader is the Header structure of lstrlib.c.
type packHeader struct {
	isLittle bool
	maxAlign uint64
}

func newPackHeader() packHeader {
	return packHeader{isLittle: packNativeLittle, maxAlign: 1}
}

// packParser walks a format string and holds the current packing header.
type packParser struct {
	fmt string
	pos int
	h   packHeader
}

// atEnd reports whether the format string is exhausted. Like the C code, a
// zero byte terminates the format.
func (p *packParser) atEnd() bool {
	return p.pos >= len(p.fmt) || p.fmt[p.pos] == 0
}

func packIsDigit(c byte) bool { return c >= '0' && c <= '9' }

func (p *packParser) peek() byte {
	if p.pos < len(p.fmt) {
		return p.fmt[p.pos]
	}
	return 0
}

// getNum reads an integer numeral from the format or returns df if there is
// no numeral. The limit check mimics getnum in lstrlib.c so that oversized
// numerals stop being consumed and leave the remaining digits to be parsed as
// format options.
func (p *packParser) getNum(df uint64) uint64 {
	if !packIsDigit(p.peek()) {
		return df
	}
	var a uint64
	for {
		a = a*10 + uint64(p.fmt[p.pos]-'0')
		p.pos++
		if !(packIsDigit(p.peek()) && a <= (packMaxSize-9)/10) {
			break
		}
	}
	return a
}

// getNumLimit reads an integral size and enforces [1, MAXINTSIZE].
func (p *packParser) getNumLimit(co *Thread, df uint64) uint64 {
	sz := p.getNum(df)
	if sz == 0 || sz > packMaxIntSize {
		co.runtimeError("integral size (%d) out of limits [1,%d]", sz, packMaxIntSize)
	}
	return sz
}

// getOption reads and classifies the next option, filling in its size.
func (p *packParser) getOption(co *Thread) (packOption, uint64) {
	c := p.fmt[p.pos]
	p.pos++
	switch c {
	case 'b':
		return packOptInt, 1
	case 'B':
		return packOptUint, 1
	case 'h':
		return packOptInt, 2
	case 'H':
		return packOptUint, 2
	case 'l':
		return packOptInt, 8
	case 'L':
		return packOptUint, 8
	case 'j':
		return packOptInt, 8
	case 'J':
		return packOptUint, 8
	case 'T':
		return packOptUint, 8
	case 'f':
		return packOptFloat, 4
	case 'n':
		return packOptNumber, 8
	case 'd':
		return packOptDouble, 8
	case 'i':
		return packOptInt, p.getNumLimit(co, 4)
	case 'I':
		return packOptUint, p.getNumLimit(co, 4)
	case 's':
		return packOptString, p.getNumLimit(co, 8)
	case 'c':
		size := p.getNum(^uint64(0))
		if size == ^uint64(0) {
			co.runtimeError("missing size for format option 'c'")
		}
		return packOptChar, size
	case 'z':
		return packOptZstr, 0
	case 'x':
		return packOptPadding, 1
	case 'X':
		return packOptPadAlign, 0
	case ' ':
		return packOptNop, 0
	case '<':
		p.h.isLittle = true
		return packOptNop, 0
	case '>':
		p.h.isLittle = false
		return packOptNop, 0
	case '=':
		p.h.isLittle = packNativeLittle
		return packOptNop, 0
	case '!':
		p.h.maxAlign = p.getNumLimit(co, packNativeMaxAlign)
		return packOptNop, 0
	default:
		co.runtimeError("invalid format option '%c'", c)
		return packOptNop, 0
	}
}

// getDetails reads the next option and computes its alignment padding.
func (p *packParser) getDetails(co *Thread, totalsize uint64) (opt packOption, size, ntoalign uint64) {
	opt, size = p.getOption(co)
	align := size
	if opt == packOptPadAlign { // 'X' gets alignment from the following option
		if p.atEnd() {
			co.argError(1, "invalid next option for option 'X'")
		}
		nextOpt, nextSize := p.getOption(co)
		align = nextSize
		if nextOpt == packOptChar || align == 0 {
			co.argError(1, "invalid next option for option 'X'")
		}
	}
	if align <= 1 || opt == packOptChar { // need no alignment?
		ntoalign = 0
	} else {
		if align > p.h.maxAlign { // enforce maximum alignment
			align = p.h.maxAlign
		}
		if align&(align-1) != 0 { // not a power of 2?
			co.argError(1, "format asks for alignment not power of 2")
		} else {
			szmoda := totalsize & (align - 1)
			ntoalign = (align - szmoda) & (align - 1)
		}
	}
	return opt, size, ntoalign
}

// packCheckInteger implements luaL_checkinteger, reporting missing integer
// representations as an argument error.
func packCheckInteger(co *Thread, args []Value, n int) int64 {
	nv := co.checkNumberValue(args, n)
	i, ok := nv.AsInteger()
	if !ok {
		co.argError(n, "number has no integer representation")
	}
	return i
}

// packOptInteger implements luaL_optinteger with the same error reporting.
func packOptInteger(co *Thread, args []Value, n int, def int64) int64 {
	v, ok := co.optNumberValue(args, n)
	if !ok {
		return def
	}
	i, ok := v.AsInteger()
	if !ok {
		co.argError(n, "number has no integer representation")
	}
	return i
}

// appendPackZeros appends n zero bytes.
func appendPackZeros(buf []byte, n int) []byte {
	if n <= 0 {
		return buf
	}
	return append(buf, make([]byte, n)...)
}

// appendPackInt appends n using size bytes and the requested endianness.
// If neg is true and size exceeds the size of a Lua integer, the extra bytes
// are sign-extended with 0xff, as in packint in lstrlib.c.
func appendPackInt(buf []byte, n uint64, isLittle bool, size int, neg bool) []byte {
	start := len(buf)
	buf = append(buf, make([]byte, size)...)
	for i := 0; i < size; i++ {
		buf[start+i] = byte(n)
		n >>= 8
	}
	if neg && size > 8 {
		for i := 8; i < size; i++ {
			buf[start+i] = 0xff
		}
	}
	if !isLittle {
		for i, j := start, len(buf)-1; i < j; i, j = i+1, j-1 {
			buf[i], buf[j] = buf[j], buf[i]
		}
	}
	return buf
}

// packReadBits reads size bytes starting at off and returns their numeric
// value according to endianness, for floating-point decoding.
func packReadBits(data string, off, size int, isLittle bool) uint64 {
	var bits uint64
	if isLittle {
		for i := size - 1; i >= 0; i-- {
			bits = bits<<8 | uint64(data[off+i])
		}
	} else {
		for i := 0; i < size; i++ {
			bits = bits<<8 | uint64(data[off+i])
		}
	}
	return bits
}

// packUnpackInt unpacks an integer of size bytes. It performs sign extension
// for signed sizes smaller than a Lua integer and checks the unread bytes of
// sizes larger than a Lua integer.
func packUnpackInt(co *Thread, data string, off int, isLittle bool, size int, isSigned bool) int64 {
	var res uint64
	limit := size
	if limit > 8 {
		limit = 8
	}
	byteAt := func(i int) byte {
		if isLittle {
			return data[off+i]
		}
		return data[off+size-1-i]
	}
	for i := limit - 1; i >= 0; i-- {
		res <<= 8
		res |= uint64(byteAt(i))
	}
	if size < 8 {
		if isSigned { // needs sign extension?
			mask := uint64(1) << (size*8 - 1)
			res = (res ^ mask) - mask
		}
	} else if size > 8 { // must check unread bytes
		var mask byte
		if isSigned && int64(res) < 0 {
			mask = 0xff
		}
		for i := limit; i < size; i++ {
			if byteAt(i) != mask {
				co.runtimeError("%d-byte integer does not fit into Lua Integer", size)
			}
		}
	}
	return int64(res)
}

// packPosRelatI translates a relative initial string position (negative means
// back from the end), clipping the result to [1, inf).
func packPosRelatI(pos int64, l uint64) uint64 {
	if pos > 0 {
		return uint64(pos)
	}
	if pos == 0 {
		return 1
	}
	if pos < -int64(l) {
		return 1
	}
	return l + uint64(pos) + 1
}

// strPack implements string.pack.
func strPack(co *Thread, args []Value) []Value {
	format := co.checkStringArg(args, 1)
	p := packParser{fmt: format, h: newPackHeader()}
	arg := 1 // current argument to pack
	var totalsize uint64
	out := make([]byte, 0)
	for !p.atEnd() {
		opt, size, ntoalign := p.getDetails(co, totalsize)
		if size+ntoalign > packMaxSize-totalsize {
			co.argError(arg, "result too long")
		}
		totalsize += ntoalign + size
		if ntoalign > 0 {
			out = appendPackZeros(out, int(ntoalign))
		}
		arg++
		switch opt {
		case packOptInt: // signed integers
			n := packCheckInteger(co, args, arg)
			if size < 8 { // need overflow check?
				lim := int64(1) << (size*8 - 1)
				if !(n >= -lim && n < lim) {
					co.argError(arg, "integer overflow")
				}
			}
			out = appendPackInt(out, uint64(n), p.h.isLittle, int(size), n < 0)
		case packOptUint: // unsigned integers
			n := packCheckInteger(co, args, arg)
			if size < 8 { // need overflow check?
				if uint64(n) >= uint64(1)<<(size*8) {
					co.argError(arg, "unsigned overflow")
				}
			}
			out = appendPackInt(out, uint64(n), p.h.isLittle, int(size), false)
		case packOptFloat: // C float
			f := float32(co.checkFloatArg(args, arg))
			out = appendPackInt(out, uint64(math.Float32bits(f)), p.h.isLittle, 4, false)
		case packOptNumber, packOptDouble: // Lua float / C double
			f := co.checkFloatArg(args, arg)
			out = appendPackInt(out, math.Float64bits(f), p.h.isLittle, 8, false)
		case packOptChar: // fixed-size string
			s := co.checkStringArg(args, arg)
			if uint64(len(s)) > size {
				co.argError(arg, "string longer than given size")
			}
			out = append(out, s...)
			if uint64(len(s)) < size {
				out = appendPackZeros(out, int(size)-len(s))
			}
		case packOptString: // string with length count
			s := co.checkStringArg(args, arg)
			length := uint64(len(s))
			if size < 8 && length >= uint64(1)<<(size*8) {
				co.argError(arg, "string length does not fit in given size")
			}
			out = appendPackInt(out, length, p.h.isLittle, int(size), false)
			out = append(out, s...)
			totalsize += length
		case packOptZstr: // zero-terminated string
			s := co.checkStringArg(args, arg)
			if strings.IndexByte(s, 0) >= 0 {
				co.argError(arg, "string contains zeros")
			}
			out = append(out, s...)
			out = append(out, 0)
			totalsize += uint64(len(s)) + 1
		case packOptPadding:
			out = append(out, 0)
			arg-- // no argument
		case packOptPadAlign, packOptNop:
			arg-- // no argument
		}
	}
	return []Value{StringValue(string(out))}
}

// strPackSize implements string.packsize.
func strPackSize(co *Thread, args []Value) []Value {
	format := co.checkStringArg(args, 1)
	p := packParser{fmt: format, h: newPackHeader()}
	var totalsize uint64
	for !p.atEnd() {
		opt, size, ntoalign := p.getDetails(co, totalsize)
		if opt == packOptString || opt == packOptZstr {
			co.argError(1, "variable-length format")
		}
		size += ntoalign
		if totalsize > packMaxSize-size {
			co.argError(1, "format result too large")
		}
		totalsize += size
	}
	return []Value{IntValue(int64(totalsize))}
}

// strUnpack implements string.unpack.
func strUnpack(co *Thread, args []Value) []Value {
	format := co.checkStringArg(args, 1)
	data := co.checkStringArg(args, 2)
	ld := uint64(len(data))
	pos := packPosRelatI(packOptInteger(co, args, 3, 1), ld) - 1
	if pos > ld {
		co.argError(3, "initial position out of string")
	}
	p := packParser{fmt: format, h: newPackHeader()}
	results := make([]Value, 0, 4)
	for !p.atEnd() {
		opt, size, ntoalign := p.getDetails(co, pos)
		if ntoalign+size > ld-pos {
			co.argError(2, "data string too short")
		}
		pos += ntoalign // skip alignment
		switch opt {
		case packOptInt, packOptUint:
			res := packUnpackInt(co, data, int(pos), p.h.isLittle, int(size), opt == packOptInt)
			results = append(results, IntValue(res))
		case packOptFloat:
			bits := packReadBits(data, int(pos), 4, p.h.isLittle)
			results = append(results, FloatValue(float64(math.Float32frombits(uint32(bits)))))
		case packOptNumber, packOptDouble:
			bits := packReadBits(data, int(pos), 8, p.h.isLittle)
			results = append(results, FloatValue(math.Float64frombits(bits)))
		case packOptChar:
			results = append(results, StringValue(data[pos:pos+size]))
		case packOptString:
			length := uint64(packUnpackInt(co, data, int(pos), p.h.isLittle, int(size), false))
			if length > ld-pos-size {
				co.argError(2, "data string too short")
			}
			results = append(results, StringValue(data[pos+size:pos+size+length]))
			pos += length // skip string
		case packOptZstr:
			rel := strings.IndexByte(data[pos:], 0)
			if rel < 0 {
				co.argError(2, "unfinished string for format 'z'")
			}
			results = append(results, StringValue(data[pos:pos+uint64(rel)]))
			pos += uint64(rel) + 1 // skip string plus final '\0'
		case packOptPadAlign, packOptPadding, packOptNop:
			// no result
		}
		pos += size
	}
	results = append(results, IntValue(int64(pos)+1)) // next position
	return results
}

// installStringPackFunctions adds string.pack, string.unpack and
// string.packsize to t.
func (s *State) installStringPackFunctions(t *Table) {
	s.setTableFunc(t, "pack", strPack)
	s.setTableFunc(t, "unpack", strUnpack)
	s.setTableFunc(t, "packsize", strPackSize)
}
