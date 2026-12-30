package luavm

import (
	"bufio"
	"fmt"
	"io"
	"strings"
)

func (s *State) openDebug() {
	lib := NewTable()
	s.setTableFunc(lib, "debug", debugDebug)
	s.setTableFunc(lib, "gethook", debugGetHook)
	s.setTableFunc(lib, "getinfo", debugGetInfo)
	s.setTableFunc(lib, "getlocal", debugGetLocal)
	s.setTableFunc(lib, "getmetatable", debugGetMetatable)
	s.setTableFunc(lib, "getregistry", debugGetRegistry)
	s.setTableFunc(lib, "getupvalue", debugGetUpvalue)
	s.setTableFunc(lib, "getuservalue", debugGetUserValue)
	s.setTableFunc(lib, "sethook", debugSetHook)
	s.setTableFunc(lib, "setlocal", debugSetLocal)
	s.setTableFunc(lib, "setmetatable", debugSetMetatable)
	s.setTableFunc(lib, "setupvalue", debugSetUpvalue)
	s.setTableFunc(lib, "setuservalue", debugSetUserValue)
	s.setTableFunc(lib, "traceback", debugTraceback)
	s.setTableFunc(lib, "upvalueid", debugUpvalueID)
	s.setTableFunc(lib, "upvaluejoin", debugUpvalueJoin)
	s.libData["debug.getinfo"] = lib.RawGetString("getinfo")
	// The registry's hook table has weak keys, as documented/tested by the
	// official suite. Hooks themselves are kept on each thread object.
	hk := NewTable()
	mt := NewTable()
	mt.RawSetString("__mode", StringValue("k"))
	hk.meta = mt
	s.registry.RawSetString("_HOOKKEY", TableValue(hk))
	s.global.RawSetString("debug", TableValue(lib))
	s.setLoaded("debug", TableValue(lib))
}

func debugThreadAndOffset(co *Thread, args []Value) (*Thread, int) {
	if len(args) > 0 && args[0].typ == TThread {
		return args[0].Thread(), 1
	}
	return co, 0
}

// debugLevelFrame resolves a numeric stack level. For the current thread
// level 0 denotes the running C function; for another thread level 0 denotes
// its top active function.
func debugLevelFrame(co, t *Thread, level int) (f *Frame, pseudo bool, ok bool) {
	if level < 0 {
		return nil, false, false
	}
	if t == co {
		if level == 0 {
			return nil, true, true
		}
		idx := len(t.frames) - level
		if idx < 0 {
			return nil, false, false
		}
		return t.frames[idx], false, true
	}
	if t.status == statusSuspended && len(t.frames) > 0 {
		// A yielded coroutine's top activation is the native yield function,
		// which is not represented as a regular frame in our VM.
		if level == 0 {
			return nil, true, true
		}
		idx := len(t.frames) - level
		if idx < 0 || idx >= len(t.frames) {
			return nil, false, false
		}
		return t.frames[idx], false, true
	}
	idx := len(t.frames) - 1 - level
	if idx < 0 {
		return nil, false, false
	}
	return t.frames[idx], false, true
}

func activeDebugLocals(p *proto, pc int) []localDebug {
	var out []localDebug
	for _, l := range p.locals {
		if l.startPC <= pc && (l.endPC < 0 || pc < l.endPC) {
			out = append(out, l)
		}
	}
	return out
}

func debugGetInfo(co *Thread, args []Value) []Value {
	t, off := debugThreadAndOffset(co, args)
	farg, ok := co.argAt(args, off+1)
	if !ok {
		co.argError(off+1, "number expected, got no value")
	}
	options := "flnSrtu"
	if ov, ok := co.argAt(args, off+2); ok && !ov.IsNil() {
		options = co.checkStringArg(args, off+2)
	}
	if len(options) > 0 && options[0] == '>' {
		co.argError(off+2, "invalid option '>'")
	}
	for _, c := range options {
		if !strings.ContainsRune("StlnrufL", c) {
			co.argError(off+2, "invalid option")
		}
	}
	if farg.typ == TFunction {
		return []Value{TableValue(co.debugInfoForFunction(farg, options))}
	}
	level := co.checkIntegerArg(args, off+1)
	target, pseudo, ok := debugLevelFrame(co, t, int(level))
	if !ok {
		return []Value{Nil}
	}
	return []Value{TableValue(co.debugInfoForFrame(target, pseudo, options))}
}

