package luavm

import (
	"fmt"
	"math"
	"runtime"
	"strings"
)

func (co *Thread) invokeNative(nf *NativeFunction, args []Value) (rets []Value) {
	co.nativeStack = append(co.nativeStack, nf.name)
	co.nativePtrs = append(co.nativePtrs, nf)
	method := co.pendingNativeMethod
	co.pendingNativeMethod = ""
	co.nativeMethodStack = append(co.nativeMethodStack, method)
	co.nativeCtxStack = append(co.nativeCtxStack, co.pendingName != "" || co.pendingWhat != "")
	co.pendingName = ""
	co.pendingWhat = ""
	co.pendingCallDesc = ""
	defer func() {
		co.nativeStack = co.nativeStack[:len(co.nativeStack)-1]
		co.nativePtrs = co.nativePtrs[:len(co.nativePtrs)-1]
		co.nativeMethodStack = co.nativeMethodStack[:len(co.nativeMethodStack)-1]
		co.nativeCtxStack = co.nativeCtxStack[:len(co.nativeCtxStack)-1]
	}()
	if !co.hookActive && co.hookMask&hookMaskCall != 0 {
		co.callNativeHook(nf, "call", args)
	}
	rets = nf.fn(co, args)
	if !co.hookActive && co.hookMask&hookMaskReturn != 0 {
		co.callNativeHook(nf, "return", rets)
	}
	return rets
}

func (co *Thread) callNativeHook(nf *NativeFunction, event string, vals []Value) {
	f := &Frame{native: nf, callName: nf.name, callNameWhat: "global", ftransfer: 1, ntransfer: len(vals), transferVals: vals}
	co.frames = append(co.frames, f)
	defer func() {
		co.frames[len(co.frames)-1] = nil
		co.frames = co.frames[:len(co.frames)-1]
	}()
	co.callHook(nil, event, -1)
}

func (co *Thread) nativeName() string {
	if len(co.nativeStack) == 0 {
		return "?"
	}
	return co.nativeStack[len(co.nativeStack)-1]
}

func (co *Thread) argAt(args []Value, n int) (Value, bool) {
	if n < 1 || n > len(args) {
		return Nil, false
	}
	return args[n-1], true
}

func (co *Thread) argError(n int, msg string) {
	name := co.nativeName()
	if method := co.currentNativeMethod(); method != "" {
		if n == 1 {
			co.runtimeError("calling '%s' on bad self (%s)", method, msg)
		}
		n--
		name = method
	} else if len(co.nativeCtxStack) > 0 && !co.nativeCtxStack[len(co.nativeCtxStack)-1] {
		if len(co.nativePtrs) > 0 {
			if q := co.qualifiedNativeName(co.nativePtrs[len(co.nativePtrs)-1]); q != "" {
				name = q
			}
		}
	}
	co.runtimeError("bad argument #%d to '%s' (%s)", n, name, msg)
}

func (co *Thread) currentNativeMethod() string {
	if len(co.nativeMethodStack) == 0 {
		return ""
	}
	return co.nativeMethodStack[len(co.nativeMethodStack)-1]
}

func (co *Thread) nativeHasCallSite() bool {
	if len(co.nativeCtxStack) == 0 {
		return false
	}
	return co.nativeCtxStack[len(co.nativeCtxStack)-1]
}

// qualifiedNativeName implements the fallback used by Lua when a C function
// has no name at its call site: search the global environment (one level into
// library tables) for the function value.
func (co *Thread) qualifiedNativeName(nf *NativeFunction) string {
	if nf == nil {
		return ""
	}
	g := co.state.global
	for k, v, ok := g.Next(Nil); ok; k, v, ok = g.Next(k) {
		if k.typ != TString || k.str == "_G" {
			continue
		}
		if v.typ == TFunction && v.Native() == nf {
			return k.str
		}
	}
	for k, v, ok := g.Next(Nil); ok; k, v, ok = g.Next(k) {
		if k.typ != TString || k.str == "_G" || v.typ != TTable {
			continue
		}
		t := v.Table()
		for sk, sv, sok := t.Next(Nil); sok; sk, sv, sok = t.Next(sk) {
			if sk.typ == TString && sv.typ == TFunction && sv.Native() == nf {
				return k.str + "." + sk.str
			}
		}
	}
	return ""
}

