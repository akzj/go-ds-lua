package luavm

import (
	"math"
	"strings"
	"weak"
)

type keyKind uint8

const (
	keyInt keyKind = iota
	keyFloat
	keyString
	keyBool
	keyPtr
)

type tableKey struct {
	kind keyKind
	num  uint64
	str  string
	ptr  any
}

type weakKind uint8

const (
	weakTable weakKind = iota
	weakClosure
	weakNative
	weakUserData
	weakThread
)

// weakRef holds exactly one weak reference. It never retains its target.
type weakRef struct {
	kind     weakKind
	table    weak.Pointer[Table]
	closure  weak.Pointer[Closure]
	native   weak.Pointer[NativeFunction]
	userdata weak.Pointer[UserData]
	thread   weak.Pointer[Thread]
}

func collectableValue(v Value) bool {
	switch v.typ {
	case TTable, TFunction, TUserData, TThread:
		return true
	}
	return false
}

func makeWeakRef(v Value) *weakRef {
	if !collectableValue(v) {
		return nil
	}
	w := &weakRef{}
	switch v.typ {
	case TTable:
		w.kind = weakTable
		w.table = weak.Make(v.Table())
	case TFunction:
		if c := v.Closure(); c != nil {
			w.kind = weakClosure
			w.closure = weak.Make(c)
		} else if n := v.Native(); n != nil {
			w.kind = weakNative
			w.native = weak.Make(n)
		}
	case TUserData:
		w.kind = weakUserData
		w.userdata = weak.Make(v.UserData())
	case TThread:
		w.kind = weakThread
		w.thread = weak.Make(v.Thread())
	}
	return w
}

func (w *weakRef) Value() Value {
	if w == nil {
		return Nil
	}
	switch w.kind {
	case weakTable:
		if p := w.table.Value(); p != nil {
			return TableValue(p)
		}
	case weakClosure:
		if p := w.closure.Value(); p != nil {
			return ClosureValue(p)
		}
	case weakNative:
		if p := w.native.Value(); p != nil {
			return NativeValue(p)
		}
	case weakUserData:
		if p := w.userdata.Value(); p != nil {
			return UserDataValue(p)
		}
	case weakThread:
		if p := w.thread.Value(); p != nil {
			return ThreadValue(p)
		}
	}
	return Nil
}

type tableEntry struct {
	key     tableKey // strong key (always for non-weak-key tables)
	weakKey *weakRef // used when the key is a collectable value and keys are weak
	value   Value    // strong value
	weakVal *weakRef // used when the value is collectable and values are weak
	alive   bool
}

// Table is a Lua table. It preserves insertion order for deterministic next()
// traversal, including tombstones so that clearing fields during traversal is
// well-defined. Weak tables use Go's standard-library weak pointers.
type Table struct {
	entries    []tableEntry
	index      map[tableKey]int
	live       int
	maxInt     int64
	meta       *Table
	weakKeys   bool
	weakValues bool
}

// NewTable creates an empty Lua table.
func NewTable() *Table {
	luaAllocEpoch.Add(1)
	return &Table{}
}

func newTableHint(narr, nrec int) *Table {
	luaAllocEpoch.Add(1)
	t := &Table{}
	if narr+nrec > 0 {
		t.entries = make([]tableEntry, 0, narr+nrec)
	}
	return t
}

func keyForValue(v Value) (tableKey, bool) {
	switch v.typ {
	case TNil:
		return tableKey{}, false
	case TBool:
		return tableKey{kind: keyBool, num: v.num}, true
	case TInt:
		return tableKey{kind: keyInt, num: v.num}, true
	case TFloat:
		f := v.Float()
		if math.IsNaN(f) {
			return tableKey{}, false
		}
		if f == 0 {
			return tableKey{kind: keyInt, num: 0}, true
		}
		if i, ok := FloatToInteger(f); ok {
			return tableKey{kind: keyInt, num: uint64(i)}, true
		}
		return tableKey{kind: keyFloat, num: v.num}, true
	case TString:
		return tableKey{kind: keyString, str: v.str}, true
	case TTable, TFunction, TUserData, TThread, TLightUserData:
		return tableKey{kind: keyPtr, ptr: v.ptr}, true
	}
	return tableKey{}, false
}

func (t *Table) keyForSet(k Value) tableKey {
	key, ok := keyForValue(k)
	if !ok {
		if k.typ == TFloat && math.IsNaN(k.Float()) {
			panicError("table index is NaN")
		}
		panicError("table index is nil")
	}
	return key
}

func (t *Table) find(key tableKey) int {
	if t == nil {
		return -1
	}
	if t.index != nil {
		if i, ok := t.index[key]; ok {
			return i
		}
		return -1
	}
	for i := range t.entries {
		e := &t.entries[i]
		if !e.alive {
			continue
		}
		if e.key == key {
			return i
		}
	}
	return -1
}

