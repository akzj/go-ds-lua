package luavm

import (
	"fmt"
	"io"
	"os"
	"strings"
)

func (s *State) openBase() {
	s.setGlobalFunc("assert", baseAssert)
	s.setGlobalFunc("collectgarbage", baseCollectGarbage)
	s.setGlobalFunc("dofile", baseDoFile)
	s.setGlobalFunc("error", baseError)
	s.setGlobalFunc("getmetatable", baseGetMetatable)
	s.setGlobalFunc("ipairs", baseIPairs)
	s.setGlobalFunc("load", baseLoad)
	s.setGlobalFunc("loadfile", baseLoadFile)
	s.setGlobalFunc("next", baseNext)
	s.setGlobalFunc("pairs", basePairs)
	s.setGlobalFunc("pcall", basePCall)
	s.setGlobalFunc("print", basePrint)
	s.setGlobalFunc("warn", baseWarn)
	s.setGlobalFunc("rawequal", baseRawEqual)
	s.setGlobalFunc("rawlen", baseRawLen)
	s.setGlobalFunc("rawget", baseRawGet)
	s.setGlobalFunc("rawset", baseRawSet)
	s.setGlobalFunc("select", baseSelect)
	s.setGlobalFunc("setmetatable", baseSetMetatable)
	s.setGlobalFunc("tonumber", baseToNumber)
	s.setGlobalFunc("tostring", baseToString)
	s.setGlobalFunc("type", baseType)
	s.setGlobalFunc("xpcall", baseXPCall)
}

func (s *State) loadSource(source, chunkName, mode string, env Value, envProvided bool) (Value, *LuaError) {
	if mode == "" {
		mode = "bt"
	}
	if strings.ContainsRune(mode, 'B') {
		return Nil, &LuaError{Value: StringValue("invalid mode")}
	}
	isBinary := len(source) > 0 && source[0] == 0x1b
	if isBinary {
		if !strings.ContainsRune(mode, 'b') {
			return Nil, &LuaError{Value: StringValue(fmt.Sprintf("attempt to load a binary chunk (mode is '%s')", mode))}
		}
		return s.loadBinary(source, chunkName, env, envProvided)
	}
	if !strings.ContainsRune(mode, 't') {
		return Nil, &LuaError{Value: StringValue(fmt.Sprintf("attempt to load a text chunk (mode is '%s')", mode))}
	}
	if !envProvided {
		env = TableValue(s.global)
	}
	p, err := CompileSource(source, chunkName)
	if err != nil {
		return Nil, err
	}
	up := []*Cell{s.newCell(env)}
	return ClosureValue(s.newClosure(p, up)), nil
}

func (s *State) loadBinary(source, chunkName string, env Value, envProvided bool) (Value, *LuaError) {
	p, msg := decodeBinary(source)
	if msg != "" {
		return Nil, &LuaError{Value: StringValue(msg)}
	}
	ups := make([]*Cell, len(p.upvals))
	for i := range ups {
		ups[i] = s.newCell(Nil)
	}
	if len(ups) > 0 {
		first := TableValue(s.global)
		if envProvided {
			first = env
		}
		ups[0] = s.newCell(first)
	}
	return ClosureValue(s.newClosure(p, ups)), nil
}

func readChunkFile(filename string, stdin io.Reader) (string, *LuaError) {
	var data []byte
	var err error
	if filename == "" {
		data, err = io.ReadAll(stdin)
	} else {
		data, err = os.ReadFile(filename)
	}
	if err != nil {
		name := filename
		if filename == "" {
			name = "stdin"
		}
		return "", &LuaError{Value: StringValue(fmt.Sprintf("cannot open %s: %s", name, err.Error()))}
	}
	// Skip a UTF-8 BOM.
	if len(data) >= 3 && data[0] == 0xEF && data[1] == 0xBB && data[2] == 0xBF {
		data = data[3:]
	}
	// Skip a leading '#' line, replacing it by a newline to keep line numbers.
	if len(data) > 0 && data[0] == '#' {
		i := 0
		for i < len(data) && data[i] != '\n' {
			i++
		}
		if i < len(data) {
			data = data[i+1:]
		} else {
			data = nil
		}
		if len(data) > 0 && data[0] == 0x1b {
			// A binary chunk after a shebang starts directly at its
			// signature, as in luaL_loadfilex.
			return string(data), nil
		}
		data = append([]byte{'\n'}, data...)
	}
	return string(data), nil
}

func (s *State) loadFileChunk(filename, mode string, env Value, envProvided bool) (Value, *LuaError) {
	src, err := readChunkFile(filename, s.stdin)
	if err != nil {
		return Nil, err
	}
	chunkName := "=stdin"
	if filename != "" {
		chunkName = "@" + filename
	}
	return s.loadSource(src, chunkName, mode, env, envProvided)
}

