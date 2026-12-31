package luavm

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"weak"
)

// LuaError is an error raised by Lua code. Value can be any Lua value.
type LuaError struct {
	Value      Value
	traceback  string
	needPos    bool
	metaFrames []string
	traceItems []debugTraceEntry
}

func (e *LuaError) Error() string {
	if e.Value.typ == TString {
		return e.Value.str
	}
	return fmt.Sprintf("(error object is a %s value)", e.Value.typ.String())
}

func (e *LuaError) StringValue() string {
	return e.Error()
}

func panicError(msg string) {
	panic(&LuaError{Value: StringValue(msg), needPos: true})
}

type threadStatus uint8

const (
	statusSuspended threadStatus = iota
	statusRunning
	statusNormal
	statusDead
	statusStart
)

type Frame struct {
	closure       *Closure
	locals        []*Cell
	smallCells    [2]Cell
	smallLocals   [2]*Cell
	stack         []Value
	marks         []int
	tbc           []Value
	pc            int
	caller        *Frame
	wanted        int
	goCall        bool
	hiddenVarargs []Value
	varargTable   *Table
	hookPending   bool
	lastHookLine  int
	lastHookPC    int
	isHookCall    bool
	native        *NativeFunction
	callName      string
	callNameWhat  string
	isTailCall    bool
	extraargs     int
	ftransfer     int
	ntransfer     int
	transferVals  []Value
}

func (f *Frame) currentLine() int {
	if f == nil {
		return 0
	}
	if f.closure == nil {
		return -1
	}
	if f.pc > 0 && f.pc <= len(f.closure.proto.code) {
		return int(f.closure.proto.code[f.pc-1].line)
	}
	return f.closure.proto.lineDefined
}

func (f *Frame) getLocal(slot int) Value {
	if slot < 0 || slot >= len(f.locals) || f.locals[slot] == nil {
		return Nil
	}
	return f.locals[slot].v
}

type coroutineCloseSignal struct{}

const (
	hookMaskCall uint8 = 1 << iota
	hookMaskReturn
	hookMaskLine
	hookMaskCount
)

// Thread is a Lua coroutine (or the main thread).
type Thread struct {
	state  *State
	frames []*Frame
	isMain bool
	status threadStatus
	// Coroutine scheduling. The coroutine goroutine blocks in yield/resume
	// channels, preserving the complete Go call stack and therefore the VM
	// continuation across both native and metamethod calls.
	resumeCh            chan resumeMsg
	eventCh             chan coroutineEvent
	startFn             Value
	lastErr             *LuaError
	lastResult          []Value
	parent              *Thread
	nativeStack         []string
	nativePtrs          []*NativeFunction
	hook                Value
	hookMask            uint8
	hookCount           int
	hookCounter         int
	hookActive          bool
	launchingHook       bool
	insCount            uint64
	pendingName         string
	pendingWhat         string
	pendingExtra        int
	pendingCallDesc     string
	handlerErrorMeta    []string
	overflowGrace       int
	closing             bool
	nonYieldable        int
	coroutineDepth      int
	pendingNativeMethod string
	nativeMethodStack   []string
	nativeCtxStack      []bool
	doneCh              chan struct{}
	discard             bool
}

type coroutineEvent struct {
	kind int // 0 = return, 1 = error, 2 = yield, 3 = closed
	vals []Value
	err  *LuaError
}

type resumeMsg struct {
	vals  []Value
	close bool
}

type State struct {
	global           *Table
	registry         *Table
	loaded           *Table
	typeMetas        []*Table
	main             *Thread
	nextID           uint64
	stdout           io.Writer
	stderr           io.Writer
	stdin            io.Reader
	startTime        time.Time
	warnings         bool
	warnLast         string
	gcStopped        bool
	closeDepth       int
	gcMode           string
	libData          map[string]any
	gcParams         map[string]int64
	rng              [4]uint64
	finalizerMu          sync.Mutex
	finalizerQueue       []Value
	finalizerQueued      atomic.Bool
	finalizerRunning     bool
	finalizerSeen        uint64
	finalizerTables      []weak.Pointer[Table]
	finalizerUsers       []weak.Pointer[UserData]
	lastSweepFinalizable bool
	shortStrings     map[string]string
	memValid         bool
	memEpoch         uint64
	memShown         float64
	memCollected     bool
	memStopValid     bool
	memStopBase      float64
	memStopEpoch     uint64
	closed           bool
	ignoreEnv        bool
	gcDebtSeen       int64
	gcDebtLimit      int64
	gcStepBudget     int64
}

