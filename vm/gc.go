package luavm

import (
	"fmt"
	"io"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"weak"
)

// luaAllocEpoch is bumped whenever a Lua-visible heap object is created. It
// lets collectgarbage("count") keep stable values across allocation-free Lua
// calls despite Go runtime bookkeeping noise.
var luaAllocEpoch atomic.Uint64
var finalizerGeneration atomic.Uint64

var (
	weakTablesMu  sync.Mutex
	weakTables    []weak.Pointer[Table]
	weakThreadsMu sync.Mutex
	weakThreads   []weak.Pointer[Thread]
)

func registerThread(t *Thread) {
	weakThreadsMu.Lock()
	weakThreads = append(weakThreads, weak.Make(t))
	weakThreadsMu.Unlock()
}

func registerWeakTable(t *Table) {
	weakTablesMu.Lock()
	weakTables = append(weakTables, weak.Make(t))
	weakTablesMu.Unlock()
}

// precleanWeakForFinalizer mimics Lua's clearing of weak values before running
// a finalizer: values reachable from the finalizable object are removed from
// weak-value tables, while weak-key entries for the object itself are removed
// (but weak-key entries for other live objects are retained).
func precleanWeakForFinalizer(v Value) {
	reach := make(map[any]bool)
	var walk func(x Value)
	walk = func(x Value) {
		if !collectableValue(x) || x.ptr == nil || reach[x.ptr] {
			return
		}
		reach[x.ptr] = true
		switch x.typ {
		case TTable:
			t := x.Table()
			for i := range t.entries {
				e := &t.entries[i]
				if !e.alive {
					continue
				}
				if k, ok := entryKey(e); ok {
					walk(k)
				}
				if val, ok := entryValue(e); ok {
					walk(val)
				}
			}
		case TFunction:
			if c := x.Closure(); c != nil {
				for _, cell := range c.upvals {
					walk(cell.v)
				}
			} else if n := x.Native(); n != nil {
				for _, cell := range n.upvals {
					walk(cell.v)
				}
			}
		case TUserData:
			for _, uv := range x.UserData().uservalues {
				walk(uv)
			}
		}
	}
	walk(v)
	weakTablesMu.Lock()
	list := append([]weak.Pointer[Table](nil), weakTables...)
	weakTablesMu.Unlock()
	for _, wp := range list {
		t := wp.Value()
		if t == nil || !(t.weakKeys || t.weakValues) {
			continue
		}
		for i := range t.entries {
			e := &t.entries[i]
			if !e.alive {
				continue
			}
			remove := false
			if t.weakKeys && e.weakKey != nil {
				if k, ok := entryKey(e); ok && k.ptr == v.ptr {
					remove = true
				}
			}
			if !remove && t.weakValues && e.weakVal != nil {
				if val, ok := entryValue(e); ok && collectableValue(val) && reach[val.ptr] {
					remove = true
				}
			}
			if remove {
				t.markDead(i)
			}
		}
	}
}

// canonicalShortString interns strings up to Lua's short-string limit (40
// bytes). This gives short strings stable identity for %p and mirrors Lua's
// global short-string table.
func (s *State) canonicalShortString(str string) string {
	if len(str) > 40 {
		return str
	}
	if existing, ok := s.shortStrings[str]; ok {
		return existing
	}
	s.shortStrings[str] = str
	return str
}

// armFinalizer registers a Go runtime finalizer for objects whose metatable
// has a __gc field. The finalizer itself only enqueues the object; Lua code is
// always executed at a safe point on the owning VM thread.
func (s *State) armFinalizer(v Value) {
	switch v.typ {
	case TTable:
		t := v.Table()
		if t == nil || t.meta == nil || t.meta.RawGetString("__gc").IsNil() {
			return
		}
		runtime.SetFinalizer(t, func(x *Table) {
			s.enqueueFinalizer(TableValue(x))
		})
		finalizerGeneration.Add(1)
	case TUserData:
		u := v.UserData()
		if u == nil || u.meta == nil || u.meta.RawGetString("__gc").IsNil() {
			return
		}
		runtime.SetFinalizer(u, func(x *UserData) {
			s.enqueueFinalizer(UserDataValue(x))
		})
		finalizerGeneration.Add(1)
	}
}

func (s *State) enqueueFinalizer(v Value) {
	s.finalizerMu.Lock()
	s.finalizerQueue = append(s.finalizerQueue, v)
	s.finalizerMu.Unlock()
}

func (s *State) finalizerPending() bool {
	s.finalizerMu.Lock()
	n := len(s.finalizerQueue)
	s.finalizerMu.Unlock()
	return n > 0
}

func (s *State) popFinalizer() (Value, bool) {
	s.finalizerMu.Lock()
	defer s.finalizerMu.Unlock()
	if len(s.finalizerQueue) == 0 {
		return Nil, false
	}
	v := s.finalizerQueue[0]
	s.finalizerQueue[0] = Nil // do not retain a reference in the backing array
	s.finalizerQueue = s.finalizerQueue[1:]
	return v, true
}

