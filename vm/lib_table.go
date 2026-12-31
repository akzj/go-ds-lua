package luavm

import (
	"math"
	"strings"
)

func (s *State) openTable() {
	lib := NewTable()
	s.setTableFunc(lib, "concat", tableConcat)
	s.setTableFunc(lib, "create", tableCreate)
	s.setTableFunc(lib, "insert", tableInsert)
	s.setTableFunc(lib, "move", tableMove)
	s.setTableFunc(lib, "pack", tablePack)
	s.setTableFunc(lib, "remove", tableRemove)
	s.setTableFunc(lib, "sort", tableSort)
	s.setTableFunc(lib, "unpack", tableUnpack)
	s.global.RawSetString("table", TableValue(lib))
	s.setLoaded("table", TableValue(lib))
}

// listArg accepts a table, or any value whose metatable supplies the needed
// operations (the reference table library works through metamethods).
func (co *Thread) listArg(args []Value, n int, needRead, needWrite, needLen bool) Value {
	v, ok := co.argAt(args, n)
	if !ok {
		co.badArgType(n, args, "table")
	}
	if v.typ == TTable {
		return v
	}
	mt := co.getMetatable(v)
	good := mt != nil
	if good && needRead && mt.RawGetString("__index").IsNil() {
		good = false
	}
	if good && needWrite && mt.RawGetString("__newindex").IsNil() {
		good = false
	}
	if good && needLen && v.typ != TString && mt.RawGetString("__len").IsNil() {
		good = false
	}
	if !good {
		co.badArgType(n, args, "table")
	}
	return v
}

func (co *Thread) listLen(v Value) int64 {
	i, ok := co.length(v).AsInteger()
	if !ok {
		co.runtimeError("object length is not an integer")
	}
	return i
}

func tableCreate(co *Thread, args []Value) []Value {
	nseq := co.checkIntegerArg(args, 1)
	nrec := co.optIntegerArg(args, 2, 0)
	if nseq < 0 || nseq > math.MaxInt32 {
		co.argError(1, "out of range")
	}
	if nrec < 0 || nrec > math.MaxInt32 {
		co.argError(2, "out of range")
	}
	// Avoid attempting an allocation that is certain to fail (the reference
	// implementation raises a regular "table overflow" error in this case).
	if nseq > 1<<26 || nrec > 1<<26 || nseq+nrec > 1<<26 {
		co.runtimeError("table overflow")
	}
	return []Value{TableValue(newTableHint(int(nseq), int(nrec)))}
}

func tableConcat(co *Thread, args []Value) []Value {
	t := co.listArg(args, 1, true, false, true)
	sep := co.optStringArg(args, 2, "")
	first := co.optIntegerArg(args, 3, 1)
	last, provided := co.optIntegerArg(args, 4, 0), len(args) >= 4 && !args[3].IsNil()
	if !provided {
		last = co.listLen(t)
	}
	var b strings.Builder
	if first <= last {
		for i := first; i < last; i++ {
			addConcatField(co, t, i, &b)
			b.WriteString(sep)
		}
		addConcatField(co, t, last, &b)
	}
	return []Value{StringValue(b.String())}
}

func addConcatField(co *Thread, t Value, i int64, b *strings.Builder) {
	v := co.getTable(t, IntValue(i))
	if v.typ == TString {
		b.WriteString(v.str)
		return
	}
	if v.IsNumber() {
		b.WriteString(NumberToString(v))
		return
	}
	co.runtimeError("invalid value (%s) at index %d in table for 'concat'", typeNameOf(v), i)
}

func tableInsert(co *Thread, args []Value) []Value {
	t := co.listArg(args, 1, true, true, true)
	e := co.listLen(t) + 1
	switch len(args) {
	case 2:
		co.setTable(t, IntValue(e), args[1])
	case 3:
		pos := co.checkIntegerArg(args, 2)
		if uint64(pos-1) >= uint64(e) {
			co.argError(2, "position out of bounds")
		}
		for i := e; i > pos; i-- {
			v := co.getTable(t, IntValue(i-1))
			co.setTable(t, IntValue(i), v)
		}
		co.setTable(t, IntValue(pos), args[2])
	default:
		co.runtimeError("wrong number of arguments to 'insert'")
	}
	return nil
}

func tableRemove(co *Thread, args []Value) []Value {
	t := co.listArg(args, 1, true, true, true)
	size := co.listLen(t)
	pos := co.optIntegerArg(args, 2, size)
	if pos != size && uint64(pos-1) > uint64(size) {
		co.argError(2, "position out of bounds")
	}
	res := co.getTable(t, IntValue(pos))
	for ; pos < size; pos++ {
		v := co.getTable(t, IntValue(pos+1))
		co.setTable(t, IntValue(pos), v)
	}
	co.setTable(t, IntValue(pos), Nil)
	return []Value{res}
}

