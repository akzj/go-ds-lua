package luavm

import (
	"fmt"
	"math"
	"math/bits"
	"strconv"
	"strings"
	"unsafe"
)

// formatSpec holds the parsed flags, width and precision of a conversion
// specification. The conversion specifier itself is not stored.
type formatSpec struct {
	minus, plus, space, hash, zero bool
	width                          int
	prec                           int
	hasPrec                        bool
}

// installStringFormatFunctions adds string.format to the provided string
// library table.
func (s *State) installStringFormatFunctions(t *Table) {
	s.setTableFunc(t, "format", func(co *Thread, args []Value) []Value {
		format := co.checkStringArg(args, 1)
		var rest []Value
		if len(args) > 1 {
			rest = args[1:]
		}
		return []Value{StringValue(formatLuaString(co, format, rest))}
	})
}

// formatLuaString implements string.format. format is the format string and
// args are the arguments that follow it (Lua argument #2 onwards).
func formatLuaString(co *Thread, format string, args []Value) string {
	// The C implementation indexes arguments starting at 1, with the format
	// string as argument 1. Build a matching slice so that arg errors report
	// the same argument numbers and type names as luaL_* helpers.
	allArgs := make([]Value, 0, len(args)+1)
	allArgs = append(allArgs, StringValue(format))
	allArgs = append(allArgs, args...)

	var b strings.Builder
	nextArg := 0

	for i := 0; i < len(format); {
		c := format[i]
		if c != '%' {
			b.WriteByte(c)
			i++
			continue
		}
		i++
		if i < len(format) && format[i] == '%' {
			b.WriteByte('%')
			i++
			continue
		}

		// A conversion consumes one argument. C checks for a missing value
		// before it even parses the conversion specifier.
		argIndex := nextArg + 2
		if nextArg >= len(args) {
			co.argError(argIndex, "no value")
		}
		arg := args[nextArg]
		nextArg++

		// getformat: copy flags, width and precision up to (and including)
		// the conversion specifier. A width/precision can never start with
		// '0', because '0' is treated as a flag. Conversion specifications
		// longer than 20 modifier characters are rejected by C.
		start := i
		span := 0
		for start+span < len(format) && isFormatModifierByte(format[start+span]) {
			span++
			if span >= 21 {
				co.runtimeError("invalid format (too long)")
			}
		}
		mods := format[start : start+span]
		haveSpec := start+span < len(format)
		var spec byte
		if haveSpec {
			spec = format[start+span]
		}
		if haveSpec {
			i = start + span + 1
		} else {
			i = start + span // == len(format)
		}

		// form is the full specification used by C error messages. An
		// embedded (or implicit) NUL acts as the end of the C string there.
		baseForm := "%" + mods
		if !haveSpec || spec == 0 {
			co.runtimeError("invalid conversion '%s' to 'format'", baseForm)
		}
		form := baseForm + string(spec)

		switch spec {
		case 'c':
			formatCheckSpec(co, form, "-", false)
			n := formatCheckInteger(co, allArgs, argIndex, arg)
			f := parseFormatSpec(mods, "-")
			body := string([]byte{byte(n)})
			b.WriteString(formatPad(body, f))
		case 'd', 'i':
			n := formatCheckInteger(co, allArgs, argIndex, arg)
			formatCheckSpec(co, form, "-+0 ", true)
			f := parseFormatSpec(mods, "-+0 ")
			b.WriteString(formatSignedInt(n, f))
		case 'u':
			n := formatCheckInteger(co, allArgs, argIndex, arg)
			formatCheckSpec(co, form, "-0", true)
			f := parseFormatSpec(mods, "-0")
			b.WriteString(formatUnsignedInt(uint64(n), 10, false, false, f))
		case 'o':
			n := formatCheckInteger(co, allArgs, argIndex, arg)
			formatCheckSpec(co, form, "-#0", true)
			f := parseFormatSpec(mods, "-#0")
			b.WriteString(formatUnsignedInt(uint64(n), 8, false, true, f))
		case 'x', 'X':
			n := formatCheckInteger(co, allArgs, argIndex, arg)
			formatCheckSpec(co, form, "-#0", true)
			f := parseFormatSpec(mods, "-#0")
			b.WriteString(formatUnsignedInt(uint64(n), 16, spec == 'X', false, f))
		case 'a', 'A':
			formatCheckSpec(co, form, "-+#0 ", true)
			v := formatCheckNumber(co, allArgs, argIndex, arg)
			f := parseFormatSpec(mods, "-+#0 ")
			b.WriteString(formatFloat(v, spec, f))
		case 'f', 'e', 'E', 'g', 'G':
			v := formatCheckNumber(co, allArgs, argIndex, arg)
			formatCheckSpec(co, form, "-+#0 ", true)
			f := parseFormatSpec(mods, "-+#0 ")
			b.WriteString(formatFloat(v, spec, f))
		case 'p':
			formatCheckSpec(co, form, "-", false)
			f := parseFormatSpec(mods, "-")
			if ptr, ok := formatPointer(co, arg); ok {
				b.WriteString(formatPad(ptr, f))
			} else {
				b.WriteString(formatPad("(null)", f))
			}
		case 'q':
			if len(mods) != 0 {
				co.runtimeError("specifier '%%q' cannot have modifiers")
			}
			switch arg.typ {
			case TString:
				b.WriteString(quoteLuaString(arg.str))
			case TInt:
				n := arg.Int()
				if n == math.MinInt64 {
					b.WriteString("0x")
					b.WriteString(strconv.FormatUint(uint64(n), 16))
				} else {
					b.WriteString(strconv.FormatInt(n, 10))
				}
			case TFloat:
				b.WriteString(quoteLuaFloat(arg.Float()))
			case TNil, TBool:
				b.WriteString(co.tostringValue(arg))
			default:
				co.argError(argIndex, "value has no literal form")
			}
		case 's':
			s := co.tostringValue(arg)
			if len(mods) == 0 {
				b.WriteString(s)
			} else {
				if strings.IndexByte(s, 0) >= 0 {
					co.argError(argIndex, "string contains zeros")
				}
				formatCheckSpec(co, form, "-", true)
				f := parseFormatSpec(mods, "-")
				if !f.hasPrec && len(s) >= 100 {
					// C's optimization: long strings without precision are
					// appended as-is (width and flags are ignored).
					b.WriteString(s)
				} else {
					if f.hasPrec && len(s) > f.prec {
						s = s[:f.prec]
					}
					b.WriteString(formatPad(s, f))
				}
			}
		default:
			co.runtimeError("invalid conversion '%s' to 'format'", form)
		}
	}
	return b.String()
}

