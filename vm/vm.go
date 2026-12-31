package luavm

import (
	"fmt"
	"math"
	"strings"
)

func (f *Frame) push(v Value) {
	f.stack = append(f.stack, v)
}

func (f *Frame) pop() Value {
	n := len(f.stack)
	v := f.stack[n-1]
	f.stack[n-1] = Nil
	f.stack = f.stack[:n-1]
	return v
}

// dropFrom shortens the operand stack and clears the removed slots so that
// stale references cannot keep objects alive for the garbage collector.
func (f *Frame) dropFrom(n int) {
	for i := n; i < len(f.stack); i++ {
		f.stack[i] = Nil
	}
	f.stack = f.stack[:n]
}

func (f *Frame) popMark() int {
	n := len(f.marks)
	m := f.marks[n-1]
	f.marks = f.marks[:n-1]
	return m
}

func (co *Thread) runVM(base int) {
	for len(co.frames) > base {
		f := co.frames[len(co.frames)-1]
		p := f.closure.proto
		if f.pc >= len(p.code) {
			co.doReturn(f, nil)
			continue
		}
		// Debug hooks: call, count, and line events are checked before the
		// instruction at pc executes.
		if f.hookPending {
			f.hookPending = false
			if !co.hookActive && co.hookMask&hookMaskCall != 0 {
				event := "call"
				if f.isTailCall {
					event = "tail call"
				}
				savedFT, savedNT := f.ftransfer, f.ntransfer
				savedVals := f.transferVals
				f.ftransfer = 1
				f.ntransfer = len(p.params)
				f.transferVals = nil
				co.callHook(f, event, -1)
				f.ftransfer, f.ntransfer = savedFT, savedNT
				f.transferVals = savedVals
			}
		}
		if !co.hookActive && co.hookMask != 0 {
			curPC := f.pc
			curLine := int(p.code[curPC].line)
			// Our explicit-register VM uses SetLocal for assignments that
			// Lua's register VM folds into the preceding producer. Do not
			// charge those bookkeeping stores to the count hook.
			if co.hookMask&hookMaskCount != 0 && curLine >= 0 && countHookRelevant(p.code[curPC].op) {
				co.hookCounter--
				if co.hookCounter <= 0 {
					co.hookCounter = co.hookCount
					co.callHook(f, "count", -1)
				}
			}
			if co.hookMask&hookMaskLine != 0 && curLine >= 0 {
				oldPC := f.lastHookPC
				oldLine := -1
				if oldPC >= 0 && oldPC < len(p.code) {
					oldLine = int(p.code[oldPC].line)
				}
				if oldPC < 0 || curPC <= oldPC || curLine != oldLine {
					co.callHook(f, "line", curLine)
				}
				f.lastHookPC = curPC
			}
		}
		ins := p.code[f.pc]
		f.pc++
		co.insCount++
		if co.insCount&0xff == 0 {
			co.pollFinalizers()
			co.maybeWeakSweep()
		}
		switch ins.op {
		case opNop:
		case opLoadNil:
			for i := int(ins.a); i > 0; i-- {
				f.push(Nil)
			}
		case opLoadTrue:
			f.push(BoolValue(true))
		case opLoadFalse:
			f.push(BoolValue(false))
		case opLoadK:
			f.push(p.consts[ins.a])
		case opPop:
			n := int(ins.a)
			if n > len(f.stack) {
				n = len(f.stack)
			}
			f.dropFrom(len(f.stack) - n)
		case opDup:
			f.push(f.stack[len(f.stack)-1])
		case opSwap:
			n := len(f.stack)
			if n < 2 {
				co.errorAt(int(ins.line), "internal stack underflow in swap")
			}
			f.stack[n-1], f.stack[n-2] = f.stack[n-2], f.stack[n-1]
		case opNewCell:
			f.locals[ins.a] = co.state.newCell(Nil)
		case opGetLocal:
			f.push(f.getLocal(int(ins.a)))
		case opSetLocal:
			v := f.pop()
			slot := int(ins.a)
			if f.locals[slot] == nil {
				f.locals[slot] = co.state.newCell(v)
			} else {
				f.locals[slot].v = v
			}
		case opGetUpval:
			f.push(f.closure.upvals[ins.a].v)
		case opSetUpval:
			f.closure.upvals[ins.a].v = f.pop()
		case opGetTable:
			key := f.pop()
			t := f.pop()
			f.push(co.getTableDesc(t, key, ins.aName))
		case opSetTable:
			val := f.pop()
			if len(f.stack) < 2 {
				co.errorAt(int(ins.line), "internal stack underflow")
			}
			key := f.pop()
			t := f.pop()
			co.setTableDesc(t, key, val, ins.aName)
		case opSetTableKeep:
			val := f.pop()
			key := f.pop()
			if len(f.stack) == 0 {
				co.errorAt(int(ins.line), "internal stack underflow")
			}
			t := f.stack[len(f.stack)-1]
			co.setTableDesc(t, key, val, ins.aName)
		case opSetArray:
			val := f.pop()
			if len(f.stack) == 0 {
				co.errorAt(int(ins.line), "internal stack underflow")
			}
			t := f.stack[len(f.stack)-1].Table()
			t.RawSetInt(int64(ins.a), val)
		case opSetArrayMark:
			m := f.popMark()
			if m < 1 || m > len(f.stack) {
				co.errorAt(int(ins.line), "internal invalid array marker")
			}
			t := f.stack[m-1].Table()
			idx := int64(ins.a)
			for _, v := range f.stack[m:] {
				t.RawSetInt(idx, v)
				idx++
			}
			// Keep the table at position m-1 (and any values below it).
			f.dropFrom(m)
		case opAdd:
			b := f.pop()
			a := f.pop()
			f.push(co.arith("+", a, b, ins.aName, ins.bName))
		case opSub:
			b := f.pop()
			a := f.pop()
			f.push(co.arith("-", a, b, ins.aName, ins.bName))
		case opMul:
			b := f.pop()
			a := f.pop()
			f.push(co.arith("*", a, b, ins.aName, ins.bName))
		case opDiv:
			b := f.pop()
			a := f.pop()
			f.push(co.arith("/", a, b, ins.aName, ins.bName))
		case opIDiv:
			b := f.pop()
			a := f.pop()
			f.push(co.arith("//", a, b, ins.aName, ins.bName))
		case opMod:
			b := f.pop()
			a := f.pop()
			f.push(co.arith("%", a, b, ins.aName, ins.bName))
		case opPow:
			b := f.pop()
			a := f.pop()
			f.push(co.arith("^", a, b, ins.aName, ins.bName))
		case opBAnd:
			b := f.pop()
			a := f.pop()
			f.push(co.bitwise("&", a, b, ins.aName, ins.bName))
		case opBOr:
			b := f.pop()
			a := f.pop()
			f.push(co.bitwise("|", a, b, ins.aName, ins.bName))
		case opBXor:
			b := f.pop()
			a := f.pop()
			f.push(co.bitwise("~", a, b, ins.aName, ins.bName))
		case opShl:
			b := f.pop()
			a := f.pop()
			f.push(co.bitwise("<<", a, b, ins.aName, ins.bName))
		case opShr:
			b := f.pop()
			a := f.pop()
			f.push(co.bitwise(">>", a, b, ins.aName, ins.bName))
		case opUnm:
			f.push(co.unaryMinus(f.pop(), ins.aName))
		case opBNot:
			f.push(co.bitNot(f.pop(), ins.aName))
		case opNot:
			f.push(BoolValue(!f.pop().Truthy()))
		case opLen:
			f.push(co.lengthDesc(f.pop(), ins.aName))
		case opConcat:
			n := int(ins.a)
			if n < 2 || n > len(f.stack) {
				co.errorAt(int(ins.line), "internal invalid concat")
			}
			vals := append([]Value(nil), f.stack[len(f.stack)-n:]...)
			f.dropFrom(len(f.stack) - n)
			res := vals[n-1]
			for i := n - 2; i >= 0; i-- {
				da, db := "", ""
				if i == n-2 {
					da, db = ins.aName, ins.bName
				}
				res = co.concat(vals[i], res, da, db)
			}
			f.push(res)
		case opJump:
			f.pc = int(ins.a)
		case opJumpIfFalse:
			if !f.pop().Truthy() {
				f.pc = int(ins.a)
			}
		case opJumpIfTrue:
			if f.pop().Truthy() {
				f.pc = int(ins.a)
			}
		case opJumpIfFalseKeep:
			if !f.stack[len(f.stack)-1].Truthy() {
				f.pc = int(ins.a)
			}
		case opJumpIfTrueKeep:
			if f.stack[len(f.stack)-1].Truthy() {
				f.pc = int(ins.a)
			}
		case opJumpIfNil:
			if f.pop().IsNil() {
				f.pc = int(ins.a)
			}
		case opEq:
			b := f.pop()
			a := f.pop()
			f.push(BoolValue(co.Equal(a, b)))
		case opNe:
			b := f.pop()
			a := f.pop()
			f.push(BoolValue(!co.Equal(a, b)))
		case opLt:
			b := f.pop()
			a := f.pop()
			f.push(BoolValue(co.LessThan(a, b)))
		case opLe:
			b := f.pop()
			a := f.pop()
			f.push(BoolValue(co.LessEqual(a, b)))
		case opGt:
			b := f.pop()
			a := f.pop()
			f.push(BoolValue(co.LessThan(b, a)))
		case opGe:
			b := f.pop()
			a := f.pop()
			f.push(BoolValue(co.LessEqual(b, a)))
		case opMark:
			f.marks = append(f.marks, len(f.stack))
		case opCall:
			nargs := int(ins.a)
			wanted := int(ins.b)
			if len(f.stack) < nargs+1 {
				co.errorAt(int(ins.line), "internal stack underflow in call")
			}
			fi := len(f.stack) - nargs - 1
			fn := f.stack[fi]
			args := append([]Value(nil), f.stack[fi+1:]...)
			f.dropFrom(fi)
			co.setCallNameFromDesc(ins.aName)
			co.pendingCallDesc = ins.aName
			co.executeCall(f, fn, args, wanted)
		case opCallMark:
			wanted := int(ins.b)
			nfixed := int(ins.a)
			m := f.popMark()
			fi := m - 1 - nfixed
			if fi < 0 || m > len(f.stack) || fi >= m {
				co.errorAt(int(ins.line), "internal invalid call marker")
			}
			fn := f.stack[fi]
			args := append([]Value(nil), f.stack[fi+1:]...)
			f.dropFrom(fi)
			co.setCallNameFromDesc(ins.aName)
			co.pendingCallDesc = ins.aName
			co.executeCall(f, fn, args, wanted)
		case opCallIter:
			nargs := int(ins.a)
			wanted := int(ins.b)
			if len(f.stack) < nargs+1 {
				co.errorAt(int(ins.line), "internal stack underflow in iterator call")
			}
			fi := len(f.stack) - nargs - 1
			fn := f.stack[fi]
			args := append([]Value(nil), f.stack[fi+1:]...)
			f.dropFrom(fi)
			co.pendingName = "for iterator"
			co.pendingWhat = "for iterator"
			co.pendingCallDesc = ins.aName
			co.executeCall(f, fn, args, wanted)
			co.pendingName = ""
			co.pendingWhat = ""
		case opTailCall:
			nargs := int(ins.a)
			if len(f.stack) < nargs+1 {
				co.errorAt(int(ins.line), "internal stack underflow in tail call")
			}
			fi := len(f.stack) - nargs - 1
			fn := f.stack[fi]
			args := append([]Value(nil), f.stack[fi+1:]...)
			f.dropFrom(fi)
			co.setCallNameFromDesc(ins.aName)
			co.pendingCallDesc = ins.aName
			co.doTailCall(f, fn, args)
		case opTailCallMark:
			nfixed := int(ins.a)
			m := f.popMark()
			fi := m - 1 - nfixed
			if fi < 0 || m > len(f.stack) || fi >= m {
				co.errorAt(int(ins.line), "internal invalid tail-call marker")
			}
			fn := f.stack[fi]
			args := append([]Value(nil), f.stack[fi+1:]...)
			f.dropFrom(fi)
			co.setCallNameFromDesc(ins.aName)
			co.pendingCallDesc = ins.aName
			co.doTailCall(f, fn, args)
		case opReturn:
			n := int(ins.a)
			if n > len(f.stack) {
				n = len(f.stack)
			}
			vals := append([]Value(nil), f.stack[len(f.stack)-n:]...)
			co.doReturn(f, vals)
		case opReturnAll:
			vals := append([]Value(nil), f.stack...)
			co.doReturn(f, vals)
		case opVararg:
			n := int(ins.a)
			avail := co.varargCount(f)
			for i := 0; i < n; i++ {
				if i < avail {
					f.push(co.varargValueAt(f, i))
				} else {
					f.push(Nil)
				}
			}
		case opVarargAll:
			n := co.varargCount(f)
			for i := 0; i < n; i++ {
				f.push(co.varargValueAt(f, i))
			}
		case opVarargIndex:
			key := f.pop()
			if f.varargTable != nil {
				f.push(co.getTable(TableValue(f.varargTable), key))
			} else {
				var v Value = Nil
				if key.IsNumber() {
					if idx, ok := key.AsInteger(); ok {
						if idx >= 1 && idx <= int64(len(f.hiddenVarargs)) {
							v = f.hiddenVarargs[idx-1]
						}
					}
				} else if key.typ == TString && key.str == "n" {
					v = IntValue(int64(len(f.hiddenVarargs)))
				}
				f.push(v)
			}
		case opClosure:
			child := p.nested[ins.a]
			ups := make([]*Cell, len(child.upvals))
			for i, d := range child.upvals {
				if d.inStack {
					ups[i] = f.locals[d.index]
					if ups[i] == nil {
						ups[i] = co.state.newCell(Nil)
						f.locals[d.index] = ups[i]
					}
				} else {
					ups[i] = f.closure.upvals[d.index]
				}
			}
			f.push(ClosureValue(co.state.newClosure(child, ups)))
		case opNewTable:
			f.push(TableValue(newTableHint(int(ins.a), int(ins.b))))
		case opTBC:
			v := f.getLocal(int(ins.a))
			if !(v.IsNil() || (v.typ == TBool && !v.Bool())) {
				if co.metamethod(v, "__close").IsNil() {
					name := "?"
					if int(ins.b) < len(p.consts) && p.consts[ins.b].typ == TString {
						name = p.consts[ins.b].str
					}
					co.errorAtFrame(f, "variable '%s' got a non-closable value", name)
				}
			}
			// Keep an entry even for nil/false: compiler-emitted close
			// counts are lexical, not runtime-dependent.
			f.tbc = append(f.tbc, v)
		case opCloseTBC:
			n := int(ins.a)
			target := len(f.tbc) - n
			if target < 0 {
				target = 0
			}
			errVal, has, meta := co.closeTBCRange(f, target, Nil, false)
			if has {
				panic(&LuaError{Value: errVal, metaFrames: meta})
			}
		case opForPrep:
			if co.forPrep(f, int(ins.a)) {
				f.pc = int(ins.b)
			}
		case opForNext:
			if co.forNext(f, int(ins.a)) {
				f.pc = int(ins.b)
			}
		case opErrGlobal:
			name := "?"
			if int(ins.a) < len(p.consts) && p.consts[ins.a].typ == TString {
				name = p.consts[ins.a].str
			}
			co.errorAtFrame(f, "global '%s' already defined", name)
		default:
			co.errorAt(int(ins.line), "internal: unimplemented opcode %d", ins.op)
		}
	}
}