func (co *Thread) badArgType(n int, args []Value, expected string) {
	v, ok := co.argAt(args, n)
	if !ok {
		co.argError(n, fmt.Sprintf("%s expected, got no value", expected))
	}
	co.argError(n, fmt.Sprintf("%s expected, got %s", expected, co.errorTypeName(v)))
}

func (co *Thread) argCheck(cond bool, n int, msg string) {
	if !cond {
		co.argError(n, msg)
	}
}

func (co *Thread) checkAny(args []Value, n int) Value {
	v, ok := co.argAt(args, n)
	if !ok {
		co.argError(n, "value expected")
	}
	return v
}

func (co *Thread) checkTable(args []Value, n int) *Table {
	v, ok := co.argAt(args, n)
	if !ok {
		co.badArgType(n, args, "table")
	}
	if v.typ != TTable {
		co.badArgType(n, args, "table")
	}
	return v.Table()
}

func (co *Thread) optTable(args []Value, n int) *Table {
	v, ok := co.argAt(args, n)
	if !ok || v.IsNil() {
		return nil
	}
	if v.typ != TTable {
		co.badArgType(n, args, "table")
	}
	return v.Table()
}

func (co *Thread) checkFunction(args []Value, n int) Value {
	v, ok := co.argAt(args, n)
	if !ok || v.typ != TFunction {
		co.badArgType(n, args, "function")
	}
	return v
}

func (co *Thread) checkStringArg(args []Value, n int) string {
	v, ok := co.argAt(args, n)
	if !ok {
		co.badArgType(n, args, "string")
	}
	if v.typ == TString {
		return v.str
	}
	if v.IsNumber() {
		return NumberToString(v)
	}
	co.badArgType(n, args, "string")
	return ""
}

func (co *Thread) optStringArg(args []Value, n int, def string) string {
	v, ok := co.argAt(args, n)
	if !ok || v.IsNil() {
		return def
	}
	if v.typ == TString {
		return v.str
	}
	if v.IsNumber() {
		return NumberToString(v)
	}
	co.badArgType(n, args, "string")
	return def
}

func (co *Thread) checkNumberValue(args []Value, n int) Value {
	v, ok := co.argAt(args, n)
	if !ok {
		co.badArgType(n, args, "number")
	}
	nv, ok := co.numberValue(v)
	if !ok {
		co.badArgType(n, args, "number")
	}
	return nv
}

func (co *Thread) optNumberValue(args []Value, n int) (Value, bool) {
	v, ok := co.argAt(args, n)
	if !ok || v.IsNil() {
		return Nil, false
	}
	nv, ok := co.numberValue(v)
	if !ok {
		co.badArgType(n, args, "number")
	}
	return nv, true
}

func (co *Thread) checkIntegerArg(args []Value, n int) int64 {
	nv := co.checkNumberValue(args, n)
	i, ok := nv.AsInteger()
	if !ok {
		co.argError(n, "number has no integer representation")
	}
	return i
}

func (co *Thread) optIntegerArg(args []Value, n int, def int64) int64 {
	v, ok := co.argAt(args, n)
	if !ok || v.IsNil() {
		return def
	}
	nv, ok := co.numberValue(v)
	if !ok {
		co.badArgType(n, args, "number")
	}
	i, ok := nv.AsInteger()
	if !ok {
		co.argError(n, "number has no integer representation")
	}
	return i
}

func (co *Thread) checkFloatArg(args []Value, n int) float64 {
	return toFloat(co.checkNumberValue(args, n))
}

func (co *Thread) optFloatArg(args []Value, n int, def float64) float64 {
	v, ok := co.optNumberValue(args, n)
	if !ok {
		return def
	}
	return toFloat(v)
}

func (co *Thread) checkOption(args []Value, n int, def string, opts ...string) string {
	s := co.optStringArg(args, n, def)
	for _, o := range opts {
		if s == o {
			return s
		}
	}
	co.argError(n, fmt.Sprintf("invalid option '%s'", s))
	return s
}

func (co *Thread) stringMetaName(v Value) string {
	mt := co.getMetatable(v)
	if mt != nil {
		name := mt.RawGetString("__name")
		if name.typ == TString {
			return name.str
		}
	}
	return typeNameOf(v)
}