const tableIndexThreshold = 8

// buildIndex creates the strong-key lookup map. Small tables stay index-free
// so their Go representation remains close to Lua's small-table overhead.
func (t *Table) buildIndex() {
	if t.index != nil {
		return
	}
	t.index = make(map[tableKey]int, len(t.entries))
	for i := range t.entries {
		e := &t.entries[i]
		if !e.alive {
			continue
		}
		t.index[e.key] = i
	}
}

func keyToLuaValue(k tableKey) Value {
	switch k.kind {
	case keyInt:
		return IntValue(int64(k.num))
	case keyFloat:
		return Value{typ: TFloat, num: k.num}
	case keyString:
		return StringValue(k.str)
	case keyBool:
		return Value{typ: TBool, num: k.num}
	case keyPtr:
		switch x := k.ptr.(type) {
		case *Table:
			return TableValue(x)
		case *Closure:
			return ClosureValue(x)
		case *NativeFunction:
			return NativeValue(x)
		case *UserData:
			return UserDataValue(x)
		case *Thread:
			return ThreadValue(x)
		default:
			return LightUserDataValue(x)
		}
	}
	return Nil
}

func entryKey(e *tableEntry) (Value, bool) {
	if e.weakKey != nil {
		v := e.weakKey.Value()
		if v.IsNil() {
			return Nil, false
		}
		return v, true
	}
	return keyToLuaValue(e.key), true
}

func entryValue(e *tableEntry) (Value, bool) {
	if e.weakVal != nil {
		v := e.weakVal.Value()
		if v.IsNil() {
			return Nil, false
		}
		return v, true
	}
	return e.value, true
}

func (t *Table) setEntryValue(e *tableEntry, v Value) {
	if v.IsNil() {
		e.value = Nil
		e.weakVal = nil
		return
	}
	if t.weakValues && collectableValue(v) {
		e.value = Nil
		e.weakVal = makeWeakRef(v)
	} else {
		e.value = v
		e.weakVal = nil
	}
}

func (t *Table) markDead(i int) {
	e := &t.entries[i]
	if e.alive {
		e.alive = false
		e.key = tableKey{}
		e.weakKey = nil
		e.value = Nil
		e.weakVal = nil
		t.live--
	}
}

func (t *Table) noteKey(k Value) {
	nk, ok := keyForValue(k)
	if ok && nk.kind == keyInt {
		if int64(nk.num) > t.maxInt {
			t.maxInt = int64(nk.num)
		}
	}
}

// RawGet returns t[key] without metamethods.
func (t *Table) RawGet(key Value) Value {
	if t == nil {
		return Nil
	}
	k, ok := keyForValue(key)
	if !ok {
		return Nil
	}
	if t.weakKeys {
		for i := range t.entries {
			e := &t.entries[i]
			if !e.alive {
				continue
			}
			ek, ok := entryKey(e)
			if !ok {
				t.markDead(i)
				continue
			}
			if RawEqual(ek, key) {
				v, ok := entryValue(e)
				if !ok {
					t.markDead(i)
					return Nil
				}
				return v
			}
		}
		return Nil
	}
	i := t.find(k)
	if i < 0 || !t.entries[i].alive {
		return Nil
	}
	v, ok := entryValue(&t.entries[i])
	if !ok {
		t.markDead(i)
		return Nil
	}
	return v
}

func (t *Table) RawGetInt(i int64) Value {
	return t.RawGet(IntValue(i))
}

func (t *Table) RawGetString(s string) Value {
	return t.RawGet(StringValue(s))
}

// RawGetKey gets by an internal key (primarily for internal fast paths).
func (t *Table) RawGetKey(k tableKey) Value {
	return t.RawGet(keyToLuaValue(k))
}

