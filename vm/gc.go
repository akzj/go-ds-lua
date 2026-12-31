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

// luaAllocDebt counts allocations (including string concatenations) to drive
// periodic weak-table sweeps without relying on Go GC timing.
var luaAllocDebt atomic.Int64

// weakActive is set while at least one reachable weak table exists.
var weakActive atomic.Bool

const (
	minWeakSweepDebt = 8192
	maxWeakSweepDebt = 131072
)

func noteAlloc() {
	luaAllocDebt.Add(1)
}

var (
	weakThreadsMu sync.Mutex
	weakThreads   []weak.Pointer[Thread]
)

func registerThread(t *Thread) {
	weakThreadsMu.Lock()
	weakThreads = append(weakThreads, weak.Make(t))
	weakThreadsMu.Unlock()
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
		if t.finalizerArmed {
			return
		}
		t.finalizerArmed = true
		s.finalizerTables = append(s.finalizerTables, weak.Make(t))
		runtime.SetFinalizer(t, func(x *Table) {
			s.enqueueFinalizer(TableValue(x))
		})
		finalizerGeneration.Add(1)
	case TUserData:
		u := v.UserData()
		if u == nil || u.meta == nil || u.meta.RawGetString("__gc").IsNil() {
			return
		}
		if u.finalizerArmed {
			return
		}
		u.finalizerArmed = true
		s.finalizerUsers = append(s.finalizerUsers, weak.Make(u))
		runtime.SetFinalizer(u, func(x *UserData) {
			s.enqueueFinalizer(UserDataValue(x))
		})
		finalizerGeneration.Add(1)
	}
}

func (s *State) enqueueFinalizer(v Value) {
	s.finalizerMu.Lock()
	s.finalizerQueue = append(s.finalizerQueue, v)
	s.finalizerQueued.Store(true)
	s.finalizerMu.Unlock()
}

func (s *State) finalizerPending() bool {
	return s.finalizerQueued.Load()
}

func (s *State) popFinalizer() (Value, bool) {
	s.finalizerMu.Lock()
	defer s.finalizerMu.Unlock()
	if len(s.finalizerQueue) == 0 {
		s.finalizerQueued.Store(false)
		return Nil, false
	}
	v := s.finalizerQueue[0]
	s.finalizerQueue[0] = Nil // do not retain a reference in the backing array
	s.finalizerQueue = s.finalizerQueue[1:]
	if len(s.finalizerQueue) == 0 {
		s.finalizerQueued.Store(false)
	}
	return v, true
}

// scanUnreachableFinalizers reports whether any object with an armed Go
// finalizer is unreachable from Lua roots, and prunes dead/finished entries
// from the weak tracking lists.
func (s *State) scanUnreachableFinalizers(m *ephemeronMarker) bool {
	if len(s.finalizerTables) == 0 && len(s.finalizerUsers) == 0 {
		return false
	}
	unreachable := false
	if len(s.finalizerTables) > 0 {
		kept := s.finalizerTables[:0]
		for _, wp := range s.finalizerTables {
			t := wp.Value()
			if t == nil || !t.finalizerArmed {
				continue
			}
			kept = append(kept, wp)
			if !m.marked[t] {
				unreachable = true
			}
		}
		s.finalizerTables = kept
	}
	if len(s.finalizerUsers) > 0 {
		kept := s.finalizerUsers[:0]
		for _, wp := range s.finalizerUsers {
			u := wp.Value()
			if u == nil || !u.finalizerArmed {
				continue
			}
			kept = append(kept, wp)
			if !m.marked[u] {
				unreachable = true
			}
		}
		s.finalizerUsers = kept
	}
	return unreachable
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
		co.precleanWeakForFinalizer(v)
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
			t.finalizerArmed = false
		}
	case TUserData:
		if u := v.UserData(); u != nil {
			runtime.SetFinalizer(u, nil)
			u.finalizerArmed = false
		}
	}
}

// maybeWeakSweep is called from the VM at periodic safe points. It triggers a
// Lua-aware weak-table sweep once enough allocations have accumulated, so
// loops that wait for weak entries to disappear no longer depend on when Go's
// collector happens to run.
func (co *Thread) maybeWeakSweep() {
	s := co.state
	if s.gcStopped || s.finalizerRunning {
		return
	}
	debt := luaAllocDebt.Load()
	if debt-s.gcDebtSeen < s.gcDebtLimit {
		return
	}
	s.gcDebtSeen = debt
	if !weakActive.Load() {
		return
	}
	n := co.sweepLuaWeak(false)
	limit := int64(n) * 4
	if limit < minWeakSweepDebt {
		limit = minWeakSweepDebt
	}
	if limit > maxWeakSweepDebt {
		limit = maxWeakSweepDebt
	}
	s.gcDebtLimit = limit
}

