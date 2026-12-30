package luavm

import (
	"fmt"
	"strings"
)

type tokenKind int

const (
	tkEOF tokenKind = iota
	tkName
	tkInt
	tkFloat
	tkString
	tkOther

	tkAnd
	tkBreak
	tkDo
	tkElse
	tkElseif
	tkEnd
	tkFalse
	tkFor
	tkFunction
	tkGlobal
	tkGoto
	tkIf
	tkIn
	tkLocal
	tkNil
	tkNot
	tkOr
	tkRepeat
	tkReturn
	tkThen
	tkTrue
	tkUntil
	tkWhile

	tkPlus
	tkMinus
	tkStar
	tkSlash
	tkPercent
	tkCaret
	tkHash
	tkAmp
	tkTilde
	tkPipe
	tkShl
	tkShr
	tkIdiv
	tkEq
	tkNe
	tkLe
	tkGe
	tkLt
	tkGt
	tkAssign
	tkLParen
	tkRParen
	tkLBrace
	tkRBrace
	tkLBracket
	tkRBracket
	tkDbColon
	tkSemi
	tkColon
	tkComma
	tkDot
	tkConcat
	tkDots
)

var keywords = map[string]tokenKind{
	"and": tkAnd, "break": tkBreak, "do": tkDo, "else": tkElse,
	"elseif": tkElseif, "end": tkEnd, "false": tkFalse, "for": tkFor,
	"function": tkFunction, "goto": tkGoto, "if": tkIf,
	"in": tkIn, "local": tkLocal, "nil": tkNil, "not": tkNot, "or": tkOr,
	"repeat": tkRepeat, "return": tkReturn, "then": tkThen, "true": tkTrue,
	"until": tkUntil, "while": tkWhile,
}

var tokenNames = map[tokenKind]string{
	tkEOF: "<eof>", tkName: "<name>", tkInt: "<integer>", tkFloat: "<number>",
	tkString: "<string>", tkAnd: "and", tkBreak: "break", tkDo: "do",
	tkElse: "else", tkElseif: "elseif", tkEnd: "end", tkFalse: "false",
	tkFor: "for", tkFunction: "function", tkGlobal: "global", tkGoto: "goto",
	tkIf: "if", tkIn: "in", tkLocal: "local", tkNil: "nil", tkNot: "not",
	tkOr: "or", tkRepeat: "repeat", tkReturn: "return", tkThen: "then",
	tkTrue: "true", tkUntil: "until", tkWhile: "while",
	tkPlus: "+", tkMinus: "-", tkStar: "*", tkSlash: "/", tkPercent: "%",
	tkCaret: "^", tkHash: "#", tkAmp: "&", tkTilde: "~", tkPipe: "|",
	tkShl: "<<", tkShr: ">>", tkIdiv: "//", tkEq: "==", tkNe: "~=",
	tkLe: "<=", tkGe: ">=", tkLt: "<", tkGt: ">", tkAssign: "=",
	tkLParen: "(", tkRParen: ")", tkLBrace: "{", tkRBrace: "}",
	tkLBracket: "[", tkRBracket: "]", tkDbColon: "::", tkSemi: ";",
	tkColon: ":", tkComma: ",", tkDot: ".", tkConcat: "..", tkDots: "...",
}

func (k tokenKind) String() string {
	if s, ok := tokenNames[k]; ok {
		return s
	}
	return "<unknown>"
}

type token struct {
	kind tokenKind
	line int
	s    string
	raw  string
	num  Value
}

func (t token) describe() string {
	switch t.kind {
	case tkEOF:
		return "<eof>"
	case tkName, tkString:
		raw := t.raw
		if raw == "" {
			raw = t.s
		}
		return "'" + raw + "'"
	case tkInt, tkFloat:
		raw := t.raw
		if raw == "" {
			raw = t.s
		}
		return "'" + raw + "'"
	case tkOther:
		if len(t.s) == 1 && (t.s[0] < 32 || t.s[0] >= 127) {
			return fmt.Sprintf("'<\\%d>'", t.s[0])
		}
		return "'" + t.s + "'"
	default:
		return "'" + t.kind.String() + "'"
	}
}