func hasOpt(options string, c byte) bool {
	return strings.IndexByte(options, c) >= 0
}

func (co *Thread) debugInfoForFunction(fn Value, options string) *Table {
	t := NewTable()
	var p *proto
	var native *NativeFunction
	if c := fn.Closure(); c != nil {
		p = c.proto
	} else {
		native = fn.Native()
	}
	if hasOpt(options, 'S') {
		if p != nil {
			t.RawSetString("source", StringValue(p.source))
			t.RawSetString("short_src", StringValue(p.shortSrc))
			t.RawSetString("linedefined", IntValue(int64(p.lineDefined)))
			t.RawSetString("lastlinedefined", IntValue(int64(p.lastLineDefined)))
			what := "Lua"
			if p.lineDefined == 0 {
				what = "main"
			}
			t.RawSetString("what", StringValue(what))
		} else {
			t.RawSetString("source", StringValue("=[C]"))
			t.RawSetString("short_src", StringValue("[C]"))
			t.RawSetString("linedefined", IntValue(-1))
			t.RawSetString("lastlinedefined", IntValue(-1))
			t.RawSetString("what", StringValue("C"))
		}
	}
	if hasOpt(options, 'l') {
		t.RawSetString("currentline", IntValue(-1))
	}
	if hasOpt(options, 'u') {
		nups := 0
		nparams := 0
		isvararg := false
		if p != nil {
			nups = len(co.closureForInfo(fn).upvals)
			nparams = len(p.params)
			isvararg = p.isVararg
		} else if native != nil {
			nups = len(native.upvals)
			isvararg = true
		}
		t.RawSetString("nups", IntValue(int64(nups)))
		t.RawSetString("nparams", IntValue(int64(nparams)))
		t.RawSetString("isvararg", BoolValue(isvararg))
	}
	if hasOpt(options, 'n') {
		t.RawSetString("name", Nil)
		t.RawSetString("namewhat", StringValue(""))
	}
	if hasOpt(options, 'r') {
		t.RawSetString("ftransfer", IntValue(0))
		t.RawSetString("ntransfer", IntValue(0))
	}
	if hasOpt(options, 't') {
		t.RawSetString("istailcall", BoolValue(false))
		t.RawSetString("extraargs", IntValue(0))
	}
	if hasOpt(options, 'L') {
		if p != nil {
			t.RawSetString("activelines", TableValue(activeLinesTable(p)))
		} else {
			t.RawSetString("activelines", Nil)
		}
	}
	if hasOpt(options, 'f') {
		t.RawSetString("func", fn)
	}
	return t
}

func (co *Thread) closureForInfo(fn Value) *Closure {
	return fn.Closure()
}

func activeLinesTable(p *proto) *Table {
	t := NewTable()
	for _, ins := range p.code {
		if ins.line > 0 {
			t.RawSetInt(int64(ins.line), BoolValue(true))
		}
	}
	return t
}

