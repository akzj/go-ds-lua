package luavm

import (
	"fmt"
	"strings"
)

// openString installs the Lua string library and the metatable shared by all
// strings. Formatting/packing functions are installed separately.
func (s *State) openString() {
	t := NewTable()
	s.setTableFunc(t, "byte", strByte)
	s.setTableFunc(t, "char", strChar)
	s.setTableFunc(t, "find", strFind)
	s.setTableFunc(t, "gmatch", strGmatch)
	s.setTableFunc(t, "gsub", strGsub)
	s.setTableFunc(t, "len", strLen)
	s.setTableFunc(t, "lower", strLower)
	s.setTableFunc(t, "match", strMatch)
	s.setTableFunc(t, "rep", strRep)
	s.setTableFunc(t, "reverse", strReverse)
	s.setTableFunc(t, "sub", strSub)
	s.setTableFunc(t, "upper", strUpper)
	s.installStringFormatFunctions(t)
	s.installStringPackFunctions(t)
	s.setTableFunc(t, "dump", strDump)

	s.global.RawSetString("string", TableValue(t))
	s.setLoaded("string", TableValue(t))

	mt := NewTable()
	mt.RawSetString("__index", TableValue(t))
	s.setTypeMetatable(TString, mt)
}

// ---------------------------------------------------------------------------
// Basic string functions
// ---------------------------------------------------------------------------

// strPosrelatI translates a relative initial position (negative counts from
// the end) and clips it to [1, len+1].
func strPosrelatI(pos int64, length int) int64 {
	n := int64(length)
	if pos > 0 {
		return pos
	}
	if pos == 0 {
		return 1
	}
	if pos < -n {
		return 1
	}
	return n + pos + 1
}

// strGetendpos translates a relative end position and clips it to [0, len].
func strGetendpos(pos int64, length int) int64 {
	n := int64(length)
	if pos > n {
		return n
	}
	if pos >= 0 {
		return pos
	}
	if pos < -n {
		return 0
	}
	return n + pos + 1
}

func strLen(co *Thread, args []Value) []Value {
	s := co.checkStringArg(args, 1)
	return []Value{IntValue(int64(len(s)))}
}

func strSub(co *Thread, args []Value) []Value {
	s := co.checkStringArg(args, 1)
	l := len(s)
	start := strPosrelatI(co.checkIntegerArg(args, 2), l)
	end := strGetendpos(co.optIntegerArg(args, 3, -1), l)
	if start <= end {
		return []Value{StringValue(s[int(start-1):int(end)])}
	}
	return []Value{StringValue("")}
}

func strUpper(co *Thread, args []Value) []Value {
	s := co.checkStringArg(args, 1)
	b := []byte(s)
	for i, c := range b {
		if c >= 'a' && c <= 'z' {
			b[i] = c - ('a' - 'A')
		}
	}
	return []Value{StringValue(string(b))}
}

func strLower(co *Thread, args []Value) []Value {
	s := co.checkStringArg(args, 1)
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return []Value{StringValue(string(b))}
}

func strReverse(co *Thread, args []Value) []Value {
	s := co.checkStringArg(args, 1)
	b := make([]byte, len(s))
	for i := 0; i < len(s); i++ {
		b[i] = s[len(s)-1-i]
	}
	return []Value{StringValue(string(b))}
}

func strRep(co *Thread, args []Value) []Value {
	s := co.checkStringArg(args, 1)
	n := co.checkIntegerArg(args, 2)
	sep := co.optStringArg(args, 3, "")
	if n <= 0 || (len(s) == 0 && len(sep) == 0) {
		return []Value{StringValue("")}
	}
	const maxSize = uint64(1<<63 - 1)
	ls, lsep := uint64(len(s)), uint64(len(sep))
	if ls > maxSize-lsep || ls+lsep > maxSize/uint64(n) {
		co.runtimeError("resulting string too large")
	}
	total := uint64(n)*(ls+lsep) - lsep
	if total > uint64(int(^uint(0)>>1)) {
		co.runtimeError("resulting string too large")
	}
	var b strings.Builder
	b.Grow(int(total))
	for i := int64(0); i < n; i++ {
		if i > 0 {
			b.WriteString(sep)
		}
		b.WriteString(s)
	}
	return []Value{StringValue(b.String())}
}

