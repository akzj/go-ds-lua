package luavm

const maxUnicode = 0x10FFFF
const maxUTF = 0x7FFFFFFF

func (s *State) openUTF8() {
	lib := NewTable()
	s.setTableFunc(lib, "char", utf8Char)
	s.setTableFunc(lib, "codepoint", utf8Codepoint)
	s.setTableFunc(lib, "codes", utf8Codes)
	s.setTableFunc(lib, "len", utf8Len)
	s.setTableFunc(lib, "offset", utf8Offset)
	lib.RawSetString("charpattern", StringValue("[\x00-\x7F\xC2-\xFD][\x80-\xBF]*"))
	s.global.RawSetString("utf8", TableValue(lib))
	s.setLoaded("utf8", TableValue(lib))
}

func isContByte(c byte) bool { return c&0xC0 == 0x80 }

func isContAt(s string, i int) bool {
	return i >= 0 && i < len(s) && isContByte(s[i])
}

func utf8PosRelat(pos int64, length int) int64 {
	if pos >= 0 {
		return pos
	}
	if uint64(0)-uint64(pos) > uint64(length) {
		return 0
	}
	return int64(length) + pos + 1
}

func utf8DecodeAt(s string, i int, strict bool) (uint32, int, bool) {
	if i < 0 || i >= len(s) {
		return 0, 0, false
	}
	c := s[i]
	if c < 0x80 {
		return uint32(c), 1, true
	}
	if c >= 0xFE {
		return 0, 0, false
	}
	count := 0
	tmp := c
	for tmp&0x40 != 0 {
		count++
		tmp <<= 1
	}
	if count == 0 || i+count >= len(s) {
		return 0, 0, false
	}
	res := uint32(c & ((1 << uint(7-count)) - 1))
	for j := 1; j <= count; j++ {
		cc := s[i+j]
		if !isContByte(cc) {
			return 0, 0, false
		}
		res = (res << 6) | uint32(cc&0x3F)
	}
	limits := [...]uint32{^uint32(0), 0x80, 0x800, 0x10000, 0x200000, 0x4000000}
	if res > maxUTF || res < limits[count] {
		return 0, 0, false
	}
	if strict {
		if res > maxUnicode || (res >= 0xD800 && res <= 0xDFFF) {
			return 0, 0, false
		}
	}
	return res, count + 1, true
}

func utf8Len(co *Thread, args []Value) []Value {
	s := co.checkStringArg(args, 1)
	n := int64(len(s))
	posi := utf8PosRelat(co.optIntegerArg(args, 2, 1), len(s))
	posj := utf8PosRelat(co.optIntegerArg(args, 3, -1), len(s))
	lax := len(args) >= 4 && args[3].Truthy()
	if posi < 1 || posi > n+1 {
		co.argError(2, "initial position out of bounds")
	}
	if posj > n {
		co.argError(3, "final position out of bounds")
	}
	posi--
	posj--
	count := int64(0)
	for posi <= posj {
		_, size, ok := utf8DecodeAt(s, int(posi), !lax)
		if !ok {
			return []Value{Nil, IntValue(posi + 1)}
		}
		posi += int64(size)
		count++
	}
	return []Value{IntValue(count)}
}

func utf8Codepoint(co *Thread, args []Value) []Value {
	s := co.checkStringArg(args, 1)
	n := int64(len(s))
	posi := utf8PosRelat(co.optIntegerArg(args, 2, 1), len(s))
	pose := utf8PosRelat(co.optIntegerArg(args, 3, posi), len(s))
	lax := len(args) >= 4 && args[3].Truthy()
	if posi < 1 {
		co.argError(2, "out of bounds")
	}
	if pose > n {
		co.argError(3, "out of bounds")
	}
	if posi > pose {
		return nil
	}
	if pose-posi >= 1_000_000 {
		co.runtimeError("string slice too long")
	}
	var out []Value
	p := int(posi - 1)
	for p < int(pose) {
		code, size, ok := utf8DecodeAt(s, p, !lax)
		if !ok {
			co.runtimeError("invalid UTF-8 code")
		}
		out = append(out, IntValue(int64(code)))
		p += size
	}
	return out
}

func utf8Char(co *Thread, args []Value) []Value {
	var b []byte
	for i := range args {
		code := co.checkIntegerArg(args, i+1)
		if code < 0 || code > maxUTF {
			co.argError(i+1, "value out of range")
		}
		b = append(b, utf8EncodeLua(uint32(code))...)
	}
	return []Value{StringValue(string(b))}
}

func utf8Offset(co *Thread, args []Value) []Value {
	s := co.checkStringArg(args, 1)
	n := co.checkIntegerArg(args, 2)
	length := int64(len(s))
	var defaultPos int64
	if n >= 0 {
		defaultPos = 1
	} else {
		defaultPos = length + 1
	}
	posi := utf8PosRelat(co.optIntegerArg(args, 3, defaultPos), len(s))
	if posi < 1 || posi > length+1 {
		co.argError(3, "position out of bounds")
	}
	posi--
	if n == 0 {
		for posi > 0 && isContAt(s, int(posi)) {
			posi--
		}
	} else {
		if isContAt(s, int(posi)) {
			co.runtimeError("initial position is a continuation byte")
		}
		if n < 0 {
			for n < 0 && posi > 0 {
				for {
					posi--
					if posi <= 0 || !isContAt(s, int(posi)) {
						break
					}
				}
				n++
			}
		} else {
			n--
			for n > 0 && posi < length {
				for {
					posi++
					if posi >= length || !isContAt(s, int(posi)) {
						break
					}
				}
				n--
			}
		}
	}
	if n != 0 {
		return []Value{Nil}
	}
	start := posi + 1
	if posi < length && s[posi]&0x80 != 0 {
		if isContByte(s[posi]) {
			co.runtimeError("initial position is a continuation byte")
		}
		for posi+1 <= length-1 && isContByte(s[posi+1]) {
			posi++
		}
	}
	return []Value{IntValue(start), IntValue(posi + 1)}
}

func utf8Codes(co *Thread, args []Value) []Value {
	s := co.checkStringArg(args, 1)
	strict := true
	if len(args) >= 2 && args[1].Truthy() {
		strict = false
	}
	if len(s) > 0 && isContByte(s[0]) {
		co.argError(1, "invalid UTF-8 code")
	}
	iter := NativeValue(co.state.newNative("utf8.codes iterator", func(co *Thread, a []Value) []Value {
		str := co.checkStringArg(a, 1)
		n := co.checkIntegerArg(a, 2)
		if n < 0 {
			return nil
		}
		if n < int64(len(str)) {
			for n < int64(len(str)) && isContByte(str[n]) {
				n++
			}
		}
		if n >= int64(len(str)) {
			return nil
		}
		code, size, ok := utf8DecodeAt(str, int(n), strict)
		if !ok || n+int64(size) < int64(len(str)) && isContByte(str[n+int64(size)]) {
			co.runtimeError("invalid UTF-8 code")
		}
		return []Value{IntValue(n + 1), IntValue(int64(code))}
	}))
	return []Value{iter, StringValue(s), IntValue(0)}
}