func baseAssert(co *Thread, args []Value) []Value {
	if len(args) > 0 && args[0].Truthy() {
		return args
	}
	if len(args) == 0 {
		co.argError(1, "value expected")
	}
	msg := StringValue("assertion failed!")
	if len(args) >= 2 {
		msg = args[1]
	}
	level := 1
	if !co.nativeHasCallSite() {
		level = 0
	}
	co.raiseError(msg, level)
	return nil
}

func (co *Thread) raiseError(msg Value, level int) {
	if msg.typ == TString && level > 0 {
		msg = StringValue(co.where(level) + msg.str)
	}
	panic(&LuaError{Value: msg, traceItems: co.captureErrorTrace()})
}

func baseError(co *Thread, args []Value) []Value {
	if len(args) == 0 || args[0].IsNil() {
		panic(&LuaError{Value: StringValue("<no error object>")})
	}
	msg := args[0]
	level := int(co.optIntegerArg(args, 2, 1))
	if !co.nativeHasCallSite() {
		level = 0
	}
	co.raiseError(msg, level)
	return nil
}

func baseType(co *Thread, args []Value) []Value {
	v := co.checkAny(args, 1)
	return []Value{StringValue(typeNameOf(v))}
}

func baseToString(co *Thread, args []Value) []Value {
	v := co.checkAny(args, 1)
	return []Value{StringValue(co.tostringValue(v))}
}

func basePrint(co *Thread, args []Value) []Value {
	var b strings.Builder
	for i, v := range args {
		if i > 0 {
			b.WriteByte('\t')
		}
		b.WriteString(co.tostringValue(v))
	}
	b.WriteByte('\n')
	io.WriteString(co.state.stdout, b.String())
	return nil
}

func baseWarn(co *Thread, args []Value) []Value {
	if len(args) == 0 {
		co.argError(1, "string expected, got no value")
	}
	parts := make([]string, len(args))
	for i := range args {
		parts[i] = co.checkStringArg(args, i+1)
	}
	if len(parts) == 1 && strings.HasPrefix(parts[0], "@") {
		switch parts[0] {
		case "@on":
			co.state.warnings = true
		case "@off":
			co.state.warnings = false
		}
		return nil
	}
	if co.state.warnings {
		io.WriteString(co.state.stderr, "Lua warning: "+strings.Join(parts, "")+"\n")
	}
	return nil
}

func baseGetMetatable(co *Thread, args []Value) []Value {
	v := co.checkAny(args, 1)
	mt := co.getMetatable(v)
	if mt == nil {
		return []Value{Nil}
	}
	if protected := mt.RawGetString("__metatable"); !protected.IsNil() {
		return []Value{protected}
	}
	return []Value{TableValue(mt)}
}

func baseSetMetatable(co *Thread, args []Value) []Value {
	t := co.checkTable(args, 1)
	if len(args) < 2 {
		co.badArgType(2, args, "nil or table")
	}
	v := args[1]
	if !v.IsNil() && v.typ != TTable {
		co.badArgType(2, args, "nil or table")
	}
	if t.meta != nil && !t.meta.RawGetString("__metatable").IsNil() {
		co.runtimeError("cannot change a protected metatable")
	}
	if v.IsNil() {
		t.SetMetatable(nil)
	} else {
		t.SetMetatable(v.Table())
	}
	co.state.armFinalizer(TableValue(t))
	return []Value{TableValue(t)}
}

func baseRawEqual(co *Thread, args []Value) []Value {
	a := co.checkAny(args, 1)
	b := co.checkAny(args, 2)
	return []Value{BoolValue(RawEqual(a, b))}
}

func baseRawGet(co *Thread, args []Value) []Value {
	t := co.checkTable(args, 1)
	k := co.checkAny(args, 2)
	return []Value{t.RawGet(k)}
}

func baseRawSet(co *Thread, args []Value) []Value {
	t := co.checkTable(args, 1)
	k := co.checkAny(args, 2)
	v := co.checkAny(args, 3)
	t.RawSet(k, v)
	return []Value{TableValue(t)}
}

func baseRawLen(co *Thread, args []Value) []Value {
	v := co.checkAny(args, 1)
	switch v.typ {
	case TString:
		return []Value{IntValue(int64(len(v.str)))}
	case TTable:
		return []Value{IntValue(v.Table().RawLen())}
	}
	co.badArgType(1, args, "table or string")
	return nil
}

func baseNext(co *Thread, args []Value) []Value {
	t := co.checkTable(args, 1)
	k, _ := co.argAt(args, 2)
	nk, nv, ok := t.Next(k)
	if !ok {
		return []Value{Nil}
	}
	return []Value{nk, nv}
}