func strByte(co *Thread, args []Value) []Value {
	s := co.checkStringArg(args, 1)
	l := len(s)
	pi := co.optIntegerArg(args, 2, 1)
	posi := strPosrelatI(pi, l)
	pose := strGetendpos(co.optIntegerArg(args, 3, pi), l)
	if posi > pose {
		return nil // empty interval: no values
	}
	if pose-posi >= int64(1<<31-1) {
		co.runtimeError("string slice too long")
	}
	n := int(pose-posi) + 1
	out := make([]Value, n)
	for i := 0; i < n; i++ {
		out[i] = IntValue(int64(s[int(posi)-1+i]))
	}
	return out
}

func strChar(co *Thread, args []Value) []Value {
	n := len(args)
	out := make([]byte, n)
	for i := 1; i <= n; i++ {
		c := co.checkIntegerArg(args, i)
		uc := uint64(c)
		if uc > 255 {
			co.argError(i, "value out of range")
		}
		out[i-1] = byte(uc)
	}
	return []Value{StringValue(string(out))}
}

// ---------------------------------------------------------------------------
// Pattern matching
// ---------------------------------------------------------------------------

const (
	strMaxCaptures = 32
	strMaxCCalls   = 200

	strCapUnfinished = -1
	strCapPosition   = -2
)

type strCapture struct {
	init   int
	length int
}

type strMatchState struct {
	co         *Thread
	src        string
	srcInit    int
	srcEnd     int
	pattern    string
	pEnd       int
	matchdepth int
	level      int
	captures   [strMaxCaptures]strCapture
}

func newStrMatchState(co *Thread, src, pattern string) *strMatchState {
	return &strMatchState{
		co:      co,
		src:     src,
		srcInit: 0,
		srcEnd:  len(src),
		pattern: pattern,
		pEnd:    len(pattern),
	}
}

func (ms *strMatchState) reset() {
	ms.matchdepth = strMaxCCalls
	ms.level = 0
}

// byteAt returns the byte at position i in the subject, or a NUL sentinel
// when i is at (or past) the end. This matches C's access to the terminating
// NUL of Lua strings used by frontier and balanced patterns.
func (ms *strMatchState) byteAt(i int) byte {
	if i < 0 || i >= ms.srcEnd {
		return 0
	}
	return ms.src[i]
}

// classEnd returns the position just after the character class starting at p.
func (ms *strMatchState) classEnd(p int) int {
	c := ms.pattern[p]
	p++
	switch c {
	case '%':
		if p >= ms.pEnd {
			ms.co.runtimeError("malformed pattern (ends with '%%')")
		}
		return p + 1
	case '[':
		if p < ms.pEnd && ms.pattern[p] == '^' {
			p++
		}
		for {
			if p >= ms.pEnd {
				ms.co.runtimeError("malformed pattern (missing ']')")
			}
			ch := ms.pattern[p]
			p++
			if ch == '%' && p < ms.pEnd {
				p++
			}
			if p < ms.pEnd && ms.pattern[p] == ']' {
				break
			}
		}
		return p + 1
	default:
		return p
	}
}

func strIsAlpha(c int) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func strIsCntrl(c int) bool { return c < 32 || c == 127 }

func strIsDigit(c int) bool { return c >= '0' && c <= '9' }

func strIsGraph(c int) bool { return c >= 33 && c <= 126 }

func strIsLower(c int) bool { return c >= 'a' && c <= 'z' }

func strIsPunct(c int) bool {
	return strIsGraph(c) && !strIsAlpha(c) && !strIsDigit(c)
}

func strIsSpace(c int) bool {
	return c == ' ' || (c >= 9 && c <= 13)
}