func (co *Thread) debugInfoForFrame(f *Frame, pseudo bool, options string) *Table {
	if f != nil && f.native != nil {
		return co.debugInfoForNativeFrame(f, options)
	}
	t := NewTable()
	var p *proto
	if pseudo {
	} else if f != nil {
		p = f.closure.proto
	}
	if hasOpt(options, 'S') {
		if p != nil {
			t.RawSetString("source", StringValue(p.source))
			t.RawSetString("short_src", StringValue(p.shortSrc))
			t.RawSetString("linedefined", IntValue(int64(p.lineDefined)))
			t.RawSetString("lastlinedefined", IntValue(int64(p.lastLineDefined)))
			what := "Lua"
			if p.lineDefined == 0 {
				what = "main"
			}
			t.RawSetString("what", StringValue(what))
		} else {
			t.RawSetString("source", StringValue("=[C]"))
			t.RawSetString("short_src", StringValue("[C]"))
			t.RawSetString("linedefined", IntValue(-1))
			t.RawSetString("lastlinedefined", IntValue(-1))
			t.RawSetString("what", StringValue("C"))
		}
	}
	if hasOpt(options, 'l') {
		if p != nil {
			line := f.currentLine()
			if p.stripped || line <= 0 {
				line = -1
			}
			t.RawSetString("currentline", IntValue(int64(line)))
		} else {
			t.RawSetString("currentline", IntValue(-1))
		}
	}
	if hasOpt(options, 'u') {
		if p != nil {
			c := f.closure
			t.RawSetString("nups", IntValue(int64(len(c.upvals))))
			t.RawSetString("nparams", IntValue(int64(len(p.params))))
			t.RawSetString("isvararg", BoolValue(p.isVararg))
		} else {
			t.RawSetString("nups", IntValue(0))
			t.RawSetString("nparams", IntValue(0))
			t.RawSetString("isvararg", BoolValue(true))
		}
	}
	if hasOpt(options, 'n') {
		name := Nil
		namewhat := ""
		if p != nil {
			if f.isHookCall {
				namewhat = "hook"
			} else if f.callNameWhat != "" {
				if f.callName != "" {
					name = StringValue(f.callName)
				}
				namewhat = f.callNameWhat
			} else if p.lineDefined != 0 && p.name != "" {
				name = StringValue(p.name)
				namewhat = p.nameWhat
			}
		}
		t.RawSetString("name", name)
		t.RawSetString("namewhat", StringValue(namewhat))
	}
	if hasOpt(options, 'r') {
		t.RawSetString("ftransfer", IntValue(int64(f.ftransfer)))
		t.RawSetString("ntransfer", IntValue(int64(f.ntransfer)))
	}
	if hasOpt(options, 't') {
		t.RawSetString("istailcall", BoolValue(f.isTailCall))
		t.RawSetString("extraargs", IntValue(int64(f.extraargs)))
	}
	if hasOpt(options, 'L') {
		if p != nil {
			t.RawSetString("activelines", TableValue(activeLinesTable(p)))
		} else {
			t.RawSetString("activelines", Nil)
		}
	}
	if hasOpt(options, 'f') {
		if pseudo {
			t.RawSetString("func", co.state.libData["debug.getinfo"].(Value))
		} else if f != nil {
			t.RawSetString("func", ClosureValue(f.closure))
		} else {
			t.RawSetString("func", Nil)
		}
	}
	return t
}

func (co *Thread) debugInfoForNativeFrame(f *Frame, options string) *Table {
	t := NewTable()
	if hasOpt(options, 'S') {
		t.RawSetString("source", StringValue("=[C]"))
		t.RawSetString("short_src", StringValue("[C]"))
		t.RawSetString("linedefined", IntValue(-1))
		t.RawSetString("lastlinedefined", IntValue(-1))
		t.RawSetString("what", StringValue("C"))
	}
	if hasOpt(options, 'l') {
		t.RawSetString("currentline", IntValue(-1))
	}
	if hasOpt(options, 'u') {
		nups := 0
		if f.native != nil {
			nups = len(f.native.upvals)
		}
		t.RawSetString("nups", IntValue(int64(nups)))
		t.RawSetString("nparams", IntValue(0))
		t.RawSetString("isvararg", BoolValue(true))
	}
	if hasOpt(options, 'n') {
		name := Nil
		if f.callName != "" {
			name = StringValue(f.callName)
		}
		t.RawSetString("name", name)
		t.RawSetString("namewhat", StringValue(f.callNameWhat))
	}
	if hasOpt(options, 'r') {
		t.RawSetString("ftransfer", IntValue(int64(f.ftransfer)))
		t.RawSetString("ntransfer", IntValue(int64(f.ntransfer)))
	}
	if hasOpt(options, 't') {
		t.RawSetString("istailcall", BoolValue(false))
		t.RawSetString("extraargs", IntValue(0))
	}
	if hasOpt(options, 'L') {
		t.RawSetString("activelines", Nil)
	}
	if hasOpt(options, 'f') {
		if f.native != nil {
			t.RawSetString("func", NativeValue(f.native))
		} else {
			t.RawSetString("func", Nil)
		}
	}
	return t
}

func debugLocalFunctionArg(fn Value, n int) Value {
	c := fn.Closure()
	if c == nil {
		return Nil
	}
	if c.proto.stripped {
		return Nil
	}
	if n >= 1 && n <= len(c.proto.params) {
		return StringValue(c.proto.params[n-1])
	}
	return Nil
}

