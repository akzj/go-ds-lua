package luavm

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Type is the Lua type tag of a Value.
type Type uint8

const (
	TNil Type = iota
	TBool
	TInt
	TFloat
	TString
	TTable
	TFunction
	TUserData
	TThread
	TLightUserData
)

func (t Type) String() string {
	switch t {
	case TNil:
		return "nil"
	case TBool:
		return "boolean"
	case TInt, TFloat:
		return "number"
	case TString:
		return "string"
	case TTable:
		return "table"
	case TFunction:
		return "function"
	case TUserData:
		return "userdata"
	case TThread:
		return "thread"
	case TLightUserData:
		return "userdata"
	}
	return "unknown"
}

// Value is a Lua value. The zero Value is nil.
type Value struct {
	typ Type
	num uint64
	str string
	ptr any
}

var Nil = Value{}

func BoolValue(b bool) Value {
	if b {
		return Value{typ: TBool, num: 1}
	}
	return Value{typ: TBool}
}

func IntValue(i int64) Value {
	return Value{typ: TInt, num: uint64(i)}
}

func FloatValue(f float64) Value {
	return Value{typ: TFloat, num: math.Float64bits(f)}
}

func StringValue(s string) Value {
	return Value{typ: TString, str: s}
}

func TableValue(t *Table) Value {
	if t == nil {
		return Nil
	}
	return Value{typ: TTable, ptr: t}
}

func ClosureValue(c *Closure) Value {
	return Value{typ: TFunction, ptr: c}
}

func NativeValue(n *NativeFunction) Value {
	return Value{typ: TFunction, ptr: n}
}

func UserDataValue(u *UserData) Value {
	if u == nil {
		return Nil
	}
	return Value{typ: TUserData, ptr: u}
}

func ThreadValue(t *Thread) Value {
	if t == nil {
		return Nil
	}
	return Value{typ: TThread, ptr: t}
}

func LightUserDataValue(p any) Value {
	return Value{typ: TLightUserData, ptr: p}
}

func (v Value) Type() Type { return v.typ }

func (v Value) IsNil() bool      { return v.typ == TNil }
func (v Value) IsBool() bool     { return v.typ == TBool }
func (v Value) IsInt() bool      { return v.typ == TInt }
func (v Value) IsFloat() bool    { return v.typ == TFloat }
func (v Value) IsNumber() bool   { return v.typ == TInt || v.typ == TFloat }
func (v Value) IsString() bool   { return v.typ == TString }
func (v Value) IsTable() bool    { return v.typ == TTable }
func (v Value) IsFunction() bool { return v.typ == TFunction }
func (v Value) IsThread() bool   { return v.typ == TThread }

// Truthy implements Lua truthiness.
func (v Value) Truthy() bool {
	return v.typ != TNil && !(v.typ == TBool && v.num == 0)
}

func (v Value) Bool() bool { return v.num != 0 }
func (v Value) Int() int64 { return int64(v.num) }
func (v Value) Float() float64 {
	return math.Float64frombits(v.num)
}
func (v Value) Str() string { return v.str }

func (v Value) Table() *Table {
	if v.typ != TTable {
		return nil
	}
	return v.ptr.(*Table)
}

func (v Value) Function() any { return v.ptr }

func (v Value) Closure() *Closure {
	c, _ := v.ptr.(*Closure)
	return c
}

func (v Value) Native() *NativeFunction {
	n, _ := v.ptr.(*NativeFunction)
	return n
}

func (v Value) UserData() *UserData {
	u, _ := v.ptr.(*UserData)
	return u
}

func (v Value) Thread() *Thread {
	t, _ := v.ptr.(*Thread)
	return t
}

func (v Value) Ptr() any { return v.ptr }

// AsNumber returns the numeric value as a float, converting integers.
func (v Value) AsNumber() (float64, bool) {
	switch v.typ {
	case TInt:
		return float64(int64(v.num)), true
	case TFloat:
		return v.Float(), true
	}
	return 0, false
}

// AsInteger converts a numeric value to an integer if it has an exact
// integer representation.
func (v Value) AsInteger() (int64, bool) {
	switch v.typ {
	case TInt:
		return int64(v.num), true
	case TFloat:
		return FloatToInteger(v.Float())
	}
	return 0, false
}

