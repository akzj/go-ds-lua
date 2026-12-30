package luavm

import (
	"math"
	"time"
)

func (s *State) openMath() {
	lib := NewTable()
	entries := map[string]func(co *Thread, args []Value) []Value{
		"abs": mathAbs, "acos": mathAcos, "asin": mathAsin, "atan": mathAtan,
		"ceil": mathCeil, "cos": mathCos, "deg": mathDeg, "exp": mathExp,
		"floor": mathFloor, "fmod": mathFmod, "frexp": mathFrexp,
		"ldexp": mathLdexp, "log": mathLog, "max": mathMax, "min": mathMin,
		"modf": mathModf, "rad": mathRad, "sin": mathSin, "sqrt": mathSqrt,
		"tan": mathTan, "tointeger": mathToInteger, "type": mathType,
		"ult": mathUlt, "random": mathRandom, "randomseed": mathRandomSeed,
	}
	for name, fn := range entries {
		s.setTableFunc(lib, name, fn)
	}
	lib.RawSetString("pi", FloatValue(math.Pi))
	lib.RawSetString("huge", FloatValue(math.Inf(1)))
	lib.RawSetString("maxinteger", IntValue(math.MaxInt64))
	lib.RawSetString("mininteger", IntValue(math.MinInt64))
	s.global.RawSetString("math", TableValue(lib))
	s.setLoaded("math", TableValue(lib))
	// Initialize the generator with a weak seed, like the reference does.
	seed := uint64(time.Now().UnixNano())
	seed ^= uint64(s.nextID) * 0x9e3779b97f4a7c15
	s.seedRandom(seed, 0)
}

func mathAbs(co *Thread, args []Value) []Value {
	if v, ok := co.argAt(args, 1); ok && v.typ == TInt {
		n := v.Int()
		if n < 0 {
			n = -n
		}
		return []Value{IntValue(n)}
	}
	return []Value{FloatValue(math.Abs(co.checkFloatArg(args, 1)))}
}

func mathAcos(co *Thread, args []Value) []Value {
	return []Value{FloatValue(math.Acos(co.checkFloatArg(args, 1)))}
}
func mathAsin(co *Thread, args []Value) []Value {
	return []Value{FloatValue(math.Asin(co.checkFloatArg(args, 1)))}
}
func mathAtan(co *Thread, args []Value) []Value {
	y := co.checkFloatArg(args, 1)
	x := co.optFloatArg(args, 2, 1)
	return []Value{FloatValue(math.Atan2(y, x))}
}
func mathCos(co *Thread, args []Value) []Value {
	return []Value{FloatValue(math.Cos(co.checkFloatArg(args, 1)))}
}
func mathExp(co *Thread, args []Value) []Value {
	return []Value{FloatValue(math.Exp(co.checkFloatArg(args, 1)))}
}
func mathSin(co *Thread, args []Value) []Value {
	return []Value{FloatValue(math.Sin(co.checkFloatArg(args, 1)))}
}
func mathSqrt(co *Thread, args []Value) []Value {
	return []Value{FloatValue(math.Sqrt(co.checkFloatArg(args, 1)))}
}
func mathTan(co *Thread, args []Value) []Value {
	return []Value{FloatValue(math.Tan(co.checkFloatArg(args, 1)))}
}
func mathDeg(co *Thread, args []Value) []Value {
	return []Value{FloatValue(co.checkFloatArg(args, 1) * (180.0 / math.Pi))}
}
func mathRad(co *Thread, args []Value) []Value {
	return []Value{FloatValue(co.checkFloatArg(args, 1) * (math.Pi / 180.0))}
}

func pushNumInt(d float64) Value {
	if i, ok := FloatToInteger(d); ok {
		return IntValue(i)
	}
	return FloatValue(d)
}

func mathFloor(co *Thread, args []Value) []Value {
	if v, ok := co.argAt(args, 1); ok && v.typ == TInt {
		return []Value{v}
	}
	return []Value{pushNumInt(math.Floor(co.checkFloatArg(args, 1)))}
}

func mathCeil(co *Thread, args []Value) []Value {
	if v, ok := co.argAt(args, 1); ok && v.typ == TInt {
		return []Value{v}
	}
	return []Value{pushNumInt(math.Ceil(co.checkFloatArg(args, 1)))}
}

func mathModf(co *Thread, args []Value) []Value {
	if v, ok := co.argAt(args, 1); ok && v.typ == TInt {
		return []Value{v, FloatValue(0)}
	}
	n := co.checkFloatArg(args, 1)
	ip := math.Floor(n)
	if n < 0 {
		ip = math.Ceil(n)
	}
	frac := 0.0
	if n != ip {
		frac = n - ip
	}
	return []Value{pushNumInt(ip), FloatValue(frac)}
}

func mathFmod(co *Thread, args []Value) []Value {
	a, aok := co.argAt(args, 1)
	b, bok := co.argAt(args, 2)
	if aok && bok && a.typ == TInt && b.typ == TInt {
		d := b.Int()
		if d == 0 || d == -1 {
			if d == 0 {
				co.argError(2, "zero")
			}
			return []Value{IntValue(0)}
		}
		return []Value{IntValue(a.Int() % d)}
	}
	return []Value{FloatValue(math.Mod(co.checkFloatArg(args, 1), co.checkFloatArg(args, 2)))}
}

func mathFrexp(co *Thread, args []Value) []Value {
	frac, exp := math.Frexp(co.checkFloatArg(args, 1))
	return []Value{FloatValue(frac), IntValue(int64(exp))}
}