func strIsUpper(c int) bool { return c >= 'A' && c <= 'Z' }

func strIsAlnum(c int) bool { return strIsAlpha(c) || strIsDigit(c) }

func strIsXDigit(c int) bool {
	return strIsDigit(c) || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func strLowerByte(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + ('a' - 'A')
	}
	return c
}

// matchClass implements Lua's character classes (%a, %d, ... and complements).
func matchClass(c int, cl byte) bool {
	var res bool
	switch strLowerByte(cl) {
	case 'a':
		res = strIsAlpha(c)
	case 'c':
		res = strIsCntrl(c)
	case 'd':
		res = strIsDigit(c)
	case 'g':
		res = strIsGraph(c)
	case 'l':
		res = strIsLower(c)
	case 'p':
		res = strIsPunct(c)
	case 's':
		res = strIsSpace(c)
	case 'u':
		res = strIsUpper(c)
	case 'w':
		res = strIsAlnum(c)
	case 'x':
		res = strIsXDigit(c)
	case 'z':
		res = c == 0
	default:
		return int(cl) == c
	}
	if strIsLower(int(cl)) {
		return res
	}
	return !res
}

// matchBracketClass matches c against the set starting at p; ec is the index
// of the closing ']'.
func (ms *strMatchState) matchBracketClass(c, p, ec int) bool {
	sig := true
	if ms.pattern[p+1] == '^' {
		sig = false
		p++
	}
	for {
		p++
		if p >= ec {
			break
		}
		if ms.pattern[p] == '%' {
			p++
			if matchClass(c, ms.pattern[p]) {
				return sig
			}
		} else if p+2 < ec && ms.pattern[p+1] == '-' {
			p += 2
			if int(ms.pattern[p-2]) <= c && c <= int(ms.pattern[p]) {
				return sig
			}
		} else if int(ms.pattern[p]) == c {
			return sig
		}
	}
	return !sig
}

// singleMatch reports whether the subject byte at s matches the class starting
// at p (with ep the position just after that class).
func (ms *strMatchState) singleMatch(s, p, ep int) bool {
	if s >= ms.srcEnd {
		return false
	}
	c := int(ms.src[s])
	switch ms.pattern[p] {
	case '.':
		return true
	case '%':
		return matchClass(c, ms.pattern[p+1])
	case '[':
		return ms.matchBracketClass(c, p, ep-1)
	default:
		return int(ms.pattern[p]) == c
	}
}

func (ms *strMatchState) matchBalance(s, p int) (int, bool) {
	if p >= ms.pEnd-1 {
		ms.co.runtimeError("malformed pattern (missing arguments to '%%b')")
	}
	b, e := ms.pattern[p], ms.pattern[p+1]
	if ms.byteAt(s) != b {
		return 0, false
	}
	cont := 1
	for i := s + 1; i < ms.srcEnd; i++ {
		if ms.src[i] == e {
			cont--
			if cont == 0 {
				return i + 1, true
			}
		} else if ms.src[i] == b {
			cont++
		}
	}
	return 0, false
}

func (ms *strMatchState) maxExpand(s, p, ep int) (int, bool) {
	i := 0
	for ms.singleMatch(s+i, p, ep) {
		i++
	}
	for i >= 0 {
		if res, ok := ms.match(s+i, ep+1); ok {
			return res, true
		}
		i--
	}
	return 0, false
}

func (ms *strMatchState) minExpand(s, p, ep int) (int, bool) {
	for {
		if res, ok := ms.match(s, ep+1); ok {
			return res, true
		}
		if ms.singleMatch(s, p, ep) {
			s++
		} else {
			return 0, false
		}
	}
}

func (ms *strMatchState) checkCapture(l byte) int {
	idx := int(l) - '1'
	if idx < 0 || idx >= ms.level || ms.captures[idx].length == strCapUnfinished {
		ms.co.runtimeError("invalid capture index %%%d", idx+1)
	}
	return idx
}