func FloatToInteger(f float64) (int64, bool) {
	if math.IsNaN(f) || math.IsInf(f, 0) || f != math.Trunc(f) {
		return 0, false
	}
	if f < -9223372036854775808.0 || f >= 9223372036854775808.0 {
		return 0, false
	}
	return int64(f), true
}

// RawEqual implements luaV_rawequalobj, without metamethods.
func RawEqual(a, b Value) bool {
	if a.typ != b.typ {
		if a.typ == TInt && b.typ == TFloat {
			return intFloatEqual(a.Int(), b.Float())
		}
		if a.typ == TFloat && b.typ == TInt {
			return intFloatEqual(b.Int(), a.Float())
		}
		return false
	}
	switch a.typ {
	case TNil:
		return true
	case TBool, TInt:
		return a.num == b.num
	case TFloat:
		return a.Float() == b.Float()
	case TString:
		return a.str == b.str
	default:
		return a.ptr == b.ptr
	}
}

func intFloatEqual(i int64, f float64) bool {
	fi, ok := FloatToInteger(f)
	return ok && fi == i
}

// Numeric comparison helpers; they compare without losing integer precision.
func compareIntFloat(i int64, f float64) (int, bool) {
	if math.IsNaN(f) {
		return 0, false
	}
	if f >= 9223372036854775808.0 {
		return -1, true
	}
	if f < -9223372036854775808.0 {
		return 1, true
	}
	tr := math.Trunc(f)
	fi := int64(tr)
	if i < fi {
		return -1, true
	}
	if i > fi {
		return 1, true
	}
	if f > tr {
		return -1, true
	}
	if f < tr {
		return 1, true
	}
	return 0, true
}

// NumLess compares two numeric values.
func NumLess(a, b Value) bool {
	if a.typ == TInt && b.typ == TInt {
		return a.Int() < b.Int()
	}
	if a.typ == TFloat && b.typ == TFloat {
		return a.Float() < b.Float()
	}
	if a.typ == TInt {
		c, ok := compareIntFloat(a.Int(), b.Float())
		return ok && c < 0
	}
	c, ok := compareIntFloat(b.Int(), a.Float())
	return ok && c > 0
}

// NumLe compares two numeric values.
func NumLe(a, b Value) bool {
	if a.typ == TInt && b.typ == TInt {
		return a.Int() <= b.Int()
	}
	if a.typ == TFloat && b.typ == TFloat {
		return a.Float() <= b.Float()
	}
	if a.typ == TInt {
		c, ok := compareIntFloat(a.Int(), b.Float())
		return ok && c <= 0
	}
	c, ok := compareIntFloat(b.Int(), a.Float())
	return ok && c >= 0
}

// NumberToString formats a number exactly like Lua's tostring.
func NumberToString(v Value) string {
	if v.typ == TInt {
		return strconv.FormatInt(v.Int(), 10)
	}
	return FloatToString(v.Float())
}

func FloatToString(f float64) string {
	if math.IsNaN(f) {
		return "nan"
	}
	if math.IsInf(f, 1) {
		return "inf"
	}
	if math.IsInf(f, -1) {
		return "-inf"
	}
	s := strconv.FormatFloat(f, 'g', 15, 64)
	if back, err := strconv.ParseFloat(s, 64); err != nil || back != f {
		s = strconv.FormatFloat(f, 'g', 17, 64)
	}
	// C's "%g" writes exponents with at least two digits.
	s = fixExponent(s)
	if !strings.ContainsAny(s, ".eE") {
		s += ".0"
	}
	return s
}

func fixExponent(s string) string {
	idx := strings.IndexAny(s, "eE")
	if idx < 0 {
		return s
	}
	mant := s[:idx]
	exp := s[idx+1:]
	sign := ""
	if len(exp) > 0 && (exp[0] == '+' || exp[0] == '-') {
		sign = exp[:1]
		exp = exp[1:]
	}
	for len(exp) < 2 {
		exp = "0" + exp
	}
	return mant + "e" + sign + exp
}

// ParseLuaNumber parses a numeral like luaO_str2num. It intentionally
// rejects "inf"/"nan" spellings and accepts surrounding whitespace.
func ParseLuaNumber(s string) (Value, bool) {
	// Trim ASCII spaces like the C implementation.
	start, end := 0, len(s)
	for start < end && isSpace(s[start]) {
		start++
	}
	for end > start && isSpace(s[end-1]) {
		end--
	}
	t := s[start:end]
	if t == "" {
		return Nil, false
	}
	if i, ok := parseLuaInteger(t); ok {
		return IntValue(i), true
	}
	if f, ok := parseLuaFloat(t); ok {
		return FloatValue(f), true
	}
	return Nil, false
}

