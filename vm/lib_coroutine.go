package luavm

import "strings"

const (
	coroutineEvReturn = iota
	coroutineEvError
	coroutineEvYield
	coroutineEvClosed
)

func (s *State) openCoroutine() {
	lib := NewTable()
	s.setTableFunc(lib, "create", coroutineCreate)
	s.setTableFunc(lib, "resume", coroutineResume)
	s.setTableFunc(lib, "running", coroutineRunning)
	s.setTableFunc(lib, "status", coroutineStatus)
	s.setTableFunc(lib, "wrap", coroutineWrap)
	s.setTableFunc(lib, "yield", coroutineYield)
	s.setTableFunc(lib, "isyieldable", coroutineIsYieldable)
	s.setTableFunc(lib, "close", coroutineClose)
	s.global.RawSetString("coroutine", TableValue(lib))
	s.setLoaded("coroutine", TableValue(lib))
}

func (s *State) newCoroutine(fn Value) *Thread {
	luaAllocEpoch.Add(1)
	t := &Thread{
		state:    s,
		status:   statusSuspended,
		resumeCh: make(chan resumeMsg),
		eventCh:  make(chan coroutineEvent),
		startFn:  fn,
		doneCh:   make(chan struct{}),
	}
	registerThread(t)
	go t.coroutineRun()
	return t
}

func (t *Thread) coroutineRun() {
	defer close(t.doneCh)
	first := <-t.resumeCh
	t.status = statusRunning
	if first.close {
		if t.discard {
			t.status = statusDead
			t.startFn = Nil
			return
		}
		t.closing = true
		err := t.unwindTo(0, nil)
		t.closing = false
		t.status = statusDead
		t.lastErr = err
		t.eventCh <- coroutineEvent{kind: coroutineEvClosed, err: err}
		return
	}
	var rets []Value
	var err *LuaError
	ok := false
	closed := false
	func() {
		defer func() {
			if r := recover(); r != nil {
				if _, isClose := r.(*coroutineCloseSignal); isClose {
					closed = true
					return
				}
				panic(r)
			}
		}()
		rets, err, ok = t.protectCall(t.startFn, first.vals, Nil, false)
	}()
	if closed {
		if t.discard {
			// Collecting an unreachable suspended coroutine releases its stack
			// without running __close methods, matching Lua's thread GC. No
			// waiter expects an event on eventCh.
			t.frames = nil
			t.startFn = Nil
			t.lastErr = nil
			t.lastResult = nil
			t.parent = nil
			t.closing = false
			t.status = statusDead
			return
		}
		t.closing = true
		err = t.unwindTo(0, nil)
		t.closing = false
		t.status = statusDead
		t.lastErr = err
		t.eventCh <- coroutineEvent{kind: coroutineEvClosed, err: err}
		return
	}
	t.closing = false
	t.status = statusDead
	if ok {
		t.eventCh <- coroutineEvent{kind: coroutineEvReturn, vals: rets}
	} else {
		t.lastErr = err
		t.eventCh <- coroutineEvent{kind: coroutineEvError, err: err}
	}
}

func getCoroutineArg(co *Thread, args []Value, n int) *Thread {
	v, ok := co.argAt(args, n)
	if !ok || v.typ != TThread {
		co.badArgType(n, args, "thread")
	}
	return v.Thread()
}

func (co *Thread) resumeThread(t *Thread, vals []Value) ([]Value, bool, *LuaError) {
	if t.isMain {
		return nil, false, &LuaError{Value: StringValue("cannot resume main thread")}
	}
	if t.status != statusSuspended {
		if t.status == statusDead {
			return nil, false, &LuaError{Value: StringValue("cannot resume dead coroutine")}
		}
		return nil, false, &LuaError{Value: StringValue("cannot resume non-suspended coroutine")}
	}
	depth := co.coroutineDepth + 1
	if depth > 200 {
		return nil, false, &LuaError{Value: StringValue("C stack overflow")}
	}
	parentWas := co.status
	co.status = statusNormal
	t.status = statusRunning
	t.coroutineDepth = depth
	t.resumeCh <- resumeMsg{vals: vals}
	ev := <-t.eventCh
	co.status = parentWas
	switch ev.kind {
	case coroutineEvYield:
		t.status = statusSuspended
		return ev.vals, true, nil
	case coroutineEvReturn:
		t.status = statusDead
		return ev.vals, true, nil
	case coroutineEvClosed:
		t.status = statusDead
		if ev.err != nil {
			t.lastErr = ev.err
			return nil, false, ev.err
		}
		return nil, true, nil
	default:
		t.status = statusDead
		t.lastErr = ev.err
		return nil, false, ev.err
	}
}