// RawSet assigns t[key] = value without metamethods.
func (t *Table) RawSet(key, value Value) {
	if t.weakKeys {
		// Weak-key tables cannot use the strong-key index. This also makes
		// non-collectable keys (numbers, strings, etc.) behave as in Lua:
		// they simply remain in the table.
		found := -1
		var weakK *weakRef
		if collectableValue(key) {
			weakK = makeWeakRef(key)
		}
		for i := range t.entries {
			e := &t.entries[i]
			if !e.alive {
				continue
			}
			ek, ok := entryKey(e)
			if !ok {
				t.markDead(i)
				continue
			}
			if RawEqual(ek, key) {
				found = i
				break
			}
		}
		if value.IsNil() {
			if found >= 0 {
				t.markDead(found)
				if t.live == 0 {
					t.entries = nil
					t.index = nil
					t.maxInt = 0
				}
			}
			return
		}
		if found >= 0 {
			e := &t.entries[found]
			if !e.alive {
				e.alive = true
				t.live++
			}
			t.setEntryValue(e, value)
			return
		}
		k, _ := keyForValue(key)
		if weakK != nil {
			// Do not retain a strong copy of a weak key inside the entry.
			k = tableKey{}
		}
		e := tableEntry{key: k, weakKey: weakK, alive: true}
		t.setEntryValue(&e, value)
		t.entries = append(t.entries, e)
		t.live++
		t.noteKey(key)
		return
	}
	k := t.keyForSet(key)
	if i := t.find(k); i >= 0 {
		e := &t.entries[i]
		if value.IsNil() {
			if e.alive {
				if t.index == nil {
					t.buildIndex()
				}
				e.alive = false
				e.key = tableKey{}
				e.value = Nil
				e.weakVal = nil
				t.live--
			}
			return
		}
		if !e.alive {
			e.alive = true
			e.key = k
			t.live++
		}
		t.setEntryValue(e, value)
		return
	}
	if value.IsNil() {
		return
	}
	e := tableEntry{key: k, alive: true}
	t.setEntryValue(&e, value)
	i := len(t.entries)
	t.entries = append(t.entries, e)
	if t.index != nil {
		t.index[k] = i
	} else if len(t.entries) >= tableIndexThreshold {
		t.buildIndex()
	}
	t.live++
	t.noteKey(key)
}

func (t *Table) RawSetInt(i int64, v Value) {
	t.RawSet(IntValue(i), v)
}

func (t *Table) RawSetString(s string, v Value) {
	t.RawSet(StringValue(s), v)
}

// RawLen implements a valid Lua length border for the table.
func (t *Table) RawLen() int64 {
	if t == nil {
		panicError("attempt to get length of a nil value")
	}
	if t.RawGet(IntValue(1)).IsNil() {
		return 0
	}
	if t.maxInt <= 0 {
		return 0
	}
	lo := int64(1)
	hi := t.maxInt
	if hi < math.MaxInt64 {
		hi++
	}
	for hi-lo > 1 {
		mid := lo + (hi-lo)/2
		if t.RawGet(IntValue(mid)).IsNil() {
			hi = mid
		} else {
			lo = mid
		}
	}
	return lo
}

// Next implements next(t, key). found is false when there is no successor.
func (t *Table) Next(key Value) (Value, Value, bool) {
	start := 0
	if !key.IsNil() {
		k, ok := keyForValue(key)
		if !ok {
			panicError("invalid key to 'next'")
		}
		found := -1
		if t.weakKeys {
			for i := range t.entries {
				e := &t.entries[i]
				if !e.alive {
					continue
				}
				ek, ok := entryKey(e)
				if !ok {
					t.markDead(i)
					continue
				}
				if RawEqual(ek, key) {
					found = i
					break
				}
			}
		} else {
			found = t.find(k)
		}
		if found < 0 {
			panicError("invalid key to 'next'")
		}
		start = found + 1
	}
	for i := start; i < len(t.entries); i++ {
		e := &t.entries[i]
		if !e.alive {
			continue
		}
		k, ok := entryKey(e)
		if !ok {
			t.markDead(i)
			continue
		}
		v, ok := entryValue(e)
		if !ok {
			t.markDead(i)
			continue
		}
		return k, v, true
	}
	return Nil, Nil, false
}

func (t *Table) Len() int {
	if t == nil {
		return 0
	}
	if t.weakKeys || t.weakValues {
		// Drop dead weak entries before reporting a size.
		for i := range t.entries {
			e := &t.entries[i]
			if !e.alive {
				continue
			}
			if _, ok := entryKey(e); !ok {
				t.markDead(i)
				continue
			}
			if _, ok := entryValue(e); !ok {
				t.markDead(i)
			}
		}
	}
	return t.live
}

func (t *Table) Entries() int { return len(t.entries) }

// Clear removes all entries while keeping the table identity.
func (t *Table) Clear() {
	t.entries = nil
	t.index = nil
	t.live = 0
	t.maxInt = 0
}

func (t *Table) Metatable() *Table { return t.meta }

func (t *Table) SetMetatable(mt *Table) {
	t.meta = mt
	t.updateWeakMode()
}

func (t *Table) updateWeakMode() {
	mode := ""
	if t.meta != nil {
		if v := t.meta.RawGetString("__mode"); v.typ == TString {
			mode = v.str
		}
	}
	wk := strings.ContainsRune(mode, 'k')
	wv := strings.ContainsRune(mode, 'v')
	if wk == t.weakKeys && wv == t.weakValues {
		return
	}
	old := t.entries
	t.entries = nil
	t.index = nil
	t.live = 0
	t.maxInt = 0
	t.weakKeys = wk
	t.weakValues = wv
	if wk || wv {
		registerWeakTable(t)
	}
	for i := range old {
		e := &old[i]
		if !e.alive {
			continue
		}
		k, ok := entryKey(e)
		if !ok {
			continue
		}
		v, ok := entryValue(e)
		if !ok {
			continue
		}
		t.RawSet(k, v)
	}
}