// runFinalizers runs queued __gc metamethods. It is reentrancy-safe: a
// finalizer calling collectgarbage does not recursively run other finalizers.
func (co *Thread) runFinalizers() {
	s := co.state
	if s.finalizerRunning {
		return
	}
	s.finalizerRunning = true
	defer func() { s.finalizerRunning = false }()
	for {
		v, ok := s.popFinalizer()
		if !ok {
			return
		}
		mm := co.metamethod(v, "__gc")
		if mm.IsNil() {
			clearRuntimeFinalizer(v)
			continue
		}
		precleanWeakForFinalizer(v)
		_, err, ok := co.protectMeta(mm, []Value{v}, "__gc")
		if !ok && s.warnings {
			msg := ""
			if err != nil {
				msg = err.Error()
			}
			io.WriteString(s.stderr, fmt.Sprintf("Lua warning: error in __gc metamethod (%s)\n", msg))
		}
		clearRuntimeFinalizer(v)
	}
}

func clearRuntimeFinalizer(v Value) {
	switch v.typ {
	case TTable:
		if t := v.Table(); t != nil {
			runtime.SetFinalizer(t, nil)
		}
	case TUserData:
		if u := v.UserData(); u != nil {
			runtime.SetFinalizer(u, nil)
		}
	}
}

// gcCollect performs an explicit collection. Go finalizers run on their own
// goroutine, so give them a brief opportunity to enqueue objects before
// running the Lua-level finalizers on this thread.
func (co *Thread) gcCollect() {
	if co.state.finalizerRunning {
		return
	}
	co.state.memValid = false
	co.state.memCollected = true
	gen := finalizerGeneration.Load()
	if gen == co.state.finalizerSeen && !co.state.finalizerPending() {
		// Most explicit collections (including load readers that call
		// collectgarbage repeatedly) introduce no new finalizable objects.
		// Probe once for an already-unreachable finalizer, then skip the
		// expensive finalizer handshake.
		runtime.GC()
		runtime.Gosched()
		time.Sleep(time.Millisecond)
		if !co.state.finalizerPending() {
			co.prepareEphemerons()
			runtime.GC()
			runtime.Gosched()
			time.Sleep(time.Millisecond)
			co.state.memStopValid = false
			return
		}
	}
	co.state.finalizerSeen = gen
	// Let Go identify unreachable finalizable objects first. Objects queued
	// for finalization remain part of the Lua live graph until their __gc
	// runs, so they must be roots for weak-key/ephemeron marking.
	for i := 0; i < 3; i++ {
		runtime.GC()
		runtime.Gosched()
		time.Sleep(time.Millisecond)
	}
	co.prepareEphemerons()
	for i := 0; i < 3; i++ {
		runtime.GC()
		runtime.Gosched()
		time.Sleep(time.Millisecond)
		co.runFinalizers()
	}
	co.state.memStopValid = false
}

// ephemeronMarker computes Lua-object reachability without letting the value
// of an entry in a weak-key table keep that entry's own key alive. Ordinary
// Go weak pointers cannot express this conditional liveness, so the marker
// starts from Lua roots and propagates a key's value only after the key is
// marked. Values of unmarked weak keys are then removed from the table.
type ephemeronMarker struct {
	marked map[any]bool
}

func (m *ephemeronMarker) markCell(c *Cell) {
	if c == nil || m.marked[c] {
		return
	}
	m.marked[c] = true
	m.markValue(c.v)
}

func (m *ephemeronMarker) markValue(v Value) {
	switch v.typ {
	case TTable:
		m.markTable(v.Table())
	case TFunction:
		if c := v.Closure(); c != nil {
			if m.marked[c] {
				return
			}
			m.marked[c] = true
			for _, cell := range c.upvals {
				m.markCell(cell)
			}
		} else if n := v.Native(); n != nil {
			if m.marked[n] {
				return
			}
			m.marked[n] = true
			for _, cell := range n.upvals {
				m.markCell(cell)
			}
		}
	case TUserData:
		u := v.UserData()
		if u == nil || m.marked[u] {
			return
		}
		m.marked[u] = true
		m.markTable(u.meta)
		for _, uv := range u.uservalues {
			m.markValue(uv)
		}
	case TThread:
		m.markThread(v.Thread())
	}
}

func (m *ephemeronMarker) markTable(t *Table) {
	if t == nil || m.marked[t] {
		return
	}
	m.marked[t] = true
	m.markTable(t.meta)
	if t.weakKeys && t.weakValues {
		return
	}
	for i := range t.entries {
		e := &t.entries[i]
		if !e.alive {
			continue
		}
		k, ok := entryKey(e)
		if !ok {
			// A dead weak key does not keep its value alive.
			continue
		}
		keyWeak := t.weakKeys && ok && collectableValue(k)
		if !t.weakKeys && ok {
			m.markValue(k)
		}
		if t.weakValues || keyWeak {
			continue
		}
		if v, ok := entryValue(e); ok {
			m.markValue(v)
		}
	}
}