func (ms *strMatchState) captureToClose() int {
	for level := ms.level - 1; level >= 0; level-- {
		if ms.captures[level].length == strCapUnfinished {
			return level
		}
	}
	ms.co.runtimeError("invalid pattern capture")
	return 0
}

func (ms *strMatchState) startCapture(s, p, what int) (int, bool) {
	level := ms.level
	if level >= strMaxCaptures {
		ms.co.runtimeError("too many captures")
	}
	ms.captures[level] = strCapture{init: s, length: what}
	ms.level = level + 1
	res, ok := ms.match(s, p)
	if !ok {
		ms.level--
	}
	return res, ok
}

func (ms *strMatchState) endCapture(s, p int) (int, bool) {
	l := ms.captureToClose()
	ms.captures[l].length = s - ms.captures[l].init
	res, ok := ms.match(s, p)
	if !ok {
		ms.captures[l].length = strCapUnfinished
	}
	return res, ok
}

func (ms *strMatchState) matchCapture(s int, l byte) (int, bool) {
	idx := ms.checkCapture(l)
	length := ms.captures[idx].length
	if length < 0 {
		return 0, false // position capture cannot be reused as a string
	}
	init := ms.captures[idx].init
	if s+length <= ms.srcEnd && ms.src[init:init+length] == ms.src[s:s+length] {
		return s + length, true
	}
	return 0, false
}

// match is a direct port of the C reference recursive matcher. It returns the
// end position of the match and whether it succeeded.
func (ms *strMatchState) match(s, p int) (int, bool) {
	if ms.matchdepth == 0 {
		ms.co.runtimeError("pattern too complex")
	}
	ms.matchdepth--
	defer func() { ms.matchdepth++ }()

	for {
		if p == ms.pEnd {
			return s, true
		}
		switch ms.pattern[p] {
		case '(':
			if p+1 < ms.pEnd && ms.pattern[p+1] == ')' {
				return ms.startCapture(s, p+2, strCapPosition)
			}
			return ms.startCapture(s, p+1, strCapUnfinished)
		case ')':
			return ms.endCapture(s, p+1)
		case '$':
			if p+1 == ms.pEnd {
				return s, s == ms.srcEnd
			}
		case '%':
			if p+1 < ms.pEnd {
				switch ms.pattern[p+1] {
				case 'b':
					if res, ok := ms.matchBalance(s, p+2); ok {
						s = res
						p += 4
						continue
					}
					return 0, false
				case 'f':
					p += 2
					if p >= ms.pEnd || ms.pattern[p] != '[' {
						ms.co.runtimeError("missing '[' after '%%f' in pattern")
					}
					ep := ms.classEnd(p)
					previous := 0
					if s > ms.srcInit {
						previous = int(ms.src[s-1])
					}
					next := int(ms.byteAt(s))
					if !ms.matchBracketClass(previous, p, ep-1) &&
						ms.matchBracketClass(next, p, ep-1) {
						p = ep
						continue
					}
					return 0, false
				case '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
					if res, ok := ms.matchCapture(s, ms.pattern[p+1]); ok {
						s = res
						p += 2
						continue
					}
					return 0, false
				}
			}
		}

		// default: a single character class with an optional suffix
		ep := ms.classEnd(p)
		if !ms.singleMatch(s, p, ep) {
			if ep < ms.pEnd {
				switch ms.pattern[ep] {
				case '*', '?', '-':
					p = ep + 1
					continue
				}
			}
			return 0, false
		}
		if ep < ms.pEnd {
			switch ms.pattern[ep] {
			case '?':
				if res, ok := ms.match(s+1, ep+1); ok {
					return res, true
				}
				p = ep + 1
				continue
			case '+':
				s++
				return ms.maxExpand(s, p, ep)
			case '*':
				return ms.maxExpand(s, p, ep)
			case '-':
				return ms.minExpand(s, p, ep)
			}
		}
		s++
		p = ep
	}
}