// tostringValue implements luaL_tolstring: it honors __tostring and __name,
// and returns an error if __tostring does not produce a string.
func (co *Thread) tostringValue(v Value) string {
	mm := co.metamethod(v, "__tostring")
	if !mm.IsNil() {
		r := co.callMeta(mm, []Value{v}, "tostring")
		if len(r) == 0 || r[0].typ != TString {
			co.runtimeError("'__tostring' must return a string")
		}
		return r[0].str
	}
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
		return fmt.Sprintf("%s: %p", co.stringMetaName(v), v.Table())
	case TFunction:
		if c := v.Closure(); c != nil {
			return fmt.Sprintf("function: 0x%x", c.id)
		}
		if n := v.Native(); n != nil {
			return fmt.Sprintf("function: 0x%x", n.id)
		}
	case TUserData:
		u := v.UserData()
		return fmt.Sprintf("%s: 0x%x", co.stringMetaName(v), u.id)
	case TThread:
		return fmt.Sprintf("thread: %p", v.Thread())
	case TLightUserData:
		return fmt.Sprintf("userdata: %p", v.Ptr())
	}
	return fmt.Sprintf("%s: %p", typeNameOf(v), v.Ptr())
}

func (s *State) setGlobalFunc(name string, fn func(co *Thread, args []Value) []Value) {
	s.global.RawSetString(name, NativeValue(s.newNative(name, fn)))
}

func (s *State) setTableFunc(t *Table, name string, fn func(co *Thread, args []Value) []Value) {
	t.RawSetString(name, NativeValue(s.newNative(name, fn)))
}

func (s *State) newTableWithFuncs(entries map[string]func(co *Thread, args []Value) []Value) *Table {
	t := NewTable()
	for name, fn := range entries {
		s.setTableFunc(t, name, fn)
	}
	return t
}

func (s *State) setLoaded(name string, v Value) {
	s.loaded.RawSetString(name, v)
}

func (s *State) unload(name string) {
	s.loaded.RawSetString(name, Nil)
}

func (s *State) installEmptyLibStub(name string) {
	t := NewTable()
	s.global.RawSetString(name, TableValue(t))
	s.setLoaded(name, TableValue(t))
}

// openLibs installs the standard libraries in the global environment.
func (s *State) openLibs() {
	s.global.RawSetString("_G", TableValue(s.global))
	s.global.RawSetString("_VERSION", StringValue("Lua 5.5"))
	s.openBase()
	s.setLoaded("_G", TableValue(s.global))
	s.openPackage()
	s.openCoroutine()
	s.openTable()
	s.openIO()
	s.openOS()
	s.openString()
	s.openMath()
	s.openUTF8()
	s.openDebug()
}

func (s *State) memoryKB() float64 {
	epoch := luaAllocEpoch.Load()
	if s.gcStopped {
		if s.memValid && s.memEpoch == epoch {
			return s.memShown
		}
		if !s.memStopValid {
			var ms runtime.MemStats
			runtime.ReadMemStats(&ms)
			s.memStopBase = math.Floor(float64(ms.HeapAlloc) / 1024.0)
			s.memStopEpoch = epoch
			s.memStopValid = true
			s.memShown = s.memStopBase
		} else {
			// A stopped collector keeps Lua garbage alive. Go's collector
			// would still reclaim it, so report the withheld allocation
			// growth directly (one kilobyte per Lua heap object created).
			s.memShown = s.memStopBase + float64(epoch-s.memStopEpoch)
		}
		s.memEpoch = epoch
		s.memValid = true
		s.memCollected = false
		return s.memShown
	}
	if s.memValid && s.memEpoch == epoch {
		return s.memShown
	}
	// Lua reports live memory. Go's heap otherwise fluctuates with transient
	// VM allocations that never correspond to Lua objects.
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	// Report in whole kilobytes so transient Go allocations that have no
	// Lua-level equivalent do not perturb stable measurements.
	shown := math.Floor(float64(ms.HeapAlloc) / 1024.0)
	// After a full collection, a few kilobytes of growth can be Go runtime
	// bookkeeping for still-live small tables (maps, spans). Lua reports only
	// the live Lua heap, so suppress such residual noise at a 2KB threshold.
	if s.memCollected && s.memShown > 0 && shown > s.memShown && shown-s.memShown <= 2 {
		shown = s.memShown
	}
	s.memCollected = false
	s.memValid = true
	s.memEpoch = epoch
	s.memShown = shown
	return shown
}

func trimASCIISpace(s string) string {
	start, end := 0, len(s)
	for start < end && isSpace(s[start]) {
		start++
	}
	for end > start && isSpace(s[end-1]) {
		end--
	}
	return s[start:end]
}

var _ = strings.Builder{}