// Options configures a new Lua state.
type Options struct {
	// IgnoreEnv disables Lua's use of environment variables such as
	// LUA_PATH, LUA_CPATH and LUA_INIT (the -E command-line option).
	IgnoreEnv bool
}

func NewState() *State {
	return NewStateWithOptions(Options{})
}

func NewStateWithOptions(opts Options) *State {
	s := &State{
		global:       NewTable(),
		registry:     NewTable(),
		loaded:       NewTable(),
		typeMetas:    make([]*Table, int(TLightUserData)+1),
		stdout:       os.Stdout,
		stderr:       os.Stderr,
		stdin:        os.Stdin,
		startTime:    time.Now(),
		warnings:     false,
		gcMode:       "incremental",
		libData:      make(map[string]any),
		gcParams:     make(map[string]int64),
		shortStrings: make(map[string]string),
		ignoreEnv:    opts.IgnoreEnv,
		gcDebtLimit:  minWeakSweepDebt,
	}
	s.main = &Thread{state: s, isMain: true, status: statusRunning}
	s.registry.RawSetString("_LOADED", TableValue(s.loaded))
	s.registry.RawSetString("_PRELOAD", TableValue(NewTable()))
	s.registry.RawSetString("_MAINTHREAD", ThreadValue(s.main))
	s.openLibs()
	return s
}

func (s *State) allocID() uint64 {
	s.nextID++
	return s.nextID
}

func (s *State) newCell(v Value) *Cell {
	return &Cell{v: v, id: s.allocID()}
}

func (s *State) newClosure(p *proto, upvals []*Cell) *Closure {
	luaAllocEpoch.Add(1)
	noteAlloc()
	return &Closure{proto: p, upvals: upvals, id: s.allocID()}
}

func (s *State) newNative(name string, fn func(co *Thread, args []Value) []Value, upvals ...*Cell) *NativeFunction {
	luaAllocEpoch.Add(1)
	noteAlloc()
	return &NativeFunction{name: name, fn: fn, upvals: upvals, id: s.allocID()}
}

func (s *State) MainThread() *Thread { return s.main }

func (s *State) Global() *Table { return s.global }

func (s *State) Registry() *Table { return s.registry }

func (s *State) Stdout() io.Writer     { return s.stdout }
func (s *State) Stderr() io.Writer     { return s.stderr }
func (s *State) SetStdout(w io.Writer) { s.stdout = w }
func (s *State) SetStderr(w io.Writer) { s.stderr = w }
func (s *State) SetStdin(r io.Reader)  { s.stdin = r }

// SetWarnings enables or disables Lua warning output (the -W option).
func (s *State) SetWarnings(on bool) { s.warnings = on }

func (s *State) typeMetatable(t Type) *Table {
	if t == TFloat {
		t = TInt
	}
	if int(t) >= len(s.typeMetas) {
		return nil
	}
	return s.typeMetas[t]
}

func (s *State) setTypeMetatable(t Type, mt *Table) {
	if t == TFloat {
		t = TInt
	}
	if t == TInt {
		if int(TFloat) < len(s.typeMetas) {
			s.typeMetas[TFloat] = mt
		}
	}
	if int(t) < len(s.typeMetas) {
		s.typeMetas[t] = mt
	}
}

func (co *Thread) getMetatable(v Value) *Table {
	switch v.typ {
	case TTable:
		return v.Table().meta
	case TUserData:
		return v.UserData().meta
	default:
		return co.state.typeMetatable(v.typ)
	}
}

func (co *Thread) metamethod(v Value, name string) Value {
	mt := co.getMetatable(v)
	if mt == nil {
		return Nil
	}
	return mt.RawGetString(name)
}