// countHookRelevant filters instructions that only move values between our
// explicit register cells/operand stack. Such moves are folded into the
// producing or consuming Lua VM instruction and are not counted there.
func countHookRelevant(op opcode) bool {
	switch op {
	case opPop, opDup, opSwap, opNewCell, opGetLocal, opSetLocal, opGetUpval, opSetUpval, opMark:
		return false
	}
	return true
}

func (co *Thread) executeCall(caller *Frame, fn Value, args []Value, wanted int) {
	defer func() {
		co.pendingName = ""
		co.pendingWhat = ""
		co.pendingCallDesc = ""
	}()
	desc := co.pendingCallDesc
	co.pendingCallDesc = ""
	fn, args, extraArgs := co.resolveCallable(fn, args, desc)
	methodName := ""
	if co.pendingWhat == "method" {
		methodName = co.pendingName
	}
	if cl := fn.Closure(); cl != nil {
		co.pendingExtra = extraArgs
		co.pushClosureFrame(cl, args, caller, wanted, false)
		return
	}
	if nf := fn.Native(); nf != nil {
		co.pendingNativeMethod = methodName
		rets := co.invokeNative(nf, args)
		if wanted < 0 {
			caller.stack = append(caller.stack, rets...)
		} else {
			caller.stack = append(caller.stack, adjustResults(rets, wanted)...)
		}
		return
	}
	co.typeError(fn, "call")
}