func debugGetLocalFrame(co *Thread, f *Frame, n int) (Value, Value, bool) {
	if f.native != nil {
		if n >= f.ftransfer && n < f.ftransfer+len(f.transferVals) {
			return StringValue("(C temporary)"), f.transferVals[n-f.ftransfer], true
		}
		return Nil, Nil, false
	}
	p := f.closure.proto
	pc := f.pc - 1
	if pc < 0 {
		pc = 0
	}
	if n < 0 {
		if !p.isVararg {
			return Nil, Nil, false
		}
		idx := -n
		if f.varargTable != nil {
			cnt := co.varargCount(f)
			if idx > cnt {
				return Nil, Nil, false
			}
			return StringValue("(vararg)"), f.varargTable.RawGetInt(int64(idx)), true
		}
		if idx < 1 || idx > len(f.hiddenVarargs) {
			return Nil, Nil, false
		}
		return StringValue("(vararg)"), f.hiddenVarargs[idx-1], true
	}
	if p.stripped {
		slot := n - 1
		if slot >= 0 && slot < len(f.locals) && f.locals[slot] != nil {
			return StringValue("(temporary)"), f.locals[slot].v, true
		}
		return Nil, Nil, false
	}
	locals := activeDebugLocals(p, pc)
	if n >= 1 && n <= len(locals) {
		l := locals[n-1]
		return StringValue(l.name), f.getLocal(l.slot), true
	}
	if n >= f.ftransfer && n < f.ftransfer+len(f.transferVals) {
		return StringValue("(temporary)"), f.transferVals[n-f.ftransfer], true
	}
	// Non-registered compiler temporaries occupy registers above the active
	// named locals. Lua exposes them through debug.getlocal as generic
	// "(temporary)" slots.
	if n >= 1 {
		slot := n - 1
		if slot < len(f.locals) {
			v := Nil
			if f.locals[slot] != nil {
				v = f.locals[slot].v
			}
			return StringValue("(temporary)"), v, true
		}
		stackIdx := n - len(locals) - 1
		if stackIdx >= 0 && stackIdx < len(f.stack) {
			return StringValue("(temporary)"), f.stack[stackIdx], true
		}
		if n == 1 && len(locals) == 0 && p.numLocals == 0 {
			// Every active Lua function has at least the synthetic register
			// window used by expression evaluation; expose its first slot.
			return StringValue("(temporary)"), Nil, true
		}
	}
	return Nil, Nil, false
}

func debugGetLocal(co *Thread, args []Value) []Value {
	t, off := debugThreadAndOffset(co, args)
	arg, ok := co.argAt(args, off+1)
	if !ok {
		co.argError(off+1, "number expected, got no value")
	}
	nvar := int(co.checkIntegerArg(args, off+2))
	if arg.typ == TFunction {
		return []Value{debugLocalFunctionArg(arg, nvar)}
	}
	level := co.checkIntegerArg(args, off+1)
	f, pseudo, ok := debugLevelFrame(co, t, int(level))
	if !ok {
		co.argError(off+1, "level out of range")
	}
	if pseudo || f == nil {
		if pseudo && t == co {
			switch nvar {
			case 1:
				return []Value{StringValue("(C temporary)"), IntValue(0)}
			case 2:
				return []Value{StringValue("(C temporary)"), IntValue(2)}
			}
		}
		return []Value{Nil}
	}
	name, val, found := debugGetLocalFrame(co, f, nvar)
	if !found {
		return []Value{Nil}
	}
	return []Value{name, val}
}