func isFormatModifierByte(c byte) bool {
	switch c {
	case '-', '+', '#', '0', ' ', '1', '2', '3', '4', '5', '6', '7', '8', '9', '.':
		return true
	}
	return false
}

func isASCIIDigit(c byte) bool { return c >= '0' && c <= '9' }

func isASCIIAlpha(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// formatCheckSpec implements the C checkformat function. form includes the
// leading '%' and the final conversion specifier. flags is the set of flags
// accepted by the conversion and precisionOK tells whether a precision is
// accepted.
func formatCheckSpec(co *Thread, form, flags string, precisionOK bool) {
	pos := 1 // skip '%'
	for pos < len(form) && strings.IndexByte(flags, form[pos]) >= 0 {
		pos++
	}
	if pos < len(form) && form[pos] != '0' {
		// Width consists of at most two digits.
		if pos < len(form) && isASCIIDigit(form[pos]) {
			pos++
			if pos < len(form) && isASCIIDigit(form[pos]) {
				pos++
			}
		}
		if precisionOK && pos < len(form) && form[pos] == '.' {
			pos++
			if pos < len(form) && isASCIIDigit(form[pos]) {
				pos++
				if pos < len(form) && isASCIIDigit(form[pos]) {
					pos++
				}
			}
		}
	}
	if pos >= len(form) || !isASCIIAlpha(form[pos]) {
		co.runtimeError("invalid conversion specification: '%s'", form)
	}
}

// parseFormatSpec parses an already validated sequence of flags, width and
// optional precision. flags must be the flag set accepted by the conversion.
func parseFormatSpec(mods, flags string) formatSpec {
	var f formatSpec
	i := 0
	for i < len(mods) && strings.IndexByte(flags, mods[i]) >= 0 {
		switch mods[i] {
		case '-':
			f.minus = true
		case '+':
			f.plus = true
		case ' ':
			f.space = true
		case '#':
			f.hash = true
		case '0':
			f.zero = true
		}
		i++
	}
	for i < len(mods) && isASCIIDigit(mods[i]) {
		f.width = f.width*10 + int(mods[i]-'0')
		i++
	}
	if i < len(mods) && mods[i] == '.' {
		i++
		f.hasPrec = true
		for i < len(mods) && isASCIIDigit(mods[i]) {
			f.prec = f.prec*10 + int(mods[i]-'0')
			i++
		}
	}
	return f
}

func formatCheckInteger(co *Thread, all []Value, argIndex int, v Value) int64 {
	nv, ok := co.numberValue(v)
	if !ok {
		co.badArgType(argIndex, all, "number")
	}
	n, ok := nv.AsInteger()
	if !ok {
		co.argError(argIndex, "number has no integer representation")
	}
	return n
}

func formatCheckNumber(co *Thread, all []Value, argIndex int, v Value) float64 {
	nv, ok := co.numberValue(v)
	if !ok {
		co.badArgType(argIndex, all, "number")
	}
	return toFloat(nv)
}

// formatPad applies a width to a string-like result (used for c, p and s
// conversions, whose only accepted flag is '-').
func formatPad(body string, f formatSpec) string {
	if f.width <= len(body) {
		return body
	}
	pad := strings.Repeat(" ", f.width-len(body))
	if f.minus {
		return body + pad
	}
	return pad + body
}

// formatAssembly assembles a sign, an optional prefix ("0x"), digits and the
// width padding. zeroAfterPrefix is used for hexadecimal output, where zero
// padding goes after the "0x" prefix. zeroOK tells whether the '0' flag may
// pad at all (it is ignored for integers when a precision is present).
func formatAssembly(sign, prefix, digits string, f formatSpec, zeroOK, zeroAfterPrefix bool) string {
	bodyLen := len(sign) + len(prefix) + len(digits)
	if f.width <= bodyLen {
		return sign + prefix + digits
	}
	pad := f.width - bodyLen
	if f.minus {
		return sign + prefix + digits + strings.Repeat(" ", pad)
	}
	if f.zero && zeroOK {
		if zeroAfterPrefix && prefix != "" {
			return sign + prefix + strings.Repeat("0", pad) + digits
		}
		return sign + strings.Repeat("0", pad) + prefix + digits
	}
	return strings.Repeat(" ", pad) + sign + prefix + digits
}

func formatSignedInt(n int64, f formatSpec) string {
	var mag uint64
	var sign string
	if n < 0 {
		mag = -uint64(n)
		sign = "-"
	} else {
		mag = uint64(n)
		if f.plus {
			sign = "+"
		} else if f.space {
			sign = " "
		}
	}
	digits := strconv.FormatUint(mag, 10)
	if f.hasPrec {
		if f.prec == 0 && mag == 0 {
			digits = ""
		} else if len(digits) < f.prec {
			digits = strings.Repeat("0", f.prec-len(digits)) + digits
		}
	}
	return formatAssembly(sign, "", digits, f, !f.hasPrec, false)
}

func formatUnsignedInt(mag uint64, base int, upper, octal bool, f formatSpec) string {
	digits := strconv.FormatUint(mag, base)
	if upper {
		digits = strings.ToUpper(digits)
	}
	if f.hasPrec {
		if f.prec == 0 && mag == 0 {
			digits = ""
		} else if len(digits) < f.prec {
			digits = strings.Repeat("0", f.prec-len(digits)) + digits
		}
	}
	prefix := ""
	if f.hash {
		if octal {
			if digits == "" || digits[0] != '0' {
				digits = "0" + digits
			}
		} else if base == 16 && mag != 0 {
			if upper {
				prefix = "0X"
			} else {
				prefix = "0x"
			}
		}
	}
	return formatAssembly("", prefix, digits, f, !f.hasPrec, true)
}

func formatFloat(v float64, spec byte, f formatSpec) string {
	upper := spec == 'A' || spec == 'E' || spec == 'G'
	if math.IsNaN(v) {
		// The reference C library ignores the sign bit and the sign flags
		// for NaNs, and never zero-pads them.
		body := "nan"
		if upper {
			body = "NAN"
		}
		return formatPad(body, formatSpec{minus: f.minus, width: f.width})
	}
	if math.IsInf(v, 0) {
		sign := ""
		if math.IsInf(v, -1) {
			sign = "-"
		} else if f.plus {
			sign = "+"
		} else if f.space {
			sign = " "
		}
		body := "inf"
		if upper {
			body = "INF"
		}
		return formatPad(sign+body, formatSpec{minus: f.minus, width: f.width})
	}

	sign := ""
	if math.Signbit(v) {
		sign = "-"
	} else if f.plus {
		sign = "+"
	} else if f.space {
		sign = " "
	}
	abs := math.Abs(v)
	prefix, body := formatFiniteFloatBody(abs, spec, f)
	baseLen := len(sign) + len(prefix) + len(body)
	if f.width <= baseLen {
		return sign + prefix + body
	}
	pad := f.width - baseLen
	if f.minus {
		return sign + prefix + body + strings.Repeat(" ", pad)
	}
	if f.zero {
		// For floats the '0' flag is honored even when a precision was
		// given; zeroes go after the sign and the hexadecimal prefix.
		if prefix != "" {
			return sign + prefix + strings.Repeat("0", pad) + body
		}
		return sign + strings.Repeat("0", pad) + body
	}
	return strings.Repeat(" ", pad) + sign + prefix + body
}

// formatFiniteFloatBody formats a non-negative finite value. It returns the
// optional "0x"/"0X" prefix separately so that callers can insert zero
// padding after the prefix.
func formatFiniteFloatBody(v float64, spec byte, f formatSpec) (prefix, body string) {
	switch spec {
	case 'a', 'A':
		upper := spec == 'A'
		return formatHexFloatBody(v, upper, f)
	case 'f':
		prec := 6
		if f.hasPrec {
			prec = f.prec
		}
		body = strconv.FormatFloat(v, 'f', prec, 64)
		if f.hash && prec == 0 {
			body += "."
		}
		return "", body
	case 'e', 'E':
		prec := 6
		if f.hasPrec {
			prec = f.prec
		}
		style := byte('e')
		if spec == 'E' {
			style = 'E'
		}
		body = strconv.FormatFloat(v, style, prec, 64)
		if f.hash && prec == 0 {
			// Insert the decimal point before the exponent.
			if idx := strings.IndexAny(body, "eE"); idx >= 0 {
				body = body[:idx] + "." + body[idx:]
			}
		}
		return "", body
	case 'g', 'G':
		return "", formatGBody(v, spec == 'G', f)
	}
	return "", ""
}

func formatGBody(v float64, upper bool, f formatSpec) string {
	p := 6
	if f.hasPrec {
		p = f.prec
	}
	if p == 0 {
		p = 1
	}
	// Determine the decimal exponent of the value after rounding to p
	// significant digits. Formatting with style 'e' gives exactly that.
	es := strconv.FormatFloat(v, 'e', p-1, 64)
	exp := 0
	if idx := strings.IndexByte(es, 'e'); idx >= 0 {
		exp, _ = strconv.Atoi(es[idx+1:])
	}
	var s string
	if exp < -4 || exp >= p {
		s = es
		if f.hash {
			if p-1 == 0 {
				if idx := strings.IndexByte(s, 'e'); idx >= 0 {
					s = s[:idx] + "." + s[idx:]
				}
			}
		} else {
			s = trimGZeros(s)
		}
	} else {
		dec := p - 1 - exp
		if dec < 0 {
			dec = 0
		}
		s = strconv.FormatFloat(v, 'f', dec, 64)
		if f.hash {
			if dec == 0 {
				s += "."
			}
		} else {
			s = trimGZeros(s)
		}
	}
	if upper {
		s = strings.Replace(s, "e", "E", 1)
	}
	return s
}

// trimGZeros removes the trailing fractional zeroes (and a trailing decimal
// point) produced for %g, preserving the exponent.
func trimGZeros(s string) string {
	idx := strings.IndexAny(s, "eE")
	mant := s
	exp := ""
	if idx >= 0 {
		mant = s[:idx]
		exp = s[idx:]
	}
	if strings.IndexByte(mant, '.') >= 0 {
		mant = strings.TrimRight(mant, "0")
		mant = strings.TrimRight(mant, ".")
	}
	return mant + exp
}

// formatHexFloatBody formats a non-negative finite value as %a/%A. The C
// library normalizes subnormal values, may let the leading digit become 2
// after rounding, and (on the reference platform) rounds ties toward zero.
func formatHexFloatBody(v float64, upper bool, f formatSpec) (prefix, body string) {
	prefix = "0x"
	expChar := byte('p')
	digitsChars := "0123456789abcdef"
	if upper {
		prefix = "0X"
		expChar = 'P'
		digitsChars = "0123456789ABCDEF"
	}

	bv := math.Float64bits(v)
	expBits := int((bv >> 52) & 0x7ff)
	frac := bv & ((uint64(1) << 52) - 1)

	leading := 0
	exp := 0
	var fracBits uint64
	if expBits == 0 {
		if frac != 0 {
			k := bits.Len64(frac) - 1
			leading = 1
			exp = k - 1074
			rest := frac & ((uint64(1) << uint(k)) - 1)
			fracBits = rest << uint(52-k)
		}
	} else {
		leading = 1
		exp = expBits - 1023
		fracBits = frac
	}

	var nibs [13]int
	for i := 0; i < 13; i++ {
		nibs[i] = int((fracBits >> uint((12-i)*4)) & 0xf)
	}

	var emit []int
	if f.hasPrec {
		emit = make([]int, f.prec)
		for i := 0; i < f.prec && i < 13; i++ {
			emit[i] = nibs[i]
		}
		if f.prec < 13 {
			next := nibs[f.prec]
			roundUp := next > 8
			if next == 8 {
				// The reference C library only considers the low bit of
				// the following hex digit when the first discarded digit
				// is exactly 8; all later bits are ignored. Reproduce
				// that tie-breaking behavior exactly.
				second := 0
				if f.prec+1 < 13 {
					second = nibs[f.prec+1]
				}
				roundUp = second&1 != 0
			}
			if roundUp {
				carry := 1
				for i := len(emit) - 1; i >= 0 && carry > 0; i-- {
					v := emit[i] + carry
					if v >= 16 {
						emit[i] = v - 16
					} else {
						emit[i] = v
						carry = 0
					}
				}
				if carry > 0 {
					leading++
				}
			}
		}
	} else {
		last := 12
		for last >= 0 && nibs[last] == 0 {
			last--
		}
		if last >= 0 {
			emit = append(emit, nibs[:last+1]...)
		}
	}

	var b strings.Builder
	b.WriteByte(digitsChars[leading])
	if len(emit) > 0 {
		b.WriteByte('.')
		for _, d := range emit {
			b.WriteByte(digitsChars[d])
		}
	} else if f.hash {
		b.WriteByte('.')
	}
	b.WriteByte(expChar)
	if exp >= 0 {
		b.WriteByte('+')
		b.WriteString(strconv.Itoa(exp))
	} else {
		b.WriteByte('-')
		b.WriteString(strconv.Itoa(-exp))
	}
	return prefix, b.String()
}

// formatPointer returns a pointer representation for the types for which
// lua_topointer yields a non-NULL pointer. Strings, numbers, booleans and nil
// are reported as NULL by this VM, matching string.format("%p", ...) per the
// VM's value representation.
func formatPointer(co *Thread, v Value) (string, bool) {
	switch v.typ {
	case TString:
		s := v.str
		if len(s) <= 40 {
			s = co.state.canonicalShortString(s)
		}
		p := unsafe.StringData(s)
		if p == nil {
			p = &formatEmptyStringAnchor
		}
		return fmt.Sprintf("%p", p), true
	case TTable:
		if t := v.Table(); t != nil {
			return fmt.Sprintf("%p", t), true
		}
	case TFunction:
		if v.ptr != nil {
			return fmt.Sprintf("%p", v.ptr), true
		}
	case TUserData:
		if u := v.UserData(); u != nil {
			return fmt.Sprintf("%p", u), true
		}
	case TThread:
		if t := v.Thread(); t != nil {
			return fmt.Sprintf("%p", t), true
		}
	case TLightUserData:
		if v.ptr != nil {
			return fmt.Sprintf("%p", v.ptr), true
		}
	}
	return "", false
}

var formatEmptyStringAnchor byte

// quoteLuaString implements the %q quoting of strings from luaL_addquoted.
func quoteLuaString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '"' || c == '\\' || c == '\n':
			b.WriteByte('\\')
			b.WriteByte(c)
		case c < 0x20 || c == 0x7f:
			if i+1 < len(s) && s[i+1] >= '0' && s[i+1] <= '9' {
				b.WriteString(fmt.Sprintf("\\%03d", int(c)))
			} else {
				b.WriteString(fmt.Sprintf("\\%d", int(c)))
			}
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// quoteLuaFloat implements %q for floats as in the C quotefloat helper.
func quoteLuaFloat(v float64) string {
	if math.IsInf(v, 1) {
		return "1e9999"
	}
	if math.IsInf(v, -1) {
		return "-1e9999"
	}
	if math.IsNaN(v) {
		return "(0/0)"
	}
	sign := ""
	if math.Signbit(v) {
		sign = "-"
	}
	prefix, body := formatHexFloatBody(math.Abs(v), false, formatSpec{})
	return sign + prefix + body
}