func (co *Thread) setMetatable(v Value, mt *Table) {
	switch v.typ {
	case TTable:
		v.Table().SetMetatable(mt)
		co.state.armFinalizer(v)
	case TUserData:
		v.UserData().meta = mt
		co.state.armFinalizer(v)
	default:
		co.state.setTypeMetatable(v.typ, mt)
	}
}

func typeNameOf(v Value) string {
	return v.typ.String()
}

// errorTypeName implements luaT_objtypename: tables/userdata honor their
// metatable's __name, light userdata has the distinct name "light userdata",
// and other values use their basic type name.
func (co *Thread) errorTypeName(v Value) string {
	if v.typ == TTable || v.typ == TUserData {
		if mt := co.getMetatable(v); mt != nil {
			if n := mt.RawGetString("__name"); n.typ == TString {
				return n.str
			}
		}
	}
	if v.typ == TLightUserData {
		return "light userdata"
	}
	return typeNameOf(v)
}

func (co *Thread) addPositionAtFrame(f *Frame, err *LuaError) {
	if err == nil || !err.needPos {
		return
	}
	err.needPos = false
	line := f.currentLine()
	if f != nil && line > 0 {
		err.Value = StringValue(fmt.Sprintf("%s:%d: %s", f.closure.proto.shortSrc, line, err.Error()))
	} else if f != nil {
		err.Value = StringValue(fmt.Sprintf("%s:?: %s", f.closure.proto.shortSrc, err.Error()))
	} else {
		err.Value = StringValue(err.Error())
	}
}

func (co *Thread) normalizeError(err *LuaError) *LuaError {
	if err == nil {
		return nil
	}
	if err.needPos {
		if len(co.frames) > 0 {
			co.addPositionAtFrame(co.frames[len(co.frames)-1], err)
		} else {
			err.needPos = false
			err.Value = StringValue(err.Error())
		}
	}
	if err.Value.typ == TNil {
		err.Value = StringValue("<no error object>")
	}
	return err
}

func (co *Thread) topFrame() *Frame {
	if len(co.frames) == 0 {
		return nil
	}
	return co.frames[len(co.frames)-1]
}

func (co *Thread) where(level int) string {
	idx := len(co.frames) - level
	if idx < 0 || idx >= len(co.frames) {
		return ""
	}
	f := co.frames[idx]
	line := f.currentLine()
	if line <= 0 {
		return ""
	}
	return fmt.Sprintf("%s:%d: ", f.closure.proto.shortSrc, line)
}

func (co *Thread) errorAt(line int, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	src := ""
	if f := co.topFrame(); f != nil {
		src = f.closure.proto.shortSrc
	} else {
		src = "?"
	}
	pos := fmt.Sprintf("%d", line)
	if line <= 0 {
		pos = "?"
	}
	panic(&LuaError{Value: StringValue(fmt.Sprintf("%s:%s: %s", src, pos, msg))})
}

func (co *Thread) errorAtFrame(f *Frame, format string, args ...any) {
	line := f.currentLine()
	pos := fmt.Sprintf("%d", line)
	if line <= 0 {
		pos = "?"
	}
	pan := &LuaError{Value: StringValue(fmt.Sprintf("%s:%s: %s", f.closure.proto.shortSrc, pos, fmt.Sprintf(format, args...))), traceItems: co.captureErrorTrace()}
	panic(pan)
}

func (co *Thread) runtimeError(format string, args ...any) {
	f := co.topFrame()
	if f == nil {
		panic(&LuaError{Value: StringValue(fmt.Sprintf(format, args...)), traceItems: co.captureErrorTrace()})
	}
	co.errorAtFrame(f, format, args...)
}

func (co *Thread) typeError(v Value, op string) {
	co.typeErrorDesc(v, op, co.pendingCallDesc)
}

func (co *Thread) typeErrorDesc(v Value, op, desc string) {
	if desc != "" {
		co.runtimeError("attempt to %s a %s value (%s)", op, co.errorTypeName(v), desc)
	}
	co.runtimeError("attempt to %s a %s value", op, co.errorTypeName(v))
}