// gcCollect performs an explicit collection. It first clears weak entries that
// are unreachable from Lua roots, then lets Go collect the now-unreferenced
// objects and queue finalizers, and finally runs the queued Lua finalizers.
func (co *Thread) gcCollect() {
	s := co.state
	if s.finalizerRunning {
		return
	}
	s.gcStepBudget = 0
	s.memValid = false
	s.memCollected = true
	co.sweepLuaWeak(true)
	gen := finalizerGeneration.Load()
	if gen == s.finalizerSeen && !s.finalizerPending() {
		if !s.lastSweepFinalizable {
			runtime.GC()
			co.sweepLuaWeak(true)
			runtime.GC()
			s.memStopValid = false
			s.gcDebtSeen = luaAllocDebt.Load()
			return
		}
		runtime.GC()
		runtime.Gosched()
		time.Sleep(time.Millisecond)
		if !s.finalizerPending() {
			co.sweepLuaWeak(true)
			runtime.GC()
			runtime.Gosched()
			time.Sleep(time.Millisecond)
			s.memStopValid = false
			s.gcDebtSeen = luaAllocDebt.Load()
			return
		}
	}
	s.finalizerSeen = gen
	for i := 0; i < 3; i++ {
		runtime.GC()
		runtime.Gosched()
		time.Sleep(time.Millisecond)
	}
	co.sweepLuaWeak(true)
	for i := 0; i < 3; i++ {
		co.runFinalizers()
		runtime.GC()
		runtime.Gosched()
		time.Sleep(time.Millisecond)
	}
	co.sweepLuaWeak(true)
	s.memStopValid = false
	s.gcDebtSeen = luaAllocDebt.Load()
}

// gcCycleWork controls how many units of step size make up one synthetic GC
// cycle. Lua runs incremental steps that advance through mark/sweep phases;
// this VM's collection is a full Lua-aware sweep, so we model the phases with
// a work budget. A larger step advances more per call, so a cycle completes in
// fewer calls, matching Lua's observable "step size" behavior.
const gcCycleWork = int64(100)

// gcStep performs one collectgarbage("step", siz) call and reports whether it
// completed a collection cycle. A zero or negative size performs one basic
// step, while a negative size is treated like Lua's cast to size_t (large).
func (co *Thread) gcStep(siz int64) bool {
	s := co.state
	// Every basic step performs some Lua-visible collection work. Clearing
	// weak entries here matches incremental marking and keeps generational
	// style tests (which expect each step to process young weak values) happy.
	co.sweepLuaWeak(false)
	work := siz
	if work < 0 {
		work = gcCycleWork
	} else if work == 0 {
		stepSize, ok := s.gcParams["stepsize"]
		if !ok {
			stepSize = 13
		}
		if stepSize <= 0 {
			work = gcCycleWork
		} else {
			work = stepSize
		}
	}
	if s.gcStepBudget <= 0 {
		s.gcStepBudget = gcCycleWork
	}
	if work >= s.gcStepBudget {
		s.gcStepBudget = 0
		co.gcCollect()
		return true
	}
	s.gcStepBudget -= work
	return false
}