func mathLdexp(co *Thread, args []Value) []Value {
	x := co.checkFloatArg(args, 1)
	e := co.checkIntegerArg(args, 2)
	if e > math.MaxInt32 {
		e = math.MaxInt32
	}
	if e < math.MinInt32 {
		e = math.MinInt32
	}
	return []Value{FloatValue(math.Ldexp(x, int(e)))}
}

func mathLog(co *Thread, args []Value) []Value {
	x := co.checkFloatArg(args, 1)
	if len(args) < 2 || args[1].IsNil() {
		return []Value{FloatValue(math.Log(x))}
	}
	base := co.checkFloatArg(args, 2)
	var res float64
	switch base {
	case 2:
		res = math.Log2(x)
	case 10:
		res = math.Log10(x)
	default:
		res = math.Log(x) / math.Log(base)
	}
	return []Value{FloatValue(res)}
}

func mathMin(co *Thread, args []Value) []Value {
	if len(args) < 1 {
		co.argError(1, "value expected")
	}
	best := args[0]
	for _, v := range args[1:] {
		if co.LessThan(v, best) {
			best = v
		}
	}
	return []Value{best}
}

func mathMax(co *Thread, args []Value) []Value {
	if len(args) < 1 {
		co.argError(1, "value expected")
	}
	best := args[0]
	for _, v := range args[1:] {
		if co.LessThan(best, v) {
			best = v
		}
	}
	return []Value{best}
}

func mathToInteger(co *Thread, args []Value) []Value {
	v, ok := co.argAt(args, 1)
	if !ok {
		co.argError(1, "value expected")
	}
	switch v.typ {
	case TInt:
		return []Value{v}
	case TFloat:
		if i, ok := FloatToInteger(v.Float()); ok {
			return []Value{IntValue(i)}
		}
	case TString:
		if n, ok := ParseLuaNumber(v.str); ok {
			if i, ok := n.AsInteger(); ok {
				return []Value{IntValue(i)}
			}
		}
	}
	return []Value{Nil}
}

func mathType(co *Thread, args []Value) []Value {
	v, ok := co.argAt(args, 1)
	if !ok {
		co.argError(1, "value expected")
	}
	switch v.typ {
	case TInt:
		return []Value{StringValue("integer")}
	case TFloat:
		return []Value{StringValue("float")}
	}
	return []Value{Nil}
}

func mathUlt(co *Thread, args []Value) []Value {
	a := co.checkIntegerArg(args, 1)
	b := co.checkIntegerArg(args, 2)
	return []Value{BoolValue(uint64(a) < uint64(b))}
}

func rotl64(x uint64, n uint) uint64 {
	return (x << n) | (x >> (64 - n))
}

func (s *State) nextRandom() uint64 {
	state0 := s.rng[0]
	state1 := s.rng[1]
	state2 := s.rng[2] ^ state0
	state3 := s.rng[3] ^ state1
	res := rotl64(state1*5, 7) * 9
	s.rng[0] = state0 ^ state3
	s.rng[1] = state1 ^ state2
	s.rng[2] = state2 ^ (state1 << 17)
	s.rng[3] = rotl64(state3, 45)
	return res
}

func (s *State) seedRandom(n1, n2 uint64) {
	s.rng[0] = n1
	s.rng[1] = 0xff
	s.rng[2] = n2
	s.rng[3] = 0
	for i := 0; i < 16; i++ {
		s.nextRandom()
	}
}

func randomFloat(r uint64) float64 {
	// Take the 53 most significant bits.
	return float64(r>>11) * (0.5 / (1 << 52))
}

func (s *State) projectRandom(ran, n uint64) uint64 {
	lim := n
	for sh := 1; (lim & (lim + 1)) != 0; sh *= 2 {
		lim |= lim >> uint(sh)
	}
	for {
		ran &= lim
		if ran <= n {
			return ran
		}
		ran = s.nextRandom()
	}
}

func mathRandom(co *Thread, args []Value) []Value {
	rv := co.state.nextRandom()
	switch len(args) {
	case 0:
		return []Value{FloatValue(randomFloat(rv))}
	case 1:
		up := co.checkIntegerArg(args, 1)
		if up == 0 {
			return []Value{IntValue(int64(rv))}
		}
		low := int64(1)
		if low > up {
			co.argError(1, "interval is empty")
		}
		p := co.state.projectRandom(rv, uint64(up)-uint64(low))
		return []Value{IntValue(int64(p + uint64(low)))}
	case 2:
		low := co.checkIntegerArg(args, 1)
		up := co.checkIntegerArg(args, 2)
		if low > up {
			co.argError(1, "interval is empty")
		}
		p := co.state.projectRandom(rv, uint64(up)-uint64(low))
		return []Value{IntValue(int64(p + uint64(low)))}
	}
	co.runtimeError("wrong number of arguments")
	return nil
}

func mathRandomSeed(co *Thread, args []Value) []Value {
	var n1, n2 uint64
	if len(args) == 0 {
		n1 = uint64(time.Now().UnixNano()) ^ co.state.nextID*0x9e3779b97f4a7c15
		n2 = co.state.nextRandom()
	} else {
		n1 = uint64(co.checkIntegerArg(args, 1))
		n2 = uint64(co.optIntegerArg(args, 2, 0))
	}
	co.state.seedRandom(n1, n2)
	return []Value{IntValue(int64(n1)), IntValue(int64(n2))}
}
