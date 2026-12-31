package luavm

import (
	"math"
	"reflect"
	"strings"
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

// deadKey is a non-owning identity for a deleted table key. It keeps enough
// information to recognize a key that is still held by a traversal (for
// example, next() after clearing fields) without retaining the key object.
type deadKey struct {
	kind keyKind
	num  uint64
	aux  uint64
}

func stringKeyHash(s string) uint64 {
	// FNV-1a; only used for tombstone identity, never for live lookups.
	const offset = 14695981039346656037
	const prime = 1099511628211
	h := uint64(offset)
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= prime
	}
	return h
}

func ptrKeyToken(x any) uint64 {
	if x == nil {
		return 0
	}
	rv := reflect.ValueOf(x)
	switch rv.Kind() {
	case reflect.Pointer, reflect.Chan, reflect.Map, reflect.Func, reflect.Slice, reflect.UnsafePointer:
		return uint64(rv.Pointer())
	}
	return 0
}

func deadKeyFor(k tableKey) deadKey {
	switch k.kind {
	case keyString:
		return deadKey{kind: keyString, num: stringKeyHash(k.str), aux: uint64(len(k.str))}
	case keyPtr:
		return deadKey{kind: keyPtr, num: ptrKeyToken(k.ptr)}
	default:
		return deadKey{kind: k.kind, num: k.num}
	}
}

func collectableValue(v Value) bool {
	switch v.typ {
	case TTable, TFunction, TUserData, TThread:
		return true
	}
	return false
}

type tableEntry struct {
	key   tableKey // always the real key, including collectable weak keys
	value Value    // always the real value, including collectable weak values
	alive bool
}

// Table is a Lua table. It preserves insertion order for deterministic next()
// traversal, including tombstones so that clearing fields during traversal is
// well-defined. Weak entries are kept inline and cleared by the VM's own
// Lua-aware sweep (see gc.go); calling Go weak pointers on the read path would
// let frequent reads keep weakly referenced objects alive via GC shading.
type Table struct {
	entries    []tableEntry
	array      []Value
	index      map[tableKey]int
	dead       map[deadKey]int
	live       int
	maxInt     int64
	meta           *Table
	weakKeys       bool
	weakValues     bool
	finalizerArmed bool
}

// NewTable creates an empty Lua table.
func NewTable() *Table {
	luaAllocEpoch.Add(1)
	noteAlloc()
	return &Table{}
}