func debugSetLocal(co *Thread, args []Value) []Value {
	t, off := debugThreadAndOffset(co, args)
	level := co.checkIntegerArg(args, off+1)
	nvar := int(co.checkIntegerArg(args, off+2))
	val := co.checkAny(args, off+3)
	f, pseudo, ok := debugLevelFrame(co, t, int(level))
	if !ok {
		co.argError(off+1, "level out of range")
	}
	if pseudo || f == nil {
		return []Value{Nil}
	}
	if f.native != nil {
		return []Value{Nil}
	}
	p := f.closure.proto
	if nvar < 0 {
		if !p.isVararg {
			return []Value{Nil}
		}
		idx := -nvar
		if f.varargTable != nil {
			cnt := co.varargCount(f)
			if idx > cnt {
				return []Value{Nil}
			}
			f.varargTable.RawSetInt(int64(idx), val)
			return []Value{StringValue("(vararg)")}
		}
		if idx < 1 || idx > len(f.hiddenVarargs) {
			return []Value{Nil}
		}
		f.hiddenVarargs[idx-1] = val
		return []Value{StringValue("(vararg)")}
	}
	pc := f.pc - 1
	if pc < 0 {
		pc = 0
	}
	locals := activeDebugLocals(p, pc)
	if nvar >= 1 && nvar <= len(locals) {
		l := locals[nvar-1]
		if f.locals[l.slot] == nil {
			f.locals[l.slot] = co.state.newCell(val)
		} else {
			f.locals[l.slot].v = val
		}
		return []Value{StringValue(l.name)}
	}
	if nvar >= 1 {
		slot := nvar - 1
		if slot < len(f.locals) && f.locals[slot] != nil {
			if f.locals[slot] == nil {
				f.locals[slot] = co.state.newCell(val)
			} else {
				f.locals[slot].v = val
			}
			return []Value{StringValue("(temporary)")}
		}
		stackIdx := nvar - len(locals) - 1
		if stackIdx >= 0 && stackIdx < len(f.stack) {
			f.stack[stackIdx] = val
			return []Value{StringValue("(temporary)")}
		}
	}
	return []Value{Nil}
}

func debugGetMetatable(co *Thread, args []Value) []Value {
	v := co.checkAny(args, 1)
	mt := co.getMetatable(v)
	if mt == nil {
		return []Value{Nil}
	}
	return []Value{TableValue(mt)}
}

func debugSetMetatable(co *Thread, args []Value) []Value {
	v := co.checkAny(args, 1)
	if len(args) < 2 {
		co.badArgType(2, args, "nil or table")
	}
	mt := args[1]
	if !mt.IsNil() && mt.typ != TTable {
		co.badArgType(2, args, "nil or table")
	}
	if mt.IsNil() {
		co.setMetatable(v, nil)
	} else {
		co.setMetatable(v, mt.Table())
	}
	return []Value{v}
}

func debugGetRegistry(co *Thread, args []Value) []Value {
	return []Value{TableValue(co.state.registry)}
}

func nativeUpvalue(n *NativeFunction, idx int) *Cell {
	if idx < 1 || idx > len(n.upvals) {
		return nil
	}
	return n.upvals[idx-1]
}

func closureUpvalue(fn Value, idx int) (string, *Cell, bool) {
	if c := fn.Closure(); c != nil {
		if idx < 1 || idx > len(c.upvals) {
			return "", nil, false
		}
		name := ""
		if idx-1 < len(c.proto.upvals) {
			name = c.proto.upvals[idx-1].name
		}
		if name == "" {
			name = "(no name)"
		}
		return name, c.upvals[idx-1], true
	}
	if n := fn.Native(); n != nil {
		cell := nativeUpvalue(n, idx)
		if cell == nil {
			return "", nil, false
		}
		return "", cell, true
	}
	return "", nil, false
}

func debugGetUpvalue(co *Thread, args []Value) []Value {
	fn := co.checkFunction(args, 1)
	idx := int(co.checkIntegerArg(args, 2))
	name, cell, ok := closureUpvalue(fn, idx)
	if !ok {
		return nil
	}
	return []Value{StringValue(name), cell.v}
}

func debugSetUpvalue(co *Thread, args []Value) []Value {
	fn := co.checkFunction(args, 1)
	idx := int(co.checkIntegerArg(args, 2))
	v := co.checkAny(args, 3)
	name, cell, ok := closureUpvalue(fn, idx)
	if !ok {
		return nil
	}
	cell.v = v
	return []Value{StringValue(name)}
}

func debugUpvalueID(co *Thread, args []Value) []Value {
	fn := co.checkFunction(args, 1)
	idx := int(co.checkIntegerArg(args, 2))
	_, cell, ok := closureUpvalue(fn, idx)
	if !ok {
		return []Value{Nil}
	}
	return []Value{LightUserDataValue(cell)}
}

func debugUpvalueJoin(co *Thread, args []Value) []Value {
	f1 := co.checkFunction(args, 1)
	n1 := int(co.checkIntegerArg(args, 2))
	f2 := co.checkFunction(args, 3)
	n2 := int(co.checkIntegerArg(args, 4))
	c1 := f1.Closure()
	c2 := f2.Closure()
	if c1 == nil {
		co.argError(1, "Lua function expected")
	}
	if c2 == nil {
		co.argError(3, "Lua function expected")
	}
	if n1 < 1 || n1 > len(c1.upvals) {
		co.argError(2, "invalid upvalue index")
	}
	if n2 < 1 || n2 > len(c2.upvals) {
		co.argError(4, "invalid upvalue index")
	}
	c1.upvals[n1-1] = c2.upvals[n2-1]
	return nil
}