// oneCaptureValue returns the i-th capture (or the whole match when i == 0 and
// there are no captures). s and e delimit the whole match.
func (ms *strMatchState) oneCaptureValue(i, s, e int) Value {
	if i >= ms.level {
		if i != 0 {
			ms.co.runtimeError("invalid capture index %%%d", i+1)
		}
		return StringValue(ms.src[s:e])
	}
	cap := ms.captures[i]
	if cap.length == strCapUnfinished {
		ms.co.runtimeError("unfinished capture")
	}
	if cap.length == strCapPosition {
		return IntValue(int64(cap.init - ms.srcInit + 1))
	}
	return StringValue(ms.src[cap.init : cap.init+cap.length])
}

// pushCaptures pushes all captures. When there are no captures and s >= 0,
// the whole match (s, e) is returned instead.
func (ms *strMatchState) pushCaptures(s, e int) []Value {
	n := ms.level
	if n == 0 && s >= 0 {
		n = 1
	}
	out := make([]Value, n)
	for i := 0; i < n; i++ {
		out[i] = ms.oneCaptureValue(i, s, e)
	}
	return out
}

// ---------------------------------------------------------------------------
// find / match / gmatch
// ---------------------------------------------------------------------------

func strNoSpecials(p string) bool {
	return !strings.ContainsAny(p, "^$*+?.([%-")
}

func strFind(co *Thread, args []Value) []Value { return strFindAux(co, args, true) }

func strMatch(co *Thread, args []Value) []Value { return strFindAux(co, args, false) }

func strFindAux(co *Thread, args []Value, find bool) []Value {
	s := co.checkStringArg(args, 1)
	pattern := co.checkStringArg(args, 2)
	ls := len(s)
	init64 := strPosrelatI(co.optIntegerArg(args, 3, 1), ls) - 1
	if init64 > int64(ls) {
		return []Value{Nil}
	}
	init := int(init64)

	if find {
		plain := false
		if v, ok := co.argAt(args, 4); ok {
			plain = v.Truthy()
		}
		if plain || strNoSpecials(pattern) {
			if loc := strings.Index(s[init:], pattern); loc >= 0 {
				start := init + loc
				return []Value{
					IntValue(int64(start + 1)),
					IntValue(int64(start + len(pattern))),
				}
			}
			return []Value{Nil}
		}
	}

	p := pattern
	anchor := false
	if len(p) > 0 && p[0] == '^' {
		anchor = true
		p = p[1:]
	}
	ms := newStrMatchState(co, s, p)
	for s1 := init; ; s1++ {
		ms.reset()
		if res, ok := ms.match(s1, 0); ok {
			if find {
				out := []Value{IntValue(int64(s1 + 1)), IntValue(int64(res))}
				return append(out, ms.pushCaptures(-1, 0)...)
			}
			return ms.pushCaptures(s1, res)
		}
		if anchor || s1 >= ls {
			break
		}
	}
	return []Value{Nil}
}

type strGmatchState struct {
	ms        *strMatchState
	src       int
	lastmatch int
}

func strGmatch(co *Thread, args []Value) []Value {
	s := co.checkStringArg(args, 1)
	pattern := co.checkStringArg(args, 2)
	ls := len(s)
	init64 := strPosrelatI(co.optIntegerArg(args, 3, 1), ls) - 1
	if init64 > int64(ls) {
		init64 = int64(ls) + 1
	}
	gm := &strGmatchState{
		ms:        newStrMatchState(co, s, pattern),
		src:       int(init64),
		lastmatch: -1,
	}
	// Keep the iterator state in a native upvalue as well. Lua's C-closure
	// representation exposes this state through debug.getupvalue/upvalueid.
	stateCell := co.state.newCell(LightUserDataValue(gm))
	iter := co.state.newNative("gmatch_aux", func(ic *Thread, _ []Value) []Value {
		gm.ms.co = ic
		for src := gm.src; src <= gm.ms.srcEnd; src++ {
			gm.ms.reset()
			if e, ok := gm.ms.match(src, 0); ok && e != gm.lastmatch {
				gm.src = e
				gm.lastmatch = e
				return gm.ms.pushCaptures(src, e)
			}
		}
		return nil
	}, stateCell)
	return []Value{NativeValue(iter)}
}