// setCallNameFromDesc transfers a compiler-produced call description such as
// "local 'f'" or "field 'x'" into the pending debug name for the new frame.
func (co *Thread) setCallNameFromDesc(desc string) {
	if len(desc) < 4 || desc[len(desc)-1] != '\'' {
		return
	}
	i := strings.Index(desc, " '")
	if i <= 0 {
		return
	}
	what := desc[:i]
	switch what {
	case "local", "upvalue", "global", "field", "method", "metamethod":
		co.pendingName = desc[i+2 : len(desc)-1]
		co.pendingWhat = what
	}
}

func (co *Thread) typeErrorName(v Value, op, name string) {
	co.runtimeError("attempt to %s a %s value (local '%s')", op, co.errorTypeName(v), name)
}

func adjustResults(results []Value, wanted int) []Value {
	if wanted < 0 {
		return results
	}
	if len(results) >= wanted {
		return results[:wanted]
	}
	out := make([]Value, wanted)
	copy(out, results)
	return out
}

// openLibs is implemented in lib_base.go.

// Load compiles source and returns a Lua closure whose environment upvalue is
// env. If env is nil (the zero Value), the global environment is used.
func (s *State) Load(source, chunkName string, env Value) (Value, *LuaError) {
	if env.typ == TNil {
		env = TableValue(s.global)
	}
	p, err := CompileSource(source, chunkName)
	if err != nil {
		return Nil, err
	}
	up := []*Cell{s.newCell(env)}
	return ClosureValue(s.newClosure(p, up)), nil
}

func (co *Thread) pushClosureFrame(cl *Closure, args []Value, caller *Frame, wanted int, goCall bool) {
	if len(co.frames) >= 20000+co.overflowGrace {
		co.runtimeError("stack overflow")
	}
	p := cl.proto
	f := &Frame{closure: cl, caller: caller, wanted: wanted, goCall: goCall, hookPending: true, lastHookLine: -1, lastHookPC: -1, isHookCall: co.launchingHook, callName: co.pendingName, callNameWhat: co.pendingWhat, extraargs: co.pendingExtra}
	if p.numLocals <= len(f.smallLocals) {
		f.locals = f.smallLocals[:p.numLocals]
	} else {
		f.locals = make([]*Cell, p.numLocals)
	}
	co.pendingName = ""
	co.pendingWhat = ""
	co.pendingExtra = 0
	if len(args) > 999900 {
		// Lua's value stack cannot hold a full million-argument activation.
		// Keep the called frame on the stack so debug.getinfo can still name
		// the function whose parameter copy overflowed.
		co.frames = append(co.frames, f)
		co.runtimeError("stack overflow")
	}
	nparams := len(p.params)
	for i := 0; i < nparams; i++ {
		v := Nil
		if i < len(args) {
			v = args[i]
		}
		if i < len(f.smallCells) {
			c := &f.smallCells[i]
			c.v = v
			c.id = co.state.allocID()
			f.locals[i] = c
		} else {
			f.locals[i] = co.state.newCell(v)
		}
	}
	if p.isVararg {
		var extra []Value
		if len(args) > nparams {
			extra = append([]Value(nil), args[nparams:]...)
		}
		if p.varargNeedsTable {
			f.varargTable = createVarargTable(extra)
			if p.varargSlot >= 0 {
				f.locals[p.varargSlot] = co.state.newCell(TableValue(f.varargTable))
			}
		} else {
			f.hiddenVarargs = extra
			if p.varargSlot >= 0 {
				f.locals[p.varargSlot] = co.state.newCell(Nil)
			}
		}
	}
	co.frames = append(co.frames, f)
}

func createVarargTable(vals []Value) *Table {
	t := newTableHint(len(vals), 1)
	for i, v := range vals {
		t.RawSetInt(int64(i+1), v)
	}
	t.RawSetString("n", IntValue(int64(len(vals))))
	return t
}