func isSpace(c byte) bool {
	switch c {
	case ' ', '\t', '\n', '\r', '\v', '\f':
		return true
	}
	return false
}

func parseLuaInteger(s string) (int64, bool) {
	if s == "" {
		return 0, false
	}
	neg := false
	if s[0] == '+' || s[0] == '-' {
		neg = s[0] == '-'
		s = s[1:]
	}
	if s == "" {
		return 0, false
	}
	var a uint64
	if len(s) >= 2 && s[0] == '0' && (s[1] == 'x' || s[1] == 'X') {
		if len(s) == 2 {
			return 0, false
		}
		for i := 2; i < len(s); i++ {
			d, ok := hexValue(s[i])
			if !ok {
				return 0, false
			}
			a = a*16 + uint64(d)
		}
	} else {
		for i := 0; i < len(s); i++ {
			if s[i] < '0' || s[i] > '9' {
				return 0, false
			}
			d := uint64(s[i] - '0')
			limit := uint64(math.MaxInt64)
			if neg {
				limit = uint64(math.MaxInt64) + 1
			}
			if a > limit/10 || (a == limit/10 && d > limit%10) {
				return 0, false
			}
			a = a*10 + d
		}
	}
	if neg {
		a = -a
	}
	return int64(a), true
}

func parseLuaFloat(s string) (float64, bool) {
	if s == "" {
		return 0, false
	}
	// Reject inf/nan spellings (l_str2d rejects any string containing n/N).
	if strings.ContainsAny(s, "nN") {
		return 0, false
	}
	low := strings.ToLower(s)
	if strings.Contains(low, "x") {
		// strconv accepts hexadecimal floats with a mandatory binary exponent.
		// C's strtod also accepts them without one, so add p0 when needed.
		body := low
		sign := ""
		if body[0] == '+' || body[0] == '-' {
			sign = body[:1]
			body = body[1:]
		}
		if strings.HasPrefix(body, "0x") {
			mant := body[2:]
			if !strings.ContainsAny(mant, "p") {
				if strings.ContainsAny(mant, ".") || true {
					body += "p0"
				}
			}
			low = sign + body
		}
	}
	f, err := strconv.ParseFloat(low, 64)
	if err != nil {
		// Overflow is accepted by strtod and yields an infinity.
		if ne, ok := err.(*strconv.NumError); ok && ne.Err == strconv.ErrRange {
			return f, true
		}
		return 0, false
	}
	return f, true
}

func hexValue(c byte) (int, bool) {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0'), true
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10, true
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10, true
	}
	return 0, false
}

func numToStringValue(v Value) string {
	switch v.typ {
	case TString:
		return v.str
	case TInt, TFloat:
		return NumberToString(v)
	}
	return ""
}

// String returns a human-readable representation useful for debugging.
func (v Value) String() string {
	switch v.typ {
	case TNil:
		return "nil"
	case TBool:
		if v.Bool() {
			return "true"
		}
		return "false"
	case TInt, TFloat:
		return NumberToString(v)
	case TString:
		return v.str
	case TTable:
		return fmt.Sprintf("table: %p", v.Table())
	case TFunction:
		return fmt.Sprintf("function: %p", v.ptr)
	case TUserData, TLightUserData:
		return fmt.Sprintf("userdata: %p", v.ptr)
	case TThread:
		return fmt.Sprintf("thread: %p", v.Thread())
	}
	return "unknown"
}

// BinaryValue implements Lua's == with metamethods.
func (co *Thread) BinaryValue(op string, a, b Value) Value {
	switch op {
	case "==":
		return BoolValue(co.Equal(a, b))
	case "~=":
		return BoolValue(!co.Equal(a, b))
	case "<":
		return BoolValue(co.LessThan(a, b))
	case "<=":
		return BoolValue(co.LessEqual(a, b))
	case ">":
		return BoolValue(co.LessThan(b, a))
	case ">=":
		return BoolValue(co.LessEqual(b, a))
	}
	panic("invalid comparison")
}