// doTailCall replaces the current Lua activation with a call to fn.
func (co *Thread) doTailCall(f *Frame, fn Value, args []Value) {
	defer func() {
		co.pendingName = ""
		co.pendingWhat = ""
		co.pendingCallDesc = ""
	}()
	desc := co.pendingCallDesc
	co.pendingCallDesc = ""
	fn, args, extraArgs := co.resolveCallable(fn, args, desc)
	methodName := ""
	if co.pendingWhat == "method" {
		methodName = co.pendingName
	}
	if len(f.tbc) > 0 {
		errVal, has, meta := co.closeTBCRange(f, 0, Nil, false)
		if has {
			panic(&LuaError{Value: errVal, metaFrames: meta})
		}
	}
	caller := f.caller
	wanted := f.wanted
	goCall := f.goCall
	if cl := fn.Closure(); cl != nil {
		co.frames[len(co.frames)-1] = nil
		co.frames = co.frames[:len(co.frames)-1]
		co.pendingExtra = extraArgs
		co.pushClosureFrame(cl, args, caller, wanted, goCall)
		co.frames[len(co.frames)-1].isTailCall = true
		return
	}
	if nf := fn.Native(); nf != nil {
		co.pendingNativeMethod = methodName
		co.frames[len(co.frames)-1] = nil
		co.frames = co.frames[:len(co.frames)-1]
		rets := co.invokeNative(nf, args)
		if goCall {
			co.lastResult = adjustResults(rets, wanted)
		} else if caller != nil {
			caller.stack = append(caller.stack, adjustResults(rets, wanted)...)
		}
		return
	}
	co.typeError(fn, "call")
}