// ephemeronMarker computes Lua-object reachability without letting the value
// of an entry in a weak-key table keep that entry's own key alive. It starts
// from Lua roots, propagates a key's value only after the key is marked, and
// then clears weak entries whose weak side is unreachable.
type ephemeronMarker struct {
	marked     map[any]bool
	weakTables []*Table
	allTables  []*Table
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
	m.allTables = append(m.allTables, t)
	m.markTable(t.meta)
	if t.weakKeys || t.weakValues {
		m.weakTables = append(m.weakTables, t)
	}
	if t.weakKeys && t.weakValues {
		// Neither keys nor values are strong in this table.
		return
	}
	for i := range t.entries {
		e := &t.entries[i]
		if !e.alive {
			continue
		}
		k := keyToLuaValue(e.key)
		if !t.weakKeys {
			m.markValue(k)
		}
		// Weak values are never marked from this table. Values of weak-key
		// tables are marked later via the ephemeron fixed point, except when
		// the key is not collectable (then it can never be removed).
		if t.weakValues || (t.weakKeys && collectableValue(k)) {
			continue
		}
		m.markValue(e.value)
	}
	if !t.weakValues {
		for _, v := range t.array {
			if !v.IsNil() {
				m.markValue(v)
			}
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
	for _, v := range f.transferVals {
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
	for _, nf := range t.nativePtrs {
		if nf != nil {
			m.markValue(NativeValue(nf))
		}
	}
	m.markThread(t.parent)
	for _, f := range t.frames {
		m.markFrame(f)
	}
}

// resolveEphemerons propagates values of weak-key tables to a fixed point:
// once a key is known to be reachable, its value becomes reachable too.
func (m *ephemeronMarker) resolveEphemerons() {
	for changed := true; changed; {
		changed = false
		for idx := 0; idx < len(m.weakTables); idx++ {
			t := m.weakTables[idx]
			if !t.weakKeys || t.weakValues {
				continue
			}
			for i := range t.entries {
				e := &t.entries[i]
				if !e.alive {
					continue
				}
				k := keyToLuaValue(e.key)
				if !collectableValue(k) || !m.marked[k.ptr] {
					continue
				}
				v := e.value
				if !collectableValue(v) || m.marked[v.ptr] {
					continue
				}
				m.markValue(v)
				changed = true
			}
		}
	}
}

// cleanWeakTables drops entries whose weak side is not reachable.
func (m *ephemeronMarker) cleanWeakTables() {
	for _, t := range m.weakTables {
		if !t.weakKeys && !t.weakValues {
			continue
		}
		for i := range t.entries {
			e := &t.entries[i]
			if !e.alive {
				continue
			}
			if t.weakKeys {
				k := keyToLuaValue(e.key)
				if collectableValue(k) && !m.marked[k.ptr] {
					t.markDead(i)
					continue
				}
			}
			if t.weakValues {
				v := e.value
				if collectableValue(v) && !m.marked[v.ptr] {
					t.markDead(i)
					continue
				}
			}
		}
		if t.weakValues {
			for pos := range t.array {
				v := t.array[pos]
				if !v.IsNil() && collectableValue(v) && !m.marked[v.ptr] {
					t.markArrayDead(pos)
				}
			}
		}
	}
}

// purgeTombstones removes stale index entries pointing at dead table slots.
// RawSet keeps tombstones in the index so traversal with next() remains valid
// while a table is being cleared; an explicit collection can then release the
// deleted keys and values for Go's collector.
func (m *ephemeronMarker) purgeTombstones() {
	for _, t := range m.allTables {
		if t == nil {
			continue
		}
		if t.index != nil {
			for k, i := range t.index {
				if i < 0 || i >= len(t.entries) || !t.entries[i].alive {
					delete(t.index, k)
				}
			}
		}
		if t.live == 0 {
			t.entries = nil
			t.array = nil
			t.index = nil
			t.maxInt = 0
		}
	}
}

// buildRootMarker creates a marker seeded from all Lua roots, including active
// coroutine threads and any pending finalizable objects.
func (co *Thread) buildRootMarker(extra ...Value) *ephemeronMarker {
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
	weakThreadsMu.Lock()
	threads := append([]weak.Pointer[Thread](nil), weakThreads...)
	weakThreadsMu.Unlock()
	for _, wp := range threads {
		t := wp.Value()
		if t != nil && (t.status == statusRunning || t.status == statusNormal) {
			m.markThread(t)
		}
	}
	s.finalizerMu.Lock()
	queue := append([]Value(nil), s.finalizerQueue...)
	s.finalizerMu.Unlock()
	for _, v := range queue {
		m.markValue(v)
	}
	for _, data := range s.libData {
		switch x := data.(type) {
		case Value:
			m.markValue(x)
		case *Table:
			m.markTable(x)
		case *Thread:
			m.markThread(x)
		case *NativeFunction:
			m.markValue(NativeValue(x))
		case *Closure:
			m.markValue(ClosureValue(x))
		case *UserData:
			m.markValue(UserDataValue(x))
		}
	}
	for _, v := range extra {
		m.markValue(v)
	}
	return m
}

// sweepLuaWeak performs a Lua-aware weak-table sweep and returns an estimate of
// the number of reachable Lua objects.
func (co *Thread) sweepLuaWeak(discardThreads bool) int {
	m := co.buildRootMarker()
	m.resolveEphemerons()
	m.cleanWeakTables()
	if discardThreads {
		m.purgeTombstones()
		m.discardUnreachableThreads()
	}
	co.state.lastSweepFinalizable = co.state.scanUnreachableFinalizers(m)
	weakActive.Store(len(m.weakTables) > 0)
	return len(m.marked)
}

// precleanWeakForFinalizer mimics Lua's clearing of weak values before running
// a finalizer: values reachable from the finalizable object are removed from
// weak-value tables, while weak-key entries for the object itself are removed
// (but weak-key entries for other live objects are retained).
func (co *Thread) precleanWeakForFinalizer(v Value) {
	m := co.buildRootMarker(v)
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
				walk(keyToLuaValue(e.key))
				walk(e.value)
			}
			for _, val := range t.array {
				walk(val)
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
	for _, t := range m.weakTables {
		for i := range t.entries {
			e := &t.entries[i]
			if !e.alive {
				continue
			}
			remove := false
			if t.weakKeys {
				k := keyToLuaValue(e.key)
				if collectableValue(k) && k.ptr == v.ptr {
					remove = true
				}
			}
			if !remove && t.weakValues {
				val := e.value
				if collectableValue(val) && reach[val.ptr] {
					remove = true
				}
			}
			if remove {
				t.markDead(i)
			}
			if t.weakValues {
				for pos := range t.array {
					val := t.array[pos]
					if !val.IsNil() && collectableValue(val) && reach[val.ptr] {
						t.markArrayDead(pos)
					}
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
	old := weakThreads
	kept := make([]weak.Pointer[Thread], 0, len(old))
	var toDiscard []*Thread
	for _, wp := range old {
		t := wp.Value()
		if t == nil || t.status == statusDead {
			continue
		}
		kept = append(kept, wp)
		if t.isMain || m.marked[t] || t.status != statusSuspended {
			continue
		}
		toDiscard = append(toDiscard, t)
	}
	weakThreads = kept
	weakThreadsMu.Unlock()
	for _, t := range toDiscard {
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
		co.runFinalizers()
	}
}