func coroutineCreate(co *Thread, args []Value) []Value {
	fn := co.checkFunction(args, 1)
	return []Value{ThreadValue(co.state.newCoroutine(fn))}
}

func coroutineResume(co *Thread, args []Value) []Value {
	t := getCoroutineArg(co, args, 1)
	vals, ok, err := co.resumeThread(t, args[1:])
	if !ok {
		return []Value{BoolValue(false), err.Value}
	}
	out := make([]Value, 1, len(vals)+1)
	out[0] = BoolValue(true)
	out = append(out, vals...)
	return out
}

func coroutineRunning(co *Thread, args []Value) []Value {
	return []Value{ThreadValue(co), BoolValue(co.isMain)}
}

func coroutineStatus(co *Thread, args []Value) []Value {
	t := getCoroutineArg(co, args, 1)
	if t == co {
		return []Value{StringValue("running")}
	}
	switch t.status {
	case statusDead:
		return []Value{StringValue("dead")}
	case statusSuspended:
		return []Value{StringValue("suspended")}
	case statusNormal:
		return []Value{StringValue("normal")}
	case statusRunning:
		return []Value{StringValue("normal")}
	}
	return []Value{StringValue("suspended")}
}

func coroutineYield(co *Thread, args []Value) []Value {
	if co.isMain {
		co.runtimeError("attempt to yield from outside a coroutine")
	}
	if co.nonYieldable > 0 {
		co.runtimeError("attempt to yield across a C-call boundary")
	}
	co.status = statusSuspended
	co.eventCh <- coroutineEvent{kind: coroutineEvYield, vals: args}
	msg := <-co.resumeCh
	if msg.close {
		panic(&coroutineCloseSignal{})
	}
	co.status = statusRunning
	return msg.vals
}

func coroutineIsYieldable(co *Thread, args []Value) []Value {
	t := co
	if len(args) > 0 && !args[0].IsNil() {
		t = getCoroutineArg(co, args, 1)
	}
	return []Value{BoolValue(!t.isMain && t.nonYieldable == 0)}
}

func coroutineWrap(co *Thread, args []Value) []Value {
	fn := co.checkFunction(args, 1)
	t := co.state.newCoroutine(fn)
	up := co.state.newCell(ThreadValue(t))
	wrapper := co.state.newNative("wrapped coroutine", func(co *Thread, callArgs []Value) []Value {
		th := co.state
		_ = th
		vals, ok, err := co.resumeThread(t, callArgs)
		if !ok {
			panic(err)
		}
		return vals
	}, up)
	return []Value{NativeValue(wrapper)}
}

func coroutineClose(co *Thread, args []Value) []Value {
	t := co
	if len(args) > 0 && !args[0].IsNil() {
		t = getCoroutineArg(co, args, 1)
	}
	if t == co {
		if t.isMain {
			co.runtimeError("cannot close main thread")
		}
		if t.closing {
			co.runtimeError("cannot close self")
		}
		if t.nonYieldable > 0 {
			co.runtimeError("attempt to yield across a C-call boundary")
		}
		panic(&coroutineCloseSignal{})
	}
	switch t.status {
	case statusDead:
		if t.lastErr != nil {
			e := t.lastErr
			t.lastErr = nil
			return []Value{BoolValue(false), e.Value}
		}
		return []Value{BoolValue(true)}
	case statusSuspended:
		if co.state.closeDepth >= 200 {
			panic(&LuaError{Value: StringValue("C stack overflow")})
		}
		co.state.closeDepth++
		defer func() { co.state.closeDepth-- }()
		parentWas := co.status
		co.status = statusNormal
		t.closing = true
		t.status = statusRunning
		t.resumeCh <- resumeMsg{close: true}
		ev := <-t.eventCh
		t.closing = false
		co.status = parentWas
		t.status = statusDead
		if ev.kind == coroutineEvClosed && ev.err == nil {
			return []Value{BoolValue(true)}
		}
		if ev.err != nil {
			if co.state.closeDepth > 1 && strings.Contains(ev.err.Error(), "C stack overflow") {
				// A C-stack overflow while unwinding nested coroutine.close
				// calls propagates to the outermost protected call rather
				// than being masked by an __close assertion.
				panic(ev.err)
			}
			t.lastErr = nil
			return []Value{BoolValue(false), ev.err.Value}
		}
		return []Value{BoolValue(true)}
	}
	co.runtimeError("cannot close a normal coroutine")
	return nil
}