func basePairs(co *Thread, args []Value) []Value {
	v := co.checkAny(args, 1)
	if mm := co.metamethod(v, "__pairs"); !mm.IsNil() {
		res := co.callMeta(mm, []Value{v}, "pairs")
		return adjustResults(res, 4)
	}
	next := co.state.global.RawGetString("next")
	if next.typ != TFunction {
		next = NativeValue(co.state.newNative("next", baseNext))
	}
	return []Value{next, v, Nil, Nil}
}

func baseIPairs(co *Thread, args []Value) []Value {
	v := co.checkAny(args, 1)
	iter, ok := co.state.libData["ipairsaux"].(Value)
	if !ok || iter.typ != TFunction {
		iter = NativeValue(co.state.newNative("ipairsaux", func(co *Thread, a []Value) []Value {
			t := co.checkAny(a, 1)
			i := co.checkIntegerArg(a, 2)
			i++
			val := co.getTable(t, IntValue(i))
			if val.IsNil() {
				return []Value{Nil}
			}
			return []Value{IntValue(i), val}
		}))
		co.state.libData["ipairsaux"] = iter
	}
	return []Value{iter, v, IntValue(0)}
}

func baseSelect(co *Thread, args []Value) []Value {
	if len(args) == 0 {
		co.argError(1, "number expected, got no value")
	}
	if args[0].typ == TString && len(args[0].str) > 0 && args[0].str[0] == '#' {
		return []Value{IntValue(int64(len(args) - 1))}
	}
	n := co.checkIntegerArg(args, 1)
	total := int64(len(args) - 1)
	if n < 0 {
		n = total + n + 1
	} else if n > total {
		n = total + 1
	}
	if n < 1 {
		co.argError(1, "index out of range")
	}
	start := int(n)
	if start > len(args)-1 {
		return nil
	}
	return args[start:]
}

func baseToNumber(co *Thread, args []Value) []Value {
	if len(args) < 2 || args[1].IsNil() {
		v := co.checkAny(args, 1)
		if v.IsNumber() {
			return []Value{v}
		}
		if v.typ == TString {
			if n, ok := ParseLuaNumber(v.str); ok {
				return []Value{n}
			}
		}
		return []Value{Nil}
	}
	base := co.checkIntegerArg(args, 2)
	if base < 2 || base > 36 {
		co.argError(2, "base out of range")
	}
	if len(args) < 1 || args[0].typ != TString {
		co.badArgType(1, args, "string")
	}
	s := trimASCIISpace(args[0].str)
	if s == "" {
		return []Value{Nil}
	}
	neg := false
	if s[0] == '+' || s[0] == '-' {
		neg = s[0] == '-'
		s = s[1:]
	}
	if s == "" {
		return []Value{Nil}
	}
	var n uint64
	for i := 0; i < len(s); i++ {
		c := s[i]
		var d int
		switch {
		case c >= '0' && c <= '9':
			d = int(c - '0')
		case c >= 'a' && c <= 'z':
			d = int(c-'a') + 10
		case c >= 'A' && c <= 'Z':
			d = int(c-'A') + 10
		default:
			return []Value{Nil}
		}
		if int64(d) >= base {
			return []Value{Nil}
		}
		n = n*uint64(base) + uint64(d)
	}
	if neg {
		n = -n
	}
	return []Value{IntValue(int64(n))}
}

func basePCall(co *Thread, args []Value) []Value {
	co.checkAny(args, 1)
	rets, err, ok := co.protectCall(args[0], args[1:], Nil, false)
	if !ok {
		return []Value{BoolValue(false), err.Value}
	}
	out := make([]Value, 1, len(rets)+1)
	out[0] = BoolValue(true)
	out = append(out, rets...)
	return out
}

func baseXPCall(co *Thread, args []Value) []Value {
	co.checkAny(args, 1)
	handler := co.checkFunction(args, 2)
	rets, err, ok := co.protectCall(args[0], args[2:], handler, true)
	if !ok {
		return []Value{BoolValue(false), err.Value}
	}
	out := make([]Value, 1, len(rets)+1)
	out[0] = BoolValue(true)
	out = append(out, rets...)
	return out
}