func tableMove(co *Thread, args []Value) []Value {
	a1 := co.listArg(args, 1, true, false, false)
	f := co.checkIntegerArg(args, 2)
	e := co.checkIntegerArg(args, 3)
	t := co.checkIntegerArg(args, 4)
	a2 := a1
	if len(args) >= 5 && !args[4].IsNil() {
		a2 = co.listArg(args, 5, false, true, false)
	}
	if e >= f {
		if f <= 0 && e >= math.MaxInt64+f {
			co.argError(3, "too many elements to move")
		}
		n := e - f + 1
		if t > math.MaxInt64-n+1 {
			co.argError(4, "destination wrap around")
		}
		same := a1.typ == TTable && a2.typ == TTable && a1.Table() == a2.Table()
		if a1.typ != TTable || a2.typ != TTable {
			same = co.Equal(a1, a2)
		}
		if t > e || t <= f || !same {
			for i := int64(0); i < n; i++ {
				v := co.getTable(a1, IntValue(f+i))
				co.setTable(a2, IntValue(t+i), v)
			}
		} else {
			for i := n - 1; i >= 0; i-- {
				v := co.getTable(a1, IntValue(f+i))
				co.setTable(a2, IntValue(t+i), v)
			}
		}
	}
	return []Value{a2}
}

func tablePack(co *Thread, args []Value) []Value {
	t := newTableHint(len(args), 1)
	for i, v := range args {
		t.RawSetInt(int64(i+1), v)
	}
	t.RawSetString("n", IntValue(int64(len(args))))
	return []Value{TableValue(t)}
}

func tableUnpack(co *Thread, args []Value) []Value {
	t := co.listArg(args, 1, true, false, true)
	i := co.optIntegerArg(args, 2, 1)
	e := int64(0)
	if len(args) >= 3 && !args[2].IsNil() {
		e = co.checkIntegerArg(args, 3)
	} else {
		e = co.listLen(t)
	}
	if i > e {
		return nil
	}
	n := uint64(e) - uint64(i)
	if n >= math.MaxInt32 || n+1 >= 1_000_000 {
		co.runtimeError("too many results to unpack")
	}
	out := make([]Value, 0, n+1)
	for k := i; k < e; k++ {
		out = append(out, co.getTable(t, IntValue(k)))
	}
	out = append(out, co.getTable(t, IntValue(e)))
	return out
}

func tableSort(co *Thread, args []Value) []Value {
	t := co.listArg(args, 1, true, true, true)
	n := co.listLen(t)
	if n > 1 {
		if n >= math.MaxInt32 {
			co.argError(1, "array too big")
		}
		var comp Value
		if len(args) >= 2 && !args[1].IsNil() {
			comp = co.checkFunction(args, 2)
		}
		sortState := &tableSorter{co: co, t: t, comp: comp}
		sortState.auxsort(1, n)
	}
	return nil
}

type tableSorter struct {
	co   *Thread
	t    Value
	comp Value
}

func (s *tableSorter) get(i int64) Value {
	return s.co.getTable(s.t, IntValue(i))
}

func (s *tableSorter) set(i int64, v Value) {
	s.co.setTable(s.t, IntValue(i), v)
}

func (s *tableSorter) swap(i, j int64) {
	vi := s.get(i)
	vj := s.get(j)
	s.set(i, vj)
	s.set(j, vi)
}

func (s *tableSorter) less(a, b Value) bool {
	if s.comp.IsNil() {
		return s.co.LessThan(a, b)
	}
	res := s.co.callNoYield(s.comp, []Value{a, b})
	if len(res) == 0 {
		return false
	}
	return res[0].Truthy()
}

func (s *tableSorter) auxsort(lo, up int64) {
	for lo < up {
		if s.less(s.get(up), s.get(lo)) {
			s.swap(lo, up)
		}
		if up-lo == 1 {
			return
		}
		p := (lo + up) / 2
		if s.less(s.get(p), s.get(lo)) {
			s.swap(p, lo)
		} else if s.less(s.get(up), s.get(p)) {
			s.swap(p, up)
		}
		if up-lo == 2 {
			return
		}
		// Move pivot to up-1.
		s.swap(p, up-1)
		pivot := s.get(up - 1)
		i := lo
		j := up - 1
		for {
			for {
				i++
				if !s.less(s.get(i), pivot) {
					break
				}
				if i == up-1 {
					s.co.runtimeError("invalid order function for sorting")
				}
			}
			for {
				j--
				if !s.less(pivot, s.get(j)) {
					break
				}
				if j < i {
					s.co.runtimeError("invalid order function for sorting")
				}
			}
			if j < i {
				s.swap(up-1, i)
				p = i
				break
			}
			s.swap(i, j)
		}
		if p-lo < up-p {
			s.auxsort(lo, p-1)
			lo = p + 1
		} else {
			s.auxsort(p+1, up)
			up = p - 1
		}
	}
}