func (co *Thread) doReturn(f *Frame, vals []Value) {
	if len(f.tbc) > 0 {
		errVal, has, meta := co.closeTBCRange(f, 0, Nil, false)
		if has {
			panic(&LuaError{Value: errVal, metaFrames: meta})
		}
	}
	if !co.hookActive && co.hookMask&hookMaskReturn != 0 {
		savedFT, savedNT := f.ftransfer, f.ntransfer
		savedVals := f.transferVals
		pc := f.pc - 1
		if pc < 0 {
			pc = 0
		}
		f.ftransfer = len(activeDebugLocals(f.closure.proto, pc)) + 1
		f.ntransfer = len(vals)
		f.transferVals = vals
		co.callHook(f, "return", -1)
		f.ftransfer, f.ntransfer = savedFT, savedNT
		f.transferVals = savedVals
	}
	if len(co.frames) == 0 {
		return
	}
	if co.frames[len(co.frames)-1] != f {
		return
	}
	co.frames[len(co.frames)-1] = nil
	co.frames = co.frames[:len(co.frames)-1]
	if f.goCall {
		co.lastResult = vals
		return
	}
	if f.caller != nil {
		if f.wanted < 0 {
			f.caller.stack = append(f.caller.stack, vals...)
		} else {
			f.caller.stack = append(f.caller.stack, adjustResults(vals, f.wanted)...)
		}
	}
}