// ---------------------------------------------------------------------------
// gsub
// ---------------------------------------------------------------------------

// expandReplacement expands a string replacement, handling %0, %1..%9 and %%.
func (ms *strMatchState) expandReplacement(news string, s, e int) string {
	var b strings.Builder
	i := 0
	for {
		j := strings.IndexByte(news[i:], '%')
		if j < 0 {
			b.WriteString(news[i:])
			return b.String()
		}
		j += i
		b.WriteString(news[i:j])
		if j+1 >= len(news) {
			ms.co.runtimeError("invalid use of '%%' in replacement string")
		}
		c := news[j+1]
		switch {
		case c == '%':
			b.WriteByte('%')
		case c == '0':
			b.WriteString(ms.src[s:e])
		case c >= '1' && c <= '9':
			v := ms.oneCaptureValue(int(c-'1'), s, e)
			if v.typ == TString {
				b.WriteString(v.str)
			} else {
				b.WriteString(NumberToString(v))
			}
		default:
			ms.co.runtimeError("invalid use of '%%' in replacement string")
		}
		i = j + 2
	}
}

func strGsub(co *Thread, args []Value) []Value {
	src := co.checkStringArg(args, 1)
	pattern := co.checkStringArg(args, 2)

	repl, hasRepl := co.argAt(args, 3)
	if !hasRepl {
		co.argError(3, "string/function/table expected, got no value")
	}
	const (
		replString = iota
		replFunction
		replTable
	)
	replKind := replString
	replStr := ""
	switch {
	case repl.typ == TString:
		replStr = repl.str
	case repl.IsNumber():
		replStr = NumberToString(repl)
	case repl.typ == TFunction:
		replKind = replFunction
	case repl.typ == TTable:
		replKind = replTable
	default:
		co.argError(3, fmt.Sprintf("string/function/table expected, got %s", typeNameOf(repl)))
	}

	ls := len(src)
	maxS := co.optIntegerArg(args, 4, int64(ls)+1)
	p := pattern
	anchor := false
	if len(p) > 0 && p[0] == '^' {
		anchor = true
		p = p[1:]
	}
	ms := newStrMatchState(co, src, p)

	var b strings.Builder
	n := int64(0)
	changed := false
	cur := 0
	lastmatch := -1

	for n < maxS {
		ms.reset()
		e, ok := ms.match(cur, 0)
		if ok && e != lastmatch {
			n++
			switch replKind {
			case replString:
				b.WriteString(ms.expandReplacement(replStr, cur, e))
				changed = true
			case replFunction:
				res := co.callNoYield1(repl, ms.pushCaptures(cur, e))
				if res.Truthy() {
					if res.typ == TString {
						b.WriteString(res.str)
						changed = true
					} else if res.IsNumber() {
						b.WriteString(NumberToString(res))
						changed = true
					} else {
						co.runtimeError("invalid replacement value (a %s)", typeNameOf(res))
					}
				} else {
					b.WriteString(src[cur:e])
				}
			case replTable:
				key := ms.oneCaptureValue(0, cur, e)
				res := co.getTable(repl, key)
				if res.Truthy() {
					if res.typ == TString {
						b.WriteString(res.str)
						changed = true
					} else if res.IsNumber() {
						b.WriteString(NumberToString(res))
						changed = true
					} else {
						co.runtimeError("invalid replacement value (a %s)", typeNameOf(res))
					}
				} else {
					b.WriteString(src[cur:e])
				}
			}
			cur = e
			lastmatch = e
		} else if cur < ls {
			b.WriteByte(src[cur])
			cur++
		} else {
			break
		}
		if anchor {
			break
		}
	}
	if !changed {
		return []Value{StringValue(src), IntValue(n)}
	}
	b.WriteString(src[cur:])
	return []Value{StringValue(b.String()), IntValue(n)}
}