// resolveCallable applies __call chains and inserts the called object as the
// first argument. It returns the actual function and adjusted arguments.
func (co *Thread) resolveCallable(fn Value, args []Value, desc string) (Value, []Value, int) {
	extra := 0
	// A chain may contain at most 15 __call metamethods before reaching the
	// actual function (16 inspected values including the initial object).
	for i := 0; i < 16; i++ {
		if fn.typ == TFunction {
			if extra > 0 {
				co.pendingName = "call"
				co.pendingWhat = "metamethod"
			}
			return fn, args, extra
		}
		mm := co.metamethod(fn, "__call")
		if mm.IsNil() {
			co.typeErrorDesc(fn, "call", desc)
		}
		na := make([]Value, len(args)+1)
		na[0] = fn
		copy(na[1:], args)
		args = na
		fn = mm
		extra++
	}
	co.runtimeError("'__call' chain too long; possible loop")
	return Nil, nil, 0
}

// call invokes a Lua value and runs the VM until the call returns. Errors
// propagate as panics carrying *LuaError; callers must use protectedCall (or
// another protection boundary) to catch them.
func (co *Thread) call(fn Value, args []Value) []Value {
	desc := co.pendingCallDesc
	co.pendingCallDesc = ""
	fn, args, extraArgs := co.resolveCallable(fn, args, desc)
	if cl := fn.Closure(); cl != nil {
		base := len(co.frames)
		co.pendingExtra = extraArgs
		co.pushClosureFrame(cl, args, nil, -1, true)
		co.runVM(base)
		return co.lastReturns()
	}
	if nf := fn.Native(); nf != nil {
		return co.invokeNative(nf, args)
	}
	co.typeError(fn, "call")
	return nil
}

// callMeta invokes a metamethod with debug name information.
func (co *Thread) callMeta(fn Value, args []Value, name string) []Value {
	prevName, prevWhat := co.pendingName, co.pendingWhat
	prevDesc := co.pendingCallDesc
	co.pendingName = name
	co.pendingWhat = "metamethod"
	co.pendingCallDesc = "metamethod '" + name + "'"
	defer func() {
		co.pendingName, co.pendingWhat = prevName, prevWhat
		co.pendingCallDesc = prevDesc
	}()
	return co.call(fn, args)
}

func (co *Thread) protectMeta(fn Value, args []Value, name string) ([]Value, *LuaError, bool) {
	prevName, prevWhat := co.pendingName, co.pendingWhat
	prevDesc := co.pendingCallDesc
	co.pendingName = name
	co.pendingWhat = "metamethod"
	co.pendingCallDesc = "metamethod '" + name + "'"
	defer func() {
		co.pendingName, co.pendingWhat = prevName, prevWhat
		co.pendingCallDesc = prevDesc
	}()
	rets, err, ok := co.protectCall(fn, args, Nil, false)
	if !ok && err != nil {
		err.metaFrames = append(err.metaFrames, "in metamethod '"+name+"'")
	}
	return rets, err, ok
}

// callNoYield invokes a callback through a non-yieldable C boundary.
func (co *Thread) callNoYield(fn Value, args []Value) []Value {
	co.nonYieldable++
	defer func() { co.nonYieldable-- }()
	return co.call(fn, args)
}

func (co *Thread) callNoYield1(fn Value, args []Value) Value {
	res := co.callNoYield(fn, args)
	if len(res) == 0 {
		return Nil
	}
	return res[0]
}

func (co *Thread) lastReturns() []Value {
	if co.lastResult == nil {
		return nil
	}
	return co.lastResult
}