func (co *Thread) numberValue(v Value) (Value, bool) {
	switch v.typ {
	case TInt, TFloat:
		return v, true
	case TString:
		return ParseLuaNumber(v.str)
	}
	return Nil, false
}

func (co *Thread) arithError(v Value, desc string) {
	if desc != "" {
		co.runtimeError("attempt to perform arithmetic on a %s value (%s)", co.errorTypeName(v), desc)
	}
	co.runtimeError("attempt to perform arithmetic on a %s value", co.errorTypeName(v))
}

func (co *Thread) arith(op string, a, b Value, descA, descB string) Value {
	av, aok := co.numberValue(a)
	bv, bok := co.numberValue(b)
	if aok && bok {
		if av.typ == TInt && bv.typ == TInt && op != "^" && op != "/" {
			x, y := av.Int(), bv.Int()
			switch op {
			case "+":
				return IntValue(x + y)
			case "-":
				return IntValue(x - y)
			case "*":
				return IntValue(x * y)
			case "//":
				if y == 0 {
					co.runtimeError("attempt to divide by zero")
				}
				if x == math.MinInt64 && y == -1 {
					return IntValue(math.MinInt64)
				}
				q := x / y
				if (x^y) < 0 && x%y != 0 {
					q--
				}
				return IntValue(q)
			case "%":
				if y == 0 {
					co.runtimeError("attempt to perform 'n%%0'")
				}
				if y == -1 {
					return IntValue(0)
				}
				r := x % y
				if r != 0 && (r^y) < 0 {
					r += y
				}
				return IntValue(r)
			}
		}
		af := toFloat(av)
		bf := toFloat(bv)
		switch op {
		case "+":
			return FloatValue(af + bf)
		case "-":
			return FloatValue(af - bf)
		case "*":
			return FloatValue(af * bf)
		case "/":
			return FloatValue(af / bf)
		case "^":
			return FloatValue(math.Pow(af, bf))
		case "//":
			return FloatValue(math.Floor(af / bf))
		case "%":
			r := math.Mod(af, bf)
			if (r > 0 && bf < 0) || (r < 0 && bf > 0) {
				r += bf
			}
			return FloatValue(r)
		}
	}
	// Try metamethods before reporting an error.
	switch op {
	case "+":
		if v, ok := co.binaryTM(a, b, "__add"); ok {
			return v
		}
	case "-":
		if v, ok := co.binaryTM(a, b, "__sub"); ok {
			return v
		}
	case "*":
		if v, ok := co.binaryTM(a, b, "__mul"); ok {
			return v
		}
	case "/":
		if v, ok := co.binaryTM(a, b, "__div"); ok {
			return v
		}
	case "//":
		if v, ok := co.binaryTM(a, b, "__idiv"); ok {
			return v
		}
	case "%":
		if v, ok := co.binaryTM(a, b, "__mod"); ok {
			return v
		}
	case "^":
		if v, ok := co.binaryTM(a, b, "__pow"); ok {
			return v
		}
	}
	if !aok {
		co.arithError(a, descA)
	}
	if !bok {
		co.arithError(b, descB)
	}
	co.runtimeError("internal arithmetic error")
	return Nil
}