type lexer struct {
	source   string
	name     string // chunk name as given to load ("@file", "=name", or literal)
	shortSrc string
	pos      int
	line     int
	lastLine int
	intern   map[string]string
}

func newLexer(source, chunkName string) *lexer {
	return &lexer{source: source, name: chunkName, shortSrc: shortSource(chunkName), pos: 0, line: 1, intern: make(map[string]string)}
}

// internString canonicalizes equal string literals within a chunk. Lua's
// parser keeps an anchored table of strings for the chunk, so identical
// literals share the same object (observable through string.format("%p")).
func (l *lexer) internString(s string) string {
	if existing, ok := l.intern[s]; ok {
		return existing
	}
	l.intern[s] = s
	return s
}

func shortSource(name string) string {
	if strings.HasPrefix(name, "=") {
		n := name[1:]
		if len(name) > 60 {
			n = n[:59]
		}
		return n
	}
	if strings.HasPrefix(name, "@") {
		n := name[1:]
		if len(name) > 60 {
			n = "..." + n[len(n)-56:]
		}
		return n
	}
	// Lua's luaO_chunkid formats string chunks as [string "..."], stopping at
	// the first newline and truncating with an ellipsis at 45 content bytes.
	n := name
	truncate := false
	if i := strings.IndexByte(n, '\n'); i >= 0 {
		n = n[:i]
		truncate = true
	}
	if len(n) > 45 {
		n = n[:45]
		truncate = true
	}
	if truncate {
		n += "..."
	}
	return `[string "` + n + `"]`
}

func (l *lexer) sourceLine() string {
	// Return the text of the current source line for syntax error messages.
	start := strings.LastIndexByte(l.source[:min(l.pos, len(l.source))], '\n') + 1
	end := strings.IndexByte(l.source[min(l.pos, len(l.source)):], '\n')
	if end < 0 {
		end = len(l.source)
	} else {
		end += min(l.pos, len(l.source))
	}
	s := l.source[start:end]
	s = strings.TrimSuffix(s, "\r")
	return s
}

func (l *lexer) errorf(format string, args ...any) {
	msg := fmt.Sprintf("%s:%d: %s", l.shortSrc, l.line, fmt.Sprintf(format, args...))
	panic(&LuaError{Value: StringValue(msg)})
}

func (l *lexer) syntaxErrorNear(t token, msg string) {
	if msg == "" {
		msg = fmt.Sprintf("unexpected symbol near %s", t.describe())
	} else {
		msg = fmt.Sprintf("%s near %s", msg, t.describe())
	}
	l.errorf("%s", msg)
}

func (l *lexer) eof() bool { return l.pos >= len(l.source) }

func (l *lexer) peek(off int) byte {
	i := l.pos + off
	if i < 0 || i >= len(l.source) {
		return 0
	}
	return l.source[i]
}

func isNewlineByte(c byte) bool { return c == '\n' || c == '\r' }

func isAlphaByte(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
}

func isDigitByte(c byte) bool { return c >= '0' && c <= '9' }

func isAlnumByte(c byte) bool { return isAlphaByte(c) || isDigitByte(c) }