func newTableHint(narr, nrec int) *Table {
	luaAllocEpoch.Add(1)
	noteAlloc()
	t := &Table{}
	if narr > 0 {
		t.array = make([]Value, 0, narr)
	}
	if nrec > 0 {
		t.entries = make([]tableEntry, 0, nrec)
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

func entryKey(e *tableEntry) Value {
	return keyToLuaValue(e.key)
}

func (t *Table) noteDead(k tableKey, idx int) {
	if t.dead == nil {
		t.dead = make(map[deadKey]int)
	}
	t.dead[deadKeyFor(k)] = idx
}

func (t *Table) markArrayDead(pos int) {
	if pos < 0 || pos >= len(t.array) {
		return
	}
	if !t.array[pos].IsNil() {
		t.array[pos] = Nil
		t.live--
		t.noteDead(tableKey{kind: keyInt, num: uint64(pos + 1)}, -pos-1)
	}
}

func (t *Table) markDead(i int) {
	e := &t.entries[i]
	if e.alive {
		if t.index != nil {
			delete(t.index, e.key)
		}
		e.alive = false
		e.key = tableKey{}
		e.value = Nil
		t.live--
	}
}

func (t *Table) noteKey(k tableKey) {
	if k.kind == keyInt {
		if int64(k.num) > t.maxInt {
			t.maxInt = int64(k.num)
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
	if k.kind == keyInt {
		idx := int64(k.num)
		if idx >= 1 && idx <= int64(len(t.array)) {
			return t.array[idx-1]
		}
	}
	i := t.find(k)
	if i < 0 || !t.entries[i].alive {
		return Nil
	}
	return t.entries[i].value
}

func (t *Table) RawGetInt(i int64) Value {
	if t != nil && i >= 1 && i <= int64(len(t.array)) {
		return t.array[i-1]
	}
	return t.RawGet(IntValue(i))
}

func (t *Table) RawGetString(s string) Value {
	if t == nil {
		return Nil
	}
	i := t.find(tableKey{kind: keyString, str: s})
	if i < 0 || !t.entries[i].alive {
		return Nil
	}
	return t.entries[i].value
}

// RawGetKey gets by an internal key (primarily for internal fast paths).
func (t *Table) RawGetKey(k tableKey) Value {
	if t == nil {
		return Nil
	}
	if k.kind == keyInt {
		idx := int64(k.num)
		if idx >= 1 && idx <= int64(len(t.array)) {
			return t.array[idx-1]
		}
	}
	i := t.find(k)
	if i < 0 || !t.entries[i].alive {
		return Nil
	}
	return t.entries[i].value
}

// RawSet assigns t[key] = value without metamethods.
func (t *Table) RawSet(key, value Value) {
	if t == nil {
		return
	}
	k := t.keyForSet(key)
	isNil := value.IsNil()
	if k.kind == keyInt {
		idx := int64(k.num)
		if idx >= 1 && idx <= int64(len(t.array)) {
			pos := int(idx - 1)
			if isNil {
				t.markArrayDead(pos)
			} else {
				if t.array[pos].IsNil() {
					t.live++
					if idx > t.maxInt {
						t.maxInt = idx
					}
				}
				t.array[pos] = value
			}
			return
		}
		if idx == int64(len(t.array))+1 && !isNil {
			if len(t.entries) == 0 || t.find(k) < 0 {
				t.array = append(t.array, value)
				t.live++
				if idx > t.maxInt {
					t.maxInt = idx
				}
				return
			}
		}
	}
	found := -1
	if t.index != nil {
		if i, ok := t.index[k]; ok {
			found = i
		}
	} else {
		found = t.find(k)
	}
	if found >= 0 {
		e := &t.entries[found]
		if isNil {
			if e.alive {
				t.noteDead(e.key, found)
				if t.index != nil {
					delete(t.index, e.key)
				}
				e.alive = false
				e.key = tableKey{}
				e.value = Nil
				t.live--
			}
			return
		}
		if !e.alive {
			e.alive = true
			e.key = k
			t.live++
		}
		e.value = value
		return
	}
	if isNil {
		return
	}
	e := tableEntry{key: k, value: value, alive: true}
	i := len(t.entries)
	t.entries = append(t.entries, e)
	if t.index != nil {
		t.index[k] = i
	} else if len(t.entries) >= tableIndexThreshold {
		t.buildIndex()
	}
	t.live++
	t.noteKey(k)
}

func (t *Table) RawSetInt(i int64, v Value) {
	if t == nil {
		return
	}
	if i >= 1 && i <= int64(len(t.array)) {
		pos := int(i - 1)
		if v.IsNil() {
			t.markArrayDead(pos)
		} else {
			if t.array[pos].IsNil() {
				t.live++
				if i > t.maxInt {
					t.maxInt = i
				}
			}
			t.array[pos] = v
		}
		return
	}
	if i == int64(len(t.array))+1 && !v.IsNil() {
		k := tableKey{kind: keyInt, num: uint64(i)}
		if len(t.entries) == 0 || t.find(k) < 0 {
			t.array = append(t.array, v)
			t.live++
			if i > t.maxInt {
				t.maxInt = i
			}
			return
		}
	}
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
	if key.IsNil() {
		if ak, av, ok := t.nextArray(0); ok {
			return ak, av, true
		}
		return t.nextEntry(0)
	}
	k, ok := keyForValue(key)
	if !ok {
		panicError("invalid key to 'next'")
	}
	if k.kind == keyInt {
		idx := int64(k.num)
		if idx >= 1 && idx <= int64(len(t.array)) {
			if ak, av, ok := t.nextArray(int(idx)); ok {
				return ak, av, true
			}
			return t.nextEntry(0)
		}
	}
	found := t.find(k)
	if found < 0 {
		if t.dead != nil {
			if di, ok := t.dead[deadKeyFor(k)]; ok {
				if di >= 0 {
					return t.nextEntry(di + 1)
				}
				if ak, av, ok := t.nextArray(-di); ok {
					return ak, av, true
				}
				return t.nextEntry(0)
			}
		}
		panicError("invalid key to 'next'")
	}
	return t.nextEntry(found + 1)
}

func (t *Table) nextArray(start int) (Value, Value, bool) {
	for i := start; i < len(t.array); i++ {
		v := t.array[i]
		if !v.IsNil() {
			return IntValue(int64(i + 1)), v, true
		}
	}
	return Nil, Nil, false
}

func (t *Table) nextEntry(start int) (Value, Value, bool) {
	for i := start; i < len(t.entries); i++ {
		e := &t.entries[i]
		if !e.alive {
			continue
		}
		return keyToLuaValue(e.key), e.value, true
	}
	return Nil, Nil, false
}

func (t *Table) Len() int {
	if t == nil {
		return 0
	}
	return t.live
}

func (t *Table) Entries() int { return len(t.entries) + len(t.array) }

// Clear removes all entries while keeping the table identity.
func (t *Table) Clear() {
	t.entries = nil
	t.array = nil
	t.index = nil
	t.dead = nil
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
	t.weakKeys = wk
	t.weakValues = wv
	if wk || wv {
		weakActive.Store(true)
	}
}