func toFloat(v Value) float64 {
	if v.typ == TInt {
		return float64(v.Int())
	}
	return v.Float()
}

func (co *Thread) unaryMinus(a Value, desc string) Value {
	av, ok := co.numberValue(a)
	if ok {
		if av.typ == TInt {
			return IntValue(-av.Int())
		}
		return FloatValue(-av.Float())
	}
	mm := co.metamethod(a, "__unm")
	if !mm.IsNil() {
		return co.callMeta1(mm, []Value{a, a}, "unm")
	}
	co.arithError(a, desc)
	return Nil
}

func (co *Thread) bitOperand(v Value) (int64, bool) {
	switch v.typ {
	case TInt:
		return v.Int(), true
	case TFloat:
		if i, ok := FloatToInteger(v.Float()); ok {
			return i, true
		}
		return 0, false
	}
	return 0, false
}

func (co *Thread) bitError(v Value, desc string) {
	if v.IsNumber() {
		if desc != "" {
			co.runtimeError("number (%s) has no integer representation", desc)
		}
		co.runtimeError("number has no integer representation")
	}
	if desc != "" {
		co.runtimeError("attempt to perform bitwise operation on a %s value (%s)", co.errorTypeName(v), desc)
	}
	co.runtimeError("attempt to perform bitwise operation on a %s value", co.errorTypeName(v))
}

func (co *Thread) bitwise(op string, a, b Value, descA, descB string) Value {
	x, ok1 := co.bitOperand(a)
	y, ok2 := co.bitOperand(b)
	if ok1 && ok2 {
		switch op {
		case "&":
			return IntValue(x & y)
		case "|":
			return IntValue(x | y)
		case "~":
			return IntValue(x ^ y)
		case "<<":
			return IntValue(shiftLeft(x, y))
		case ">>":
			return IntValue(shiftLeft(x, -y))
		}
	}
	names := map[string]string{"&": "__band", "|": "__bor", "~": "__bxor", "<<": "__shl", ">>": "__shr"}
	if v, ok := co.binaryTM(a, b, names[op]); ok {
		return v
	}
	if !ok1 {
		co.bitError(a, descA)
	}
	co.bitError(b, descB)
	return Nil
}

func shiftLeft(x, y int64) int64 {
	if y < 0 {
		if y <= -64 {
			return 0
		}
		return int64(uint64(x) >> uint(-y))
	}
	if y >= 64 {
		return 0
	}
	return int64(uint64(x) << uint(y))
}

func (co *Thread) bitNot(a Value, desc string) Value {
	if x, ok := co.bitOperand(a); ok {
		return IntValue(^x)
	}
	mm := co.metamethod(a, "__bnot")
	if !mm.IsNil() {
		return co.callMeta1(mm, []Value{a, a}, "bnot")
	}
	co.bitError(a, desc)
	return Nil
}

func (co *Thread) binaryTM(a, b Value, name string) (Value, bool) {
	mm := co.metamethod(a, name)
	if mm.IsNil() {
		mm = co.metamethod(b, name)
	}
	if mm.IsNil() {
		return Nil, false
	}
	return co.callMeta1(mm, []Value{a, b}, strings.TrimPrefix(name, "__")), true
}

func (co *Thread) callMeta1(fn Value, args []Value, name string) Value {
	res := co.callMeta(fn, args, name)
	if len(res) == 0 {
		return Nil
	}
	return res[0]
}

func (co *Thread) callOne(fn Value, args []Value) Value {
	res := co.call(fn, args)
	if len(res) == 0 {
		return Nil
	}
	return res[0]
}

func (co *Thread) length(v Value) Value {
	return co.lengthDesc(v, "")
}

func (co *Thread) lengthDesc(v Value, desc string) Value {
	if v.typ == TString {
		return IntValue(int64(len(v.str)))
	}
	if v.typ == TTable {
		mm := co.metamethod(v, "__len")
		if !mm.IsNil() {
			return co.callMeta1(mm, []Value{v, v}, "len")
		}
		return IntValue(v.Table().RawLen())
	}
	mm := co.metamethod(v, "__len")
	if !mm.IsNil() {
		return co.callMeta1(mm, []Value{v, v}, "len")
	}
	if desc != "" {
		co.runtimeError("attempt to get length of a %s value (%s)", co.errorTypeName(v), desc)
	}
	co.runtimeError("attempt to get length of a %s value", co.errorTypeName(v))
	return Nil
}