func isHexByte(c byte) bool {
	return isDigitByte(c) || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

// consumeNewline consumes CR, LF, CRLF, or LFCR as one line break.
func (l *lexer) consumeNewline() byte {
	c := l.source[l.pos]
	l.pos++
	if l.pos < len(l.source) {
		d := l.source[l.pos]
		if (c == '\n' && d == '\r') || (c == '\r' && d == '\n') {
			l.pos++
		}
	}
	l.line++
	return c
}

// longBracketLevel checks for [=*[ at pos without consuming anything.
// ok is true for a long bracket, level is the number of '='. invalid is true
// for an unfinished delimiter like [== with no second '['.
func (l *lexer) longBracketLevel() (level int, ok, invalid bool) {
	if l.peek(0) != '[' {
		return 0, false, false
	}
	i := 1
	for l.peek(i) == '=' {
		i++
	}
	if l.peek(i) == '[' {
		return i - 1, true, false
	}
	if i > 1 {
		return 0, false, true
	}
	return 0, false, false
}

func (l *lexer) readLongString(level int, isComment bool, startLine int) string {
	// consume the opening bracket
	l.pos += level + 2
	if l.peek(0) == '\n' || l.peek(0) == '\r' {
		l.consumeNewline()
	}
	var b strings.Builder
	for {
		if l.eof() {
			what := "string"
			if isComment {
				what = "comment"
			}
			l.errorf("unfinished long %s (starting at line %d) near <eof>", what, startLine)
		}
		c := l.source[l.pos]
		if c == ']' {
			// Check for ]==...=] at this position.
			i := 1
			for l.pos+i < len(l.source) && l.source[l.pos+i] == '=' {
				i++
			}
			if l.pos+i < len(l.source) && l.source[l.pos+i] == ']' && i-1 == level {
				l.pos += i + 1
				return l.internString(b.String())
			}
		}
		if c == '\n' || c == '\r' {
			l.consumeNewline()
			if !isComment {
				b.WriteByte('\n')
			}
			continue
		}
		l.pos++
		if !isComment {
			b.WriteByte(c)
		}
	}
}

func (l *lexer) readShortString(delim byte) string {
	startPos := l.pos
	l.pos++ // opening delimiter
	var b strings.Builder
	for {
		if l.eof() {
			l.errorf("unfinished string near <eof>")
		}
		c := l.source[l.pos]
		if c == delim {
			l.pos++
			return l.internString(b.String())
		}
		if c == '\n' || c == '\r' {
			l.errorNearToken(startPos, false, "unfinished string")
		}
		if c != '\\' {
			b.WriteByte(c)
			l.pos++
			continue
		}
		l.pos++ // backslash
		if l.eof() {
			continue
		}
		e := l.source[l.pos]
		switch e {
		case 'a':
			b.WriteByte('\a')
			l.pos++
		case 'b':
			b.WriteByte('\b')
			l.pos++
		case 'f':
			b.WriteByte('\f')
			l.pos++
		case 'n':
			b.WriteByte('\n')
			l.pos++
		case 'r':
			b.WriteByte('\r')
			l.pos++
		case 't':
			b.WriteByte('\t')
			l.pos++
		case 'v':
			b.WriteByte('\v')
			l.pos++
		case '\\', '"', '\'':
			b.WriteByte(e)
			l.pos++
		case '\n', '\r':
			l.consumeNewline()
			b.WriteByte('\n')
		case 'z':
			l.pos++
			for !l.eof() {
				c := l.source[l.pos]
				if c == '\n' || c == '\r' {
					l.consumeNewline()
				} else if isSpace(c) {
					l.pos++
				} else {
					break
				}
			}
		case 'x':
			l.pos++
			if !isHexByte(l.peek(0)) {
				l.errorNearToken(startPos, l.pos < len(l.source), "hexadecimal digit expected")
			}
			hi := hexByte(l.source[l.pos])
			l.pos++
			if !isHexByte(l.peek(0)) {
				l.errorNearToken(startPos, l.pos < len(l.source), "hexadecimal digit expected")
			}
			b.WriteByte(hi<<4 | hexByte(l.source[l.pos]))
			l.pos++
		case 'u':
			l.pos++
			if l.peek(0) != '{' {
				l.errorNearToken(startPos, l.pos < len(l.source), "missing '{'")
			}
			l.pos++
			if !isHexByte(l.peek(0)) {
				l.errorNearToken(startPos, l.pos < len(l.source), "hexadecimal digit expected")
			}
			var r uint32
			for isHexByte(l.peek(0)) {
				if r > (0x7FFFFFFF >> 4) {
					l.errorNearToken(startPos, l.pos < len(l.source), "UTF-8 value too large")
				}
				r = r<<4 | uint32(hexByte(l.source[l.pos]))
				l.pos++
			}
			if l.peek(0) != '}' {
				l.errorNearToken(startPos, l.pos < len(l.source), "missing '}'")
			}
			l.pos++
			b.Write(utf8EncodeLua(r))
		default:
			if e < '0' || e > '9' {
				l.errorNearToken(startPos, l.pos < len(l.source), "invalid escape sequence")
			}
			r := 0
			for i := 0; i < 3 && isDigitByte(l.peek(0)); i++ {
				r = r*10 + int(l.source[l.pos]-'0')
				l.pos++
			}
			if r > 255 {
				l.errorNearToken(startPos, l.pos < len(l.source), "decimal escape too large")
			}
			b.WriteByte(byte(r))
		}
	}
}

func (l *lexer) errorNearToken(start int, includeCurrent bool, format string, args ...any) {
	end := l.pos
	if includeCurrent && end < len(l.source) {
		end++
	}
	if start < 0 || start > end {
		start = end
	}
	l.errorf("%s near '%s'", fmt.Sprintf(format, args...), l.source[start:end])
}

func hexByte(c byte) byte {
	switch {
	case c >= '0' && c <= '9':
		return c - '0'
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10
	default:
		return c - 'A' + 10
	}
}

// utf8EncodeLua is luaO_utf8esc: Lua accepts code points up to 2^31-1 and
// uses the original (up to six-byte) UTF-8 encoding.
func utf8EncodeLua(x uint32) []byte {
	var buf [8]byte
	n := 1
	if x < 0x80 {
		buf[7] = byte(x)
	} else {
		mfb := uint32(0x3f)
		for {
			buf[8-n] = byte(0x80 | (x & 0x3f))
			n++
			x >>= 6
			mfb >>= 1
			if x <= mfb {
				break
			}
		}
		buf[8-n] = byte((^mfb << 1) | x)
	}
	out := make([]byte, n)
	copy(out, buf[8-n:])
	return out
}

func (l *lexer) readNumeral(first byte) token {
	start := l.pos
	startLine := l.line
	expo := "eE"
	if first == '.' {
		l.pos++
	} else {
		l.pos++
		if first == '0' && (l.peek(0) == 'x' || l.peek(0) == 'X') {
			l.pos++
			expo = "pP"
		}
	}
	for {
		c := l.peek(0)
		if c == expo[0] || c == expo[1] {
			l.pos++
			if l.peek(0) == '+' || l.peek(0) == '-' {
				l.pos++
			}
		} else if isHexByte(c) || c == '.' {
			l.pos++
		} else {
			break
		}
	}
	if isAlphaByte(l.peek(0)) {
		l.pos++
	}
	text := l.source[start:l.pos]
	v, ok := ParseLuaNumber(text)
	if !ok {
		l.errorf("malformed number near '%s'", text)
	}
	if v.typ == TInt {
		return token{kind: tkInt, line: startLine, s: text, raw: text, num: v}
	}
	return token{kind: tkFloat, line: startLine, s: text, raw: text, num: v}
}

func (l *lexer) nextToken() token {
	for {
		if l.eof() {
			return token{kind: tkEOF, line: l.line}
		}
		c := l.source[l.pos]
		switch c {
		case '\n', '\r':
			l.consumeNewline()
			continue
		case ' ', '\f', '\t', '\v':
			l.pos++
			continue
		case '-':
			if l.peek(1) != '-' {
				l.pos++
				return token{kind: tkMinus, line: l.line}
			}
			l.pos += 2
			if l.peek(0) == '[' {
				level, ok, _ := l.longBracketLevel()
				if ok {
					startLine := l.line
					l.readLongString(level, true, startLine)
					continue
				}
			}
			for !l.eof() && l.peek(0) != '\n' && l.peek(0) != '\r' {
				l.pos++
			}
			continue
		case '[':
			level, ok, invalid := l.longBracketLevel()
			if ok {
				startLine := l.line
				rawStart := l.pos
				s := l.readLongString(level, false, startLine)
				return token{kind: tkString, line: startLine, s: s, raw: l.source[rawStart:l.pos]}
			}
			if invalid {
				l.errorf("invalid long string delimiter near '%s'", l.source[l.pos:min(l.pos+3, len(l.source))])
			}
			l.pos++
			return token{kind: tkLBracket, line: l.line}
		case '=':
			l.pos++
			if l.peek(0) == '=' {
				l.pos++
				return token{kind: tkEq, line: l.line}
			}
			return token{kind: tkAssign, line: l.line}
		case '<':
			l.pos++
			if l.peek(0) == '=' {
				l.pos++
				return token{kind: tkLe, line: l.line}
			}
			if l.peek(0) == '<' {
				l.pos++
				return token{kind: tkShl, line: l.line}
			}
			return token{kind: tkLt, line: l.line}
		case '>':
			l.pos++
			if l.peek(0) == '=' {
				l.pos++
				return token{kind: tkGe, line: l.line}
			}
			if l.peek(0) == '>' {
				l.pos++
				return token{kind: tkShr, line: l.line}
			}
			return token{kind: tkGt, line: l.line}
		case '/':
			l.pos++
			if l.peek(0) == '/' {
				l.pos++
				return token{kind: tkIdiv, line: l.line}
			}
			return token{kind: tkSlash, line: l.line}
		case '~':
			l.pos++
			if l.peek(0) == '=' {
				l.pos++
				return token{kind: tkNe, line: l.line}
			}
			return token{kind: tkTilde, line: l.line}
		case ':':
			l.pos++
			if l.peek(0) == ':' {
				l.pos++
				return token{kind: tkDbColon, line: l.line}
			}
			return token{kind: tkColon, line: l.line}
		case '"', '\'':
			line := l.line
			rawStart := l.pos
			s := l.readShortString(c)
			return token{kind: tkString, line: line, s: s, raw: l.source[rawStart:l.pos]}
		case '.':
			line := l.line
			if l.peek(1) == '.' {
				if l.peek(2) == '.' {
					l.pos += 3
					return token{kind: tkDots, line: line}
				}
				l.pos += 2
				return token{kind: tkConcat, line: line}
			}
			if isDigitByte(l.peek(1)) {
				return l.readNumeral('.')
			}
			l.pos++
			return token{kind: tkDot, line: line}
		case '+':
			l.pos++
			return token{kind: tkPlus, line: l.line}
		case '*':
			l.pos++
			return token{kind: tkStar, line: l.line}
		case '%':
			l.pos++
			return token{kind: tkPercent, line: l.line}
		case '^':
			l.pos++
			return token{kind: tkCaret, line: l.line}
		case '#':
			l.pos++
			return token{kind: tkHash, line: l.line}
		case '&':
			l.pos++
			return token{kind: tkAmp, line: l.line}
		case '|':
			l.pos++
			return token{kind: tkPipe, line: l.line}
		case '(':
			l.pos++
			return token{kind: tkLParen, line: l.line}
		case ')':
			l.pos++
			return token{kind: tkRParen, line: l.line}
		case '{':
			l.pos++
			return token{kind: tkLBrace, line: l.line}
		case '}':
			l.pos++
			return token{kind: tkRBrace, line: l.line}
		case ']':
			l.pos++
			return token{kind: tkRBracket, line: l.line}
		case ';':
			l.pos++
			return token{kind: tkSemi, line: l.line}
		case ',':
			l.pos++
			return token{kind: tkComma, line: l.line}
		}
		if isDigitByte(c) {
			return l.readNumeral(c)
		}
		if isAlphaByte(c) {
			start := l.pos
			line := l.line
			for !l.eof() && isAlnumByte(l.peek(0)) {
				l.pos++
			}
			word := l.source[start:l.pos]
			if k, ok := keywords[word]; ok {
				return token{kind: k, line: line, s: word, raw: word}
			}
			return token{kind: tkName, line: line, s: word, raw: word}
		}
		// Lua treats any other byte as a single-character token.
		line := l.line
		l.pos++
		ch := l.source[l.pos-1 : l.pos]
		return token{kind: tkOther, line: line, s: ch, raw: ch}
	}
}