func debugGetUserValue(co *Thread, args []Value) []Value {
	v := co.checkAny(args, 1)
	n := int(co.optIntegerArg(args, 2, 1))
	if v.typ != TUserData {
		return []Value{Nil}
	}
	u := v.UserData()
	if n < 1 || n > len(u.uservalues) {
		return []Value{Nil}
	}
	return []Value{u.uservalues[n-1], BoolValue(true)}
}

func debugSetUserValue(co *Thread, args []Value) []Value {
	v := co.checkAny(args, 1)
	val := co.checkAny(args, 2)
	n := int(co.optIntegerArg(args, 3, 1))
	if v.typ != TUserData {
		co.badArgType(1, args, "userdata")
	}
	u := v.UserData()
	if n < 1 || n > len(u.uservalues) {
		return []Value{Nil}
	}
	u.uservalues[n-1] = val
	return []Value{v}
}

func debugGetHook(co *Thread, args []Value) []Value {
	t, _ := debugThreadAndOffset(co, args)
	if t.hook.typ != TFunction {
		return []Value{Nil}
	}
	mask := ""
	if t.hookMask&hookMaskCall != 0 {
		mask += "c"
	}
	if t.hookMask&hookMaskReturn != 0 {
		mask += "r"
	}
	if t.hookMask&hookMaskLine != 0 {
		mask += "l"
	}
	return []Value{t.hook, StringValue(mask), IntValue(int64(t.hookCount))}
}

func debugSetHook(co *Thread, args []Value) []Value {
	t, off := debugThreadAndOffset(co, args)
	hookArg, _ := co.argAt(args, off+1)
	if hookArg.IsNil() {
		t.hook = Nil
		t.hookMask = 0
		t.hookCount = 0
		t.hookCounter = 0
		return nil
	}
	hook := co.checkFunction(args, off+1)
	maskStr := co.checkStringArg(args, off+2)
	count := int(co.optIntegerArg(args, off+3, 0))
	var mask uint8
	if strings.ContainsRune(maskStr, 'c') {
		mask |= hookMaskCall
	}
	if strings.ContainsRune(maskStr, 'r') {
		mask |= hookMaskReturn
	}
	if strings.ContainsRune(maskStr, 'l') {
		mask |= hookMaskLine
	}
	if count > 0 {
		mask |= hookMaskCount
	}
	oldLine := t.hookMask&hookMaskLine != 0
	if mask == 0 {
		t.hook = Nil
		t.hookMask = 0
		t.hookCount = count
		t.hookCounter = 0
	} else {
		t.hook = hook
		t.hookMask = mask
		t.hookCount = count
		t.hookCounter = count
		if mask&hookMaskLine != 0 && !oldLine && len(t.frames) > 0 {
			f := t.frames[len(t.frames)-1]
			f.lastHookPC = f.pc - 1
			if f.lastHookPC < 0 {
				f.lastHookPC = 0
			}
		}
	}
	return nil
}

type debugTraceEntry struct {
	native bool
	name   string
	frame  *Frame
}

func debugTraceName(t *Thread) []debugTraceEntry {
	if t != nil && len(t.frames) == 0 && len(t.nativeStack) == 0 && t.lastErr != nil && len(t.lastErr.traceItems) > 0 {
		return append([]debugTraceEntry(nil), t.lastErr.traceItems...)
	}
	var items []debugTraceEntry
	// Active native calls are on top of the Lua stack at this point. They are
	// listed from innermost to outermost.
	for i := len(t.nativeStack) - 1; i >= 0; i-- {
		items = append(items, debugTraceEntry{native: true, name: t.nativeStack[i]})
	}
	for i := len(t.frames) - 1; i >= 0; i-- {
		items = append(items, debugTraceEntry{frame: t.frames[i]})
	}
	return items
}

func (co *Thread) captureErrorTrace() []debugTraceEntry {
	var items []debugTraceEntry
	if len(co.nativeStack) > 0 {
		items = append(items, debugTraceEntry{native: true, name: co.nativeStack[len(co.nativeStack)-1]})
	}
	return items
}