func (co *Thread) concat(a, b Value, descA, descB string) Value {
	ok1 := a.typ == TString || a.IsNumber()
	ok2 := b.typ == TString || b.IsNumber()
	if ok1 && ok2 {
		noteAlloc()
		return StringValue(numToStringValue(a) + numToStringValue(b))
	}
	mm := co.metamethod(a, "__concat")
	if mm.IsNil() {
		mm = co.metamethod(b, "__concat")
	}
	if !mm.IsNil() {
		return co.callMeta1(mm, []Value{a, b}, "concat")
	}
	if !ok1 {
		if descA != "" {
			co.runtimeError("attempt to concatenate a %s value (%s)", co.errorTypeName(a), descA)
		}
		co.runtimeError("attempt to concatenate a %s value", co.errorTypeName(a))
	}
	if descB != "" {
		co.runtimeError("attempt to concatenate a %s value (%s)", co.errorTypeName(b), descB)
	}
	co.runtimeError("attempt to concatenate a %s value", co.errorTypeName(b))
	return Nil
}

func (co *Thread) Equal(a, b Value) bool {
	if RawEqual(a, b) {
		return true
	}
	if (a.typ == TTable && b.typ == TTable) || (a.typ == TUserData && b.typ == TUserData) {
		mm := co.metamethod(a, "__eq")
		if mm.IsNil() {
			mm = co.metamethod(b, "__eq")
		}
		if !mm.IsNil() {
			return co.callMeta1(mm, []Value{a, b}, "eq").Truthy()
		}
	}
	return false
}

func (co *Thread) compareError(a, b Value) {
	na, nb := co.errorTypeName(a), co.errorTypeName(b)
	if na == nb {
		co.runtimeError("attempt to compare two %s values", na)
	}
	co.runtimeError("attempt to compare %s with %s", na, nb)
}

func (co *Thread) LessThan(a, b Value) bool {
	if a.IsNumber() && b.IsNumber() {
		return NumLess(a, b)
	}
	if a.typ == TString && b.typ == TString {
		return a.str < b.str
	}
	mm := co.metamethod(a, "__lt")
	if mm.IsNil() {
		mm = co.metamethod(b, "__lt")
	}
	if !mm.IsNil() {
		return co.callMeta1(mm, []Value{a, b}, "lt").Truthy()
	}
	co.compareError(a, b)
	return false
}

func (co *Thread) LessEqual(a, b Value) bool {
	if a.IsNumber() && b.IsNumber() {
		return NumLe(a, b)
	}
	if a.typ == TString && b.typ == TString {
		return a.str <= b.str
	}
	mm := co.metamethod(a, "__le")
	if mm.IsNil() {
		mm = co.metamethod(b, "__le")
	}
	if !mm.IsNil() {
		return co.callMeta1(mm, []Value{a, b}, "le").Truthy()
	}
	// Fall back to not (b < a).
	mm = co.metamethod(a, "__lt")
	if mm.IsNil() {
		mm = co.metamethod(b, "__lt")
	}
	if !mm.IsNil() {
		return !co.callMeta1(mm, []Value{b, a}, "lt").Truthy()
	}
	co.compareError(a, b)
	return false
}

func (co *Thread) getTable(t Value, key Value) Value {
	return co.getTableDesc(t, key, "")
}

func (co *Thread) getTableDesc(t Value, key Value, desc string) Value {
	for loop := 0; loop < 2000; loop++ {
		if t.typ == TTable {
			v := t.Table().RawGet(key)
			if !v.IsNil() {
				return v
			}
			mt := t.Table().meta
			if mt == nil {
				return Nil
			}
			mm := mt.RawGetString("__index")
			if mm.IsNil() {
				return Nil
			}
			if mm.typ == TFunction {
				return co.callMeta1(mm, []Value{t, key}, "index")
			}
			t = mm
			continue
		}
		mm := co.metamethod(t, "__index")
		if mm.IsNil() {
			if desc != "" {
				co.runtimeError("attempt to index a %s value (%s)", co.errorTypeName(t), desc)
			}
			co.typeError(t, "index")
		}
		if mm.typ == TFunction {
			return co.callMeta1(mm, []Value{t, key}, "index")
		}
		t = mm
	}
	co.runtimeError("'__index' chain too long; possible loop")
	return Nil
}

func (co *Thread) setTable(t Value, key, val Value) {
	co.setTableDesc(t, key, val, "")
}