// protectCall runs fn(args) with a protection boundary. If handler is
// non-nil, it is called with the error object before the failing frames are
// unwound, matching xpcall semantics.
func (co *Thread) protectCall(fn Value, args []Value, handler Value, hasHandler bool) (rets []Value, err *LuaError, ok bool) {
	base := len(co.frames)
	func() {
		defer func() {
			if r := recover(); r != nil {
				switch x := r.(type) {
				case *coroutineCloseSignal:
					panic(x)
				case *LuaError:
					err = x
				default:
					panic(r)
				}
				err = co.normalizeError(err)
				co.overflowGrace += 500
				if hasHandler {
					handled := false
					if handler.Closure() != nil {
						// Lua message handlers are retried with their own error
						// objects (bounded, like Lua's C-stack limit).
						retry := err
						for attempt := 0; attempt < 190; attempt++ {
							prevMeta := co.handlerErrorMeta
							co.handlerErrorMeta = retry.metaFrames
							hr, herr, hok := co.protectCall(handler, []Value{retry.Value}, Nil, false)
							co.handlerErrorMeta = prevMeta
							if hok {
								val := Nil
								if len(hr) > 0 {
									val = hr[0]
								}
								err = co.normalizeError(&LuaError{Value: val, metaFrames: retry.metaFrames})
								handled = true
								break
							}
							if herr != nil && strings.Contains(herr.Error(), "stack overflow") &&
								!strings.Contains(herr.Error(), "C stack overflow") {
								// A handler that itself exhausts the Lua stack
								// cannot be re-entered for another message-handling
								// pass; Lua reports this as an error in the handler.
								err = &LuaError{Value: StringValue("error in error handling")}
								handled = true
								break
							}
							if herr != nil && strings.Contains(herr.Error(), "assertion failed!") {
								// The handler's own recursion collapsed into an
								// assertion; report the exhausted handler stack
								// without re-running the expensive failure loop.
								err = &LuaError{Value: StringValue("C stack overflow")}
								handled = true
								break
							}
							retry = herr
						}
						if !handled {
							err = &LuaError{Value: StringValue("C stack overflow")}
						}
					} else {
						prevMeta := co.handlerErrorMeta
						co.handlerErrorMeta = err.metaFrames
						hr, _, hok := co.protectCall(handler, []Value{err.Value}, Nil, false)
						co.handlerErrorMeta = prevMeta
						if !hok {
							err = &LuaError{Value: StringValue("error in error handling")}
						} else if len(hr) > 0 {
							err = &LuaError{Value: hr[0], metaFrames: err.metaFrames}
						} else {
							err = &LuaError{Value: StringValue("<no error object>")}
						}
					}
				}
				if base == 0 && !co.isMain {
					co.closing = true
					if err != nil {
						for i := len(co.frames) - 1; i >= 0; i-- {
							err.traceItems = append(err.traceItems, debugTraceEntry{frame: co.frames[i]})
						}
					}
				}
				err = co.unwindTo(base, err)
				co.overflowGrace -= 500
				rets = nil
				ok = false
			}
		}()
		rets = co.call(fn, args)
		ok = true
		err = nil
	}()
	return
}

// unwindTo closes to-be-closed variables and removes frames above base. It
// returns the possibly replaced error object.
func (co *Thread) unwindTo(base int, err *LuaError) *LuaError {
	for len(co.frames) > base {
		f := co.frames[len(co.frames)-1]
		if len(f.tbc) > 0 {
			// An error discards the current activation before running its
			// closing methods; the caller there is the native protection
			// boundary (e.g. pcall), when there is one.
			co.frames[len(co.frames)-1] = nil
			co.frames = co.frames[:len(co.frames)-1]
			pseudo := false
			if len(co.frames) == base && len(co.nativePtrs) > 0 {
				nf := co.nativePtrs[len(co.nativePtrs)-1]
				pf := &Frame{native: nf, callName: nf.name, callNameWhat: "global"}
				co.frames = append(co.frames, pf)
				pseudo = true
			}
			var newErr Value
			var has bool
			var meta []string
			if err != nil {
				newErr, has, meta = co.closeTBCRange(f, 0, err.Value, true)
			} else {
				newErr, has, meta = co.closeTBCRange(f, 0, Nil, false)
			}
			if has {
				if err == nil {
					err = &LuaError{Value: newErr, metaFrames: meta}
				} else {
					err.Value = newErr
					err.metaFrames = append(err.metaFrames, meta...)
				}
			}
			if pseudo {
				co.frames[len(co.frames)-1] = nil
				co.frames = co.frames[:len(co.frames)-1]
			}
			continue
		}
		co.frames[len(co.frames)-1] = nil
		co.frames = co.frames[:len(co.frames)-1]
	}
	return err
}