func baseLoad(co *Thread, args []Value) []Value {
	co.checkAny(args, 1)
	mode := "bt"
	if len(args) >= 3 && !args[2].IsNil() {
		mode = co.checkStringArg(args, 3)
		if strings.ContainsRune(mode, 'B') {
			co.argError(3, "invalid mode")
		}
	}
	envProvided := len(args) >= 4
	env := Nil
	if envProvided {
		env = args[3]
	}
	v := args[0]
	var fn Value
	var lerr *LuaError
	if v.typ == TString || v.IsNumber() {
		src := v.str
		if v.typ != TString {
			src = NumberToString(v)
		}
		chunkName := src
		if len(args) >= 2 && !args[1].IsNil() {
			chunkName = co.checkStringArg(args, 2)
		}
		fn, lerr = co.state.loadSource(src, chunkName, mode, env, envProvided)
	} else if v.typ == TFunction {
		chunkName := "=(load)"
		if len(args) >= 2 && !args[1].IsNil() {
			chunkName = co.checkStringArg(args, 2)
		}
		var b strings.Builder
		co.nonYieldable++
		defer func() { co.nonYieldable-- }()
		for {
			part, err, ok := co.protectCall(v, nil, Nil, false)
			if !ok {
				return []Value{Nil, err.Value}
			}
			if len(part) == 0 || part[0].IsNil() {
				break
			}
			rv := part[0]
			if rv.typ == TString {
				if len(rv.str) == 0 {
					break
				}
				b.WriteString(rv.str)
			} else if rv.IsNumber() {
				b.WriteString(NumberToString(rv))
			} else {
				msg := "reader function must return a string"
				if loc := co.where(1); loc != "" {
					msg = loc + msg
				}
				return []Value{Nil, StringValue(msg)}
			}
		}
		fn, lerr = co.state.loadSource(b.String(), chunkName, mode, env, envProvided)
	} else {
		co.badArgType(1, args, "function")
	}
	if lerr != nil {
		return []Value{Nil, lerr.Value}
	}
	return []Value{fn}
}

func baseLoadFile(co *Thread, args []Value) []Value {
	filename := ""
	if len(args) >= 1 && !args[0].IsNil() {
		filename = co.checkStringArg(args, 1)
	}
	mode := "bt"
	if len(args) >= 2 && !args[1].IsNil() {
		mode = co.checkStringArg(args, 2)
		if strings.ContainsRune(mode, 'B') {
			co.argError(2, "invalid mode")
		}
	}
	envProvided := len(args) >= 3
	env := Nil
	if envProvided {
		env = args[2]
	}
	fn, lerr := co.state.loadFileChunk(filename, mode, env, envProvided)
	if lerr != nil {
		return []Value{Nil, lerr.Value}
	}
	return []Value{fn}
}

func baseDoFile(co *Thread, args []Value) []Value {
	filename := ""
	if len(args) >= 1 && !args[0].IsNil() {
		filename = co.checkStringArg(args, 1)
	}
	fn, lerr := co.state.loadFileChunk(filename, "bt", Nil, false)
	if lerr != nil {
		panic(lerr)
	}
	return co.call(fn, nil)
}

func baseCollectGarbage(co *Thread, args []Value) []Value {
	opt := co.checkOption(args, 1, "collect", "collect", "stop", "restart", "count", "step", "isrunning", "incremental", "generational", "param")
	s := co.state
	if s.finalizerRunning {
		// Lua's GC entry points are reentrancy guards; every option returns no
		// value while a finalizer is running.
		return nil
	}
	switch opt {
	case "collect":
		co.gcCollect()
		return []Value{IntValue(0)}
	case "stop":
		s.gcStopped = true
		s.memStopValid = false
		s.gcStepBudget = 0
		return []Value{IntValue(0)}
	case "restart":
		s.gcStopped = false
		s.memStopValid = false
		s.memValid = false
		s.gcStepBudget = 0
		return []Value{IntValue(0)}
	case "count":
		return []Value{FloatValue(co.state.memoryKB())}
	case "step":
		siz := co.optIntegerArg(args, 2, 0)
		return []Value{BoolValue(co.gcStep(siz))}
	case "isrunning":
		return []Value{BoolValue(!s.gcStopped)}
	case "incremental", "generational":
		old := s.gcMode
		s.gcMode = opt
		return []Value{StringValue(old)}
	case "param":
		name := co.checkStringArg(args, 2)
		defaults := map[string]int64{
			"minormul": 20, "majorminor": 13, "minormajor": 20,
			"pause": 200, "stepmul": 100, "stepsize": 13,
		}
		def, ok := defaults[name]
		if !ok {
			co.argError(2, fmt.Sprintf("invalid option '%s'", name))
		}
		old, ok := s.gcParams[name]
		if !ok {
			old = def
		}
		if len(args) >= 3 && !args[2].IsNil() {
			nv := co.checkIntegerArg(args, 3)
			if nv < 0 {
				nv = 0
			}
			if nv > 100000 {
				nv = 100000
			}
			s.gcParams[name] = nv
		}
		return []Value{IntValue(old)}
	}
	return nil
}