func debugFrameLine(f *Frame) string {
	if f.native != nil {
		if f.callName != "" {
			return "[C]: in function '" + f.callName + "'"
		}
		return "[C]: in ?"
	}
	p := f.closure.proto
	if p == nil {
		return "[C]: in ?"
	}
	loc := ""
	if f.currentLine() > 0 {
		loc = fmt.Sprintf("%s:%d: ", p.shortSrc, f.currentLine())
	} else if p.shortSrc != "" {
		loc = p.shortSrc + ": "
	}
	if f.isHookCall {
		return loc + "in hook"
	}
	if f.callNameWhat != "" {
		if f.callName != "" {
			return loc + "in " + f.callNameWhat + " '" + f.callName + "'"
		}
		return loc + "in " + f.callNameWhat
	}
	if p.lineDefined == 0 {
		return loc + "in main chunk"
	}
	name := p.name
	if name != "" {
		switch p.nameWhat {
		case "local":
			return loc + "in local '" + name + "'"
		case "upvalue":
			return loc + "in upvalue '" + name + "'"
		case "global":
			return loc + "in global '" + name + "'"
		case "field":
			return loc + "in field '" + name + "'"
		case "method":
			return loc + "in method '" + name + "'"
		case "metamethod":
			return loc + "in metamethod '" + name + "'"
		}
		return loc + "in function '" + name + "'"
	}
	return fmt.Sprintf("%s%s: in function <%s:%d>", loc, p.shortSrc, p.shortSrc, p.lineDefined)
}

func debugTracebackString(t *Thread, msg string, skip int) string {
	var b strings.Builder
	if msg != "" {
		b.WriteString(msg)
		b.WriteByte('\n')
	}
	b.WriteString("stack traceback:")
	items := debugTraceName(t)
	addItem := func(it debugTraceEntry) {
		b.WriteString("\n\t")
		if it.native {
			if it.name != "" {
				b.WriteString("[C]: in function '")
				b.WriteString(it.name)
				b.WriteString("'")
			} else {
				b.WriteString("[C]: in ?")
			}
			return
		}
		b.WriteString(debugFrameLine(it.frame))
	}
	if len(items)-skip > 21 {
		for i := skip; i < skip+10; i++ {
			addItem(items[i])
		}
		n := len(items) - skip - 21
		b.WriteString(fmt.Sprintf("\n\t...\t(skipping %d levels)", n))
		for i := len(items) - 11; i < len(items); i++ {
			addItem(items[i])
		}
	} else {
		for i := skip; i < len(items); i++ {
			addItem(items[i])
		}
	}
	for _, m := range t.handlerErrorMeta {
		b.WriteString("\n\t")
		b.WriteString(m)
	}
	return b.String()
}

func debugTraceback(co *Thread, args []Value) []Value {
	t, off := debugThreadAndOffset(co, args)
	msgArg, hasMsg := co.argAt(args, off+1)
	var msg string
	if hasMsg && !msgArg.IsNil() {
		if msgArg.typ == TString {
			msg = msgArg.str
		} else if msgArg.IsNumber() {
			msg = NumberToString(msgArg)
		} else {
			return []Value{msgArg}
		}
	}
	defLevel := int64(0)
	if t == co {
		defLevel = 1
	}
	level := co.optIntegerArg(args, off+2, defLevel)
	if level < 0 {
		level = 0
	}
	return []Value{StringValue(debugTracebackString(t, msg, int(level)))}
}

func debugDebug(co *Thread, args []Value) []Value {
	reader := bufio.NewReader(co.state.stdin)
	for {
		io.WriteString(co.state.stderr, "lua_debug> ")
		line, err := reader.ReadString('\n')
		if err != nil && len(line) == 0 {
			return nil
		}
		if line == "cont\n" || line == "cont" {
			return nil
		}
		fn, lerr := co.state.loadSource(line, "=(debug command)", "t", Nil, false)
		if lerr != nil {
			io.WriteString(co.state.stderr, lerr.Error()+"\n")
			continue
		}
		_, rerr, ok := co.protectCall(fn, nil, Nil, false)
		if !ok {
			io.WriteString(co.state.stderr, rerr.Error()+"\n")
		}
	}
}