// closeTBCRange closes entries above target. It catches errors from __close so
// all remaining variables in the range are still closed.
func (co *Thread) closeTBCRange(f *Frame, target int, errVal Value, hasErr bool) (Value, bool, []string) {
	var meta []string
	for len(f.tbc) > target {
		idx := len(f.tbc) - 1
		v := f.tbc[idx]
		f.tbc[idx] = Nil
		f.tbc = f.tbc[:idx]
		if v.IsNil() || (v.typ == TBool && !v.Bool()) {
			continue
		}
		mm := co.metamethod(v, "__close")
		if mm.IsNil() {
			msg := co.whereAtFrame(f, "attempt to call a nil value (metamethod 'close')")
			errVal = StringValue(msg)
			hasErr = true
			continue
		}
		args := []Value{v}
		if hasErr {
			args = append(args, errVal)
		}
		_, cerr, ok := co.protectMeta(mm, args, "close")
		if !ok {
			errVal = cerr.Value
			hasErr = true
			meta = append(meta, cerr.metaFrames...)
		}
	}
	return errVal, hasErr, meta
}

func (co *Thread) whereAtFrame(f *Frame, msg string) string {
	line := f.currentLine()
	if line <= 0 {
		return fmt.Sprintf("%s:?: %s", f.closure.proto.shortSrc, msg)
	}
	return fmt.Sprintf("%s:%d: %s", f.closure.proto.shortSrc, line, msg)
}

// currentLine returns the line of the top Lua frame for diagnostics.
func (co *Thread) currentLine() int {
	if f := co.topFrame(); f != nil {
		return f.currentLine()
	}
	return 0
}

func (co *Thread) chunkName() string {
	if f := co.topFrame(); f != nil {
		return f.closure.proto.shortSrc
	}
	return "?"
}

// callHook invokes the thread's debug hook. Recursive hook invocation is
// suppressed; the hook's own frame is marked so debug.getinfo can identify it.
func (co *Thread) callHook(f *Frame, event string, line int) {
	if co.hookActive || co.hook.typ != TFunction {
		return
	}
	co.hookActive = true
	defer func() { co.hookActive = false }()
	args := []Value{StringValue(event)}
	if line > 0 {
		args = append(args, IntValue(int64(line)))
	} else {
		args = append(args, Nil)
	}
	prev := co.launchingHook
	co.launchingHook = true
	defer func() { co.launchingHook = prev }()
	co.call(co.hook, args)
}

// traceback builds a Lua-style stack traceback.
func (co *Thread) traceback(msg string, level int) string {
	var b strings.Builder
	if msg != "" {
		b.WriteString(msg)
		b.WriteByte('\n')
	}
	b.WriteString("stack traceback:")
	for i := len(co.frames) - 1 - level; i >= 0; i-- {
		f := co.frames[i]
		p := f.closure.proto
		b.WriteString("\n\t")
		if p.shortSrc != "" {
			b.WriteString(p.shortSrc)
			b.WriteByte(':')
			b.WriteString(fmt.Sprintf("%d: ", f.currentLine()))
		} else {
			b.WriteString("[C]: ")
		}
		if p.lineDefined == 0 {
			b.WriteString("in main chunk")
		} else if p.name != "" {
			b.WriteString("in function '")
			b.WriteString(p.name)
			b.WriteString("'")
		} else {
			b.WriteString(fmt.Sprintf("in function <%s:%d>", p.shortSrc, p.lineDefined))
		}
	}
	return b.String()
}

// Traceback returns a Lua-style traceback (exported for embedders/CLI).
func (co *Thread) Traceback(msg string, level int) string {
	return co.traceback(msg, level)
}

// LoadFile loads a source file (or stdin when filename is empty).
func (s *State) LoadFile(filename, mode string, env Value) (Value, *LuaError) {
	envProvided := !env.IsNil()
	return s.loadFileChunk(filename, mode, env, envProvided)
}

// Call is the convenience entry point for Go callers. It catches Lua errors
// and returns them normally.
func (co *Thread) Call(fn Value, args ...Value) ([]Value, *LuaError) {
	rets, err, ok := co.protectCall(fn, args, Nil, false)
	if !ok {
		return nil, err
	}
	return rets, nil
}