func (co *Thread) setTableDesc(t Value, key, val Value, desc string) {
	for loop := 0; loop < 2000; loop++ {
		if t.typ == TTable {
			tbl := t.Table()
			if tbl.meta != nil {
				mm := tbl.meta.RawGetString("__newindex")
				if !mm.IsNil() {
					if !tbl.RawGet(key).IsNil() {
						tbl.RawSet(key, val)
						return
					}
					if mm.typ == TFunction {
						co.callMeta(mm, []Value{t, key, val}, "newindex")
						return
					}
					t = mm
					continue
				}
			}
			tbl.RawSet(key, val)
			return
		}
		mm := co.metamethod(t, "__newindex")
		if mm.IsNil() {
			if desc != "" {
				co.runtimeError("attempt to index a %s value (%s)", co.errorTypeName(t), desc)
			}
			co.typeError(t, "index")
		}
		if mm.typ == TFunction {
			co.callMeta(mm, []Value{t, key, val}, "newindex")
			return
		}
		t = mm
	}
	co.runtimeError("'__newindex' chain too long; possible loop")
}

func (co *Thread) forError(v Value, what string) {
	co.runtimeError("bad 'for' %s (number expected, got %s)", what, co.errorTypeName(v))
}

func (co *Thread) varargCount(f *Frame) int {
	if f.varargTable == nil {
		return len(f.hiddenVarargs)
	}
	nv := f.varargTable.RawGetString("n")
	if nv.typ != TInt {
		co.errorAtFrame(f, "vararg table has no proper 'n'")
	}
	n := nv.Int()
	if n < 0 || n > math.MaxInt32/2 {
		co.errorAtFrame(f, "vararg table has no proper 'n'")
	}
	return int(n)
}

func (co *Thread) varargValueAt(f *Frame, i int) Value {
	if f.varargTable != nil {
		return f.varargTable.RawGetInt(int64(i + 1))
	}
	if i >= 0 && i < len(f.hiddenVarargs) {
		return f.hiddenVarargs[i]
	}
	return Nil
}

func (co *Thread) forPrep(f *Frame, base int) bool {
	init := f.getLocal(base)
	limit := f.getLocal(base + 1)
	step := f.getLocal(base + 2)
	if init.typ == TInt && step.typ == TInt {
		stepi := step.Int()
		if stepi == 0 {
			co.runtimeError("'for' step is zero")
		}
		lv, ok := co.numberValue(limit)
		if !ok {
			co.forError(limit, "limit")
		}
		var lim int64
		if lv.typ == TInt {
			lim = lv.Int()
		} else {
			lf := lv.Float()
			var tf float64
			if stepi > 0 {
				tf = math.Floor(lf)
			} else {
				tf = math.Ceil(lf)
			}
			if math.IsNaN(lf) {
				return true
			}
			if tf >= 9223372036854775808.0 {
				if stepi < 0 {
					return true
				}
				lim = math.MaxInt64
			} else if tf < -9223372036854775808.0 {
				if stepi > 0 {
					return true
				}
				lim = math.MinInt64
			} else {
				lim = int64(tf)
			}
		}
		if (stepi > 0 && init.Int() > lim) || (stepi < 0 && init.Int() < lim) {
			return true
		}
		var count uint64
		if stepi > 0 {
			count = uint64(lim) - uint64(init.Int())
			if stepi != 1 {
				count /= uint64(stepi)
			}
		} else {
			count = uint64(init.Int()) - uint64(lim)
			count /= uint64(-(stepi + 1)) + 1
		}
		f.locals[base].v = IntValue(int64(count))
		f.locals[base+1].v = IntValue(stepi)
		f.locals[base+2].v = IntValue(init.Int())
		return false
	}
	lv, ok := co.numberValue(limit)
	if !ok {
		co.forError(limit, "limit")
	}
	sv, ok := co.numberValue(step)
	if !ok {
		co.forError(step, "step")
	}
	iv, ok := co.numberValue(init)
	if !ok {
		co.forError(init, "initial value")
	}
	lf, sf, in := toFloat(lv), toFloat(sv), toFloat(iv)
	if sf == 0 {
		co.runtimeError("'for' step is zero")
	}
	if sf <= 0 {
		if !(in >= lf) {
			return true
		}
	} else if !(lf >= in) {
		return true
	}
	f.locals[base].v = FloatValue(lf)
	f.locals[base+1].v = FloatValue(sf)
	f.locals[base+2].v = FloatValue(in)
	return false
}

func (co *Thread) forNext(f *Frame, base int) bool {
	step := f.getLocal(base + 1)
	if step.typ == TInt {
		count := uint64(f.getLocal(base).Int())
		if count > 0 {
			f.locals[base].v = IntValue(int64(count - 1))
			idx := f.getLocal(base+2).Int() + step.Int()
			f.locals[base+2].v = IntValue(idx)
			return true
		}
		return false
	}
	sf := step.Float()
	limit := f.getLocal(base).Float()
	idx := f.getLocal(base+2).Float() + sf
	if (sf > 0 && idx <= limit) || (sf <= 0 && limit <= idx) {
		f.locals[base+2].v = FloatValue(idx)
		return true
	}
	return false
}

var _ = fmt.Sprintf