func (m *ephemeronMarker) markFrame(f *Frame) {
	if f == nil || m.marked[f] {
		return
	}
	m.marked[f] = true
	if f.closure != nil {
		m.markValue(ClosureValue(f.closure))
	}
	if f.native != nil {
		m.markValue(NativeValue(f.native))
	}
	for _, cell := range f.locals {
		m.markCell(cell)
	}
	for _, v := range f.stack {
		m.markValue(v)
	}
	for _, v := range f.tbc {
		m.markValue(v)
	}
	for _, v := range f.hiddenVarargs {
		m.markValue(v)
	}
	if f.varargTable != nil {
		m.markTable(f.varargTable)
	}
	m.markFrame(f.caller)
}

func (m *ephemeronMarker) markThread(t *Thread) {
	if t == nil || m.marked[t] {
		return
	}
	m.marked[t] = true
	m.markValue(t.startFn)
	for _, v := range t.lastResult {
		m.markValue(v)
	}
	m.markValue(t.hook)
	if t.lastErr != nil {
		m.markValue(t.lastErr.Value)
	}
	m.markThread(t.parent)
	for _, f := range t.frames {
		m.markFrame(f)
	}
}

// prepareEphemerons applies Lua's weak-key/ephemeron rule before Go runs a
// collection. It is deliberately driven from Lua roots rather than Go's
// complex graph, because the Go graph must treat the conditional entry values
// as roots and therefore cannot observe their dead cycles.
func (co *Thread) prepareEphemerons() {
	s := co.state
	m := &ephemeronMarker{marked: make(map[any]bool)}
	m.markTable(s.global)
	m.markTable(s.registry)
	m.markTable(s.loaded)
	for _, t := range s.typeMetas {
		m.markTable(t)
	}
	m.markThread(s.main)
	m.markThread(co)
	s.finalizerMu.Lock()
	for _, v := range s.finalizerQueue {
		m.markValue(v)
	}
	s.finalizerMu.Unlock()
	for _, data := range s.libData {
		switch x := data.(type) {
		case Value:
			m.markValue(x)
		case *Table:
			m.markTable(x)
		case *Thread:
			m.markThread(x)
		}
	}

	weakTablesMu.Lock()
	list := append([]weak.Pointer[Table](nil), weakTables...)
	weakTablesMu.Unlock()

	// Propagate ephemeron values to a fixed point. Marking one value can mark
	// more keys through references contained in that value.
	for {
		changed := false
		for _, wp := range list {
			t := wp.Value()
			if t == nil || !t.weakKeys || t.weakValues {
				continue
			}
			for i := range t.entries {
				e := &t.entries[i]
				if !e.alive {
					continue
				}
				k, ok := entryKey(e)
				if !ok || !collectableValue(k) || !m.marked[k.ptr] {
					continue
				}
				v, ok := entryValue(e)
				if !ok || !collectableValue(v) || m.marked[v.ptr] {
					continue
				}
				m.markValue(v)
				changed = true
			}
		}
		if !changed {
			break
		}
	}
	m.discardUnreachableThreads()

	// Drop entries whose keys are not reachable, and make values of remaining
	// entries strong again. Any value that was only kept by a dead key can
	// now be collected together with its key.
	for _, wp := range list {
		t := wp.Value()
		if t == nil || !t.weakKeys || t.weakValues {
			continue
		}
		for i := range t.entries {
			e := &t.entries[i]
			if !e.alive {
				continue
			}
			k, ok := entryKey(e)
			if !ok {
				t.markDead(i)
				continue
			}
			if collectableValue(k) && !m.marked[k.ptr] {
				t.markDead(i)
				continue
			}
			if e.weakVal != nil {
				v := e.weakVal.Value()
				if v.IsNil() {
					t.markDead(i)
				} else {
					e.value = v
					e.weakVal = nil
				}
			}
		}
	}
}

// discardUnreachableThreads releases suspended coroutine stacks that have no
// Lua reference. Each coroutine is backed by a blocked Go goroutine, which
// would otherwise keep the thread and its cycles (including finalizable
// tables) alive forever.
func (m *ephemeronMarker) discardUnreachableThreads() {
	weakThreadsMu.Lock()
	list := append([]weak.Pointer[Thread](nil), weakThreads...)
	weakThreadsMu.Unlock()
	for _, wp := range list {
		t := wp.Value()
		if t == nil || t.isMain || m.marked[t] || t.status != statusSuspended {
			continue
		}
		t.discard = true
		t.resumeCh <- resumeMsg{close: true}
		<-t.doneCh
	}
}

// pollFinalizers is called from the VM at safe points.
func (co *Thread) pollFinalizers() {
	if co.hookActive || co.state.finalizerRunning || co.state.gcStopped {
		return
	}
	if co.state.finalizerPending() {
		co.prepareEphemerons()
		co.runFinalizers()
	}
}
