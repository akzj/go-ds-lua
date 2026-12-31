package luavm

import (
	"fmt"
)

type declKind uint8

const (
	declLocal declKind = iota
	declGlobal
	declCollective
)

type varInfo struct {
	name     string
	kind     declKind
	attr     string
	slot     int
	captured bool
	hidden   bool
	debugIdx int
}

type blockInfo struct {
	activeLen  int
	entryTBC   int
	firstLabel int
	firstGoto  int
	isLoop     bool
	loop       *loopInfo
}

type loopInfo struct {
	entryTBC    int
	breaks      []int
	hiddenTemps []int
}

type labelInfo struct {
	name        string
	line        int
	pc          int
	activeCount int
	tbcDepth    int
	activeNames []string
}

type pendingGoto struct {
	name        string
	line        int
	jumpPC      int
	activeCount int
	tbcDepth    int
}

type funcCompile struct {
	parent       *funcCompile
	proto        *proto
	active       []*varInfo
	blocks       []*blockInfo
	nextSlot     int
	labels       []*labelInfo
	gotos        []*pendingGoto
	loops        []*loopInfo
	tbcDepth     int
	line         int
	forceLineSet bool
	forceLine    int
	forceHidden  bool
}

type matchKind uint8

const (
	matchNone matchKind = iota
	matchLocal
	matchUpval
	matchGlobal
	matchRootEnv
)

type varMatch struct {
	kind     matchKind
	fn       *funcCompile
	v        *varInfo
	attr     string
	upvalIdx int
}

type varRef struct {
	kind  matchKind
	slot  int
	upval int
	name  string
	attr  string
}

func (r varRef) readOnly() bool {
	return r.attr == "const" || r.attr == "close" || r.attr == "vararg"
}

type compiler struct {
	source   string
	shortSrc string
}

func (c *compiler) errorAt(line int, format string, args ...any) {
	msg := fmt.Sprintf("%s:%d: %s", c.shortSrc, line, fmt.Sprintf(format, args...))
	panic(&LuaError{Value: StringValue(msg)})
}

func (fc *funcCompile) errorAt(line int, format string, args ...any) {
	msg := fmt.Sprintf("%s:%d: %s", fc.proto.shortSrc, line, fmt.Sprintf(format, args...))
	panic(&LuaError{Value: StringValue(msg)})
}

func (fc *funcCompile) setLine(line int) {
	if line > 0 {
		fc.line = line
	}
}

func (fc *funcCompile) emit(op opcode, a, b int) int {
	pc := len(fc.proto.code)
	line := fc.line
	if fc.forceHidden {
		line = -1
	} else if fc.forceLineSet {
		line = fc.forceLine
	}
	fc.proto.code = append(fc.proto.code, instr{op: op, a: int32(a), b: int32(b), line: int32(line)})
	return pc
}

func (fc *funcCompile) withLine(line int, fn func()) {
	prevSet, prevLine := fc.forceLineSet, fc.forceLine
	fc.forceLineSet, fc.forceLine = true, line
	fn()
	fc.forceLineSet, fc.forceLine = prevSet, prevLine
}

func (fc *funcCompile) withHidden(fn func()) {
	prev := fc.forceHidden
	fc.forceHidden = true
	fn()
	fc.forceHidden = prev
}

func (fc *funcCompile) clearTemp(slot int) {
	fc.emitHidden(opLoadNil, 1, 0)
	fc.emitHidden(opSetLocal, slot, 0)
}

// emitHidden emits compiler bookkeeping that should not participate in line
// hooks (line info -1).
func (fc *funcCompile) emitHidden(op opcode, a, b int) int {
	prev := fc.forceHidden
	fc.forceHidden = true
	pc := fc.emit(op, a, b)
	fc.forceHidden = prev
	return pc
}

func (fc *funcCompile) clearTempHidden(slot int) {
	fc.emitHidden(opLoadNil, 1, 0)
	fc.emitHidden(opSetLocal, slot, 0)
}

func (fc *funcCompile) emitJump(op opcode, target int) int {
	return fc.emit(op, target, 0)
}

func (fc *funcCompile) patchJump(pc, target int) {
	fc.proto.code[pc].a = int32(target)
}

type constKey struct {
	typ Type
	num uint64
	str string
}

func (fc *funcCompile) constant(v Value) int {
	var key constKey
	switch v.typ {
	case TNil, TBool, TInt, TFloat:
		key = constKey{typ: v.typ, num: v.num}
	case TString:
		key = constKey{typ: TString, str: v.str}
	default:
		key = constKey{typ: v.typ}
	}
	for i, k := range fc.proto.consts {
		var kk constKey
		switch k.typ {
		case TNil, TBool, TInt, TFloat:
			kk = constKey{typ: k.typ, num: k.num}
		case TString:
			kk = constKey{typ: TString, str: k.str}
		default:
			kk = constKey{typ: k.typ}
		}
		if kk == key {
			return i
		}
	}
	fc.proto.consts = append(fc.proto.consts, v)
	return len(fc.proto.consts) - 1
}

func (fc *funcCompile) newTemp() int {
	slot := fc.nextSlot
	fc.nextSlot++
	return slot
}

func (fc *funcCompile) newLocal(name, attr string, hidden bool) *varInfo {
	if fc.countLocals()+1 > 200 {
		fc.errorAt(fc.line, "too many local variables (limit is 200) in function at line %d", fc.proto.lineDefined)
	}
	v := &varInfo{name: name, kind: declLocal, attr: attr, slot: fc.nextSlot, hidden: hidden, debugIdx: -1}
	fc.nextSlot++
	fc.active = append(fc.active, v)
	return v
}

func (fc *funcCompile) countLocals() int {
	n := 0
	for _, v := range fc.active {
		if v.kind == declLocal {
			n++
		}
	}
	return n
}

func (fc *funcCompile) findUpvalue(name string) int {
	for i := range fc.proto.upvals {
		if fc.proto.upvals[i].name == name {
			return i
		}
	}
	return -1
}

func (fc *funcCompile) findMatch(name string) varMatch {
	for f := fc; f != nil; f = f.parent {
		for i := len(f.active) - 1; i >= 0; i-- {
			v := f.active[i]
			if v.hidden {
				continue
			}
			if v.kind == declLocal && v.name == name {
				return varMatch{kind: matchLocal, fn: f, v: v, attr: v.attr}
			}
			if v.kind == declGlobal && v.name == name {
				return varMatch{kind: matchGlobal, fn: f, attr: v.attr}
			}
		}
		if f.parent == nil && name == "_ENV" {
			return varMatch{kind: matchRootEnv, fn: f, upvalIdx: 0, attr: ""}
		}
	}
	return varMatch{}
}

// captureChain adds upvalues to functions between f and source so that f can
// access a local (or source upvalue) declared in source.
func (fc *funcCompile) captureChain(f, source *funcCompile, name, attr string, sourceVar *varInfo, sourceIsUpval bool, sourceIndex int) int {
	if f == source {
		if sourceIsUpval {
			return sourceIndex
		}
		return sourceVar.slot
	}
	if f.parent == source {
		if idx := f.findUpvalue(name); idx >= 0 {
			return idx
		}
		d := upvalDesc{name: name, attr: attr}
		if len(f.proto.upvals) >= 255 {
			f.errorAt(fc.line, "too many upvalues (limit is 255) in function at line %d", f.proto.lineDefined)
		}
		if sourceIsUpval {
			d.inStack = false
			d.index = sourceIndex
		} else {
			d.inStack = true
			d.index = sourceVar.slot
			sourceVar.captured = true
		}
		f.proto.upvals = append(f.proto.upvals, d)
		return len(f.proto.upvals) - 1
	}
	parentIdx := fc.captureChain(f.parent, source, name, attr, sourceVar, sourceIsUpval, sourceIndex)
	if idx := f.findUpvalue(name); idx >= 0 {
		return idx
	}
	if len(f.proto.upvals) >= 255 {
		f.errorAt(fc.line, "too many upvalues (limit is 255) in function at line %d", f.proto.lineDefined)
	}
	f.proto.upvals = append(f.proto.upvals, upvalDesc{name: name, inStack: false, index: parentIdx, attr: attr})
	return len(f.proto.upvals) - 1
}

func (fc *funcCompile) resolveName(name string) varRef {
	m := fc.findMatch(name)
	switch m.kind {
	case matchLocal:
		if m.v.attr == "vararg" {
			m.fn.proto.varargNeedsTable = true
		}
		if m.fn == fc {
			return varRef{kind: matchLocal, slot: m.v.slot, name: name, attr: m.attr}
		}
		idx := fc.captureChain(fc, m.fn, name, m.attr, m.v, false, 0)
		return varRef{kind: matchUpval, upval: idx, name: name, attr: m.attr}
	case matchGlobal:
		return varRef{kind: matchGlobal, name: name, attr: m.attr}
	case matchRootEnv:
		idx := m.upvalIdx
		if m.fn != fc {
			idx = fc.captureChain(fc, m.fn, name, "", nil, true, m.upvalIdx)
		}
		return varRef{kind: matchUpval, upval: idx, name: name, attr: ""}
	}
	// No explicit or local declaration: apply Lua 5.5's global-default and
	// collective-declaration rules.
	hasNamed := false
	collectiveAttr := ""
	hasCollective := false
	for f := fc; f != nil; f = f.parent {
		for i := len(f.active) - 1; i >= 0; i-- {
			v := f.active[i]
			if v.kind == declCollective && !hasCollective {
				hasCollective = true
				collectiveAttr = v.attr
			} else if v.kind == declGlobal {
				hasNamed = true
			}
		}
		if hasCollective {
			break
		}
	}
	if hasCollective {
		return varRef{kind: matchGlobal, name: name, attr: collectiveAttr}
	}
	if hasNamed {
		fc.errorAt(fc.line, "variable '%s' not declared", name)
	}
	return varRef{kind: matchGlobal, name: name, attr: ""}
}

func (fc *funcCompile) resolveEnv(targetName string) varRef {
	m := fc.findMatch("_ENV")
	switch m.kind {
	case matchLocal:
		if m.v.attr == "vararg" {
			m.fn.proto.varargNeedsTable = true
		}
		if m.fn == fc {
			return varRef{kind: matchLocal, slot: m.v.slot, name: "_ENV", attr: m.attr}
		}
		idx := fc.captureChain(fc, m.fn, "_ENV", m.attr, m.v, false, 0)
		return varRef{kind: matchUpval, upval: idx, name: "_ENV", attr: m.attr}
	case matchRootEnv:
		idx := m.upvalIdx
		if m.fn != fc {
			idx = fc.captureChain(fc, m.fn, "_ENV", "", nil, true, m.upvalIdx)
		}
		return varRef{kind: matchUpval, upval: idx, name: "_ENV", attr: ""}
	case matchGlobal:
		fc.errorAt(fc.line, "_ENV is global when accessing variable '%s'", targetName)
	}
	fc.errorAt(fc.line, "_ENV is global when accessing a variable")
	return varRef{}
}

func (fc *funcCompile) beginBlock(isLoop bool) *blockInfo {
	b := &blockInfo{
		activeLen:  len(fc.active),
		entryTBC:   fc.tbcDepth,
		firstLabel: len(fc.labels),
		firstGoto:  len(fc.gotos),
		isLoop:     isLoop,
	}
	fc.blocks = append(fc.blocks, b)
	if isLoop {
		b.loop = &loopInfo{entryTBC: fc.tbcDepth}
		fc.loops = append(fc.loops, b.loop)
	}
	return b
}

func (fc *funcCompile) endBlock() {
	b := fc.blocks[len(fc.blocks)-1]
	// Close direct to-be-closed variables of this block on normal exit.
	if n := fc.tbcDepth - b.entryTBC; n > 0 {
		fc.emitHidden(opCloseTBC, n, 0)
		fc.tbcDepth -= n
	}
	for len(fc.active) > b.activeLen {
		v := fc.active[len(fc.active)-1]
		fc.active = fc.active[:len(fc.active)-1]
		if v.kind == declLocal && !v.captured && !v.hidden {
			fc.clearTemp(v.slot)
		}
		if !v.hidden && v.debugIdx >= 0 {
			fc.proto.locals[v.debugIdx].endPC = len(fc.proto.code)
		}
	}
	out := fc.gotos[:b.firstGoto]
	for _, g := range fc.gotos[b.firstGoto:] {
		var target *labelInfo
		for i := b.firstLabel; i < len(fc.labels); i++ {
			if fc.labels[i].name == g.name {
				target = fc.labels[i]
				break
			}
		}
		if target == nil {
			g.activeCount = b.activeLen
			out = append(out, g)
			continue
		}
		if g.activeCount < target.activeCount {
			varName := "?"
			if g.activeCount < len(target.activeNames) {
				varName = target.activeNames[g.activeCount]
				if varName == "" {
					varName = "*"
				}
			}
			fc.errorAt(g.line, "<goto %s> at line %d jumps into the scope of '%s'", g.name, g.line, varName)
		}
		closeCount := g.tbcDepth - target.tbcDepth
		if closeCount > 0 {
			fc.proto.code[g.jumpPC].op = opCloseTBC
			fc.proto.code[g.jumpPC].a = int32(closeCount)
			fc.proto.code[g.jumpPC].b = 0
			fc.proto.code[g.jumpPC+1].op = opJump
			fc.proto.code[g.jumpPC+1].a = int32(target.pc)
			fc.proto.code[g.jumpPC+1].b = 0
		} else {
			fc.proto.code[g.jumpPC].op = opJump
			fc.proto.code[g.jumpPC].a = int32(target.pc)
		}
	}
	fc.gotos = out
	fc.labels = fc.labels[:b.firstLabel]
	if b.isLoop {
		for _, p := range b.loop.breaks {
			fc.patchJump(p, len(fc.proto.code))
		}
		fc.loops = fc.loops[:len(fc.loops)-1]
	}
	fc.blocks = fc.blocks[:len(fc.blocks)-1]
}

func (fc *funcCompile) addLocalDebug(v *varInfo, startPC int) {
	v.debugIdx = len(fc.proto.locals)
	hidden := v.hidden
	fc.proto.locals = append(fc.proto.locals, localDebug{name: v.name, slot: v.slot, startPC: startPC, endPC: -1, hidden: hidden})
}

func (fc *funcCompile) checkAssignable(ref varRef, line int) {
	if ref.readOnly() {
		fc.errorAt(line, "attempt to assign to const variable '%s'", ref.name)
	}
}

func (fc *funcCompile) readVar(ref varRef) {
	switch ref.kind {
	case matchLocal:
		fc.emit(opGetLocal, ref.slot, 0)
	case matchUpval:
		fc.emit(opGetUpval, ref.upval, 0)
	default:
		fc.errorAt(fc.line, "internal: cannot read variable kind")
	}
}

func (fc *funcCompile) writeVar(ref varRef) {
	switch ref.kind {
	case matchLocal:
		fc.emit(opSetLocal, ref.slot, 0)
	case matchUpval:
		fc.emit(opSetUpval, ref.upval, 0)
	default:
		fc.errorAt(fc.line, "internal: cannot write variable kind")
	}
}

func (fc *funcCompile) loadConst(v Value) {
	fc.emit(opLoadK, fc.constant(v), 0)
}

func isMultiExpr(e expr) bool {
	switch e.(type) {
	case *CallExpr, *MethodCallExpr, *VarargExpr:
		return true
	}
	return false
}

func isSimpleDeferred(e expr) bool {
	switch x := e.(type) {
	case *NilExpr, *BoolExpr, *IntExpr, *FloatExpr, *StringExpr, *NameExpr:
		return true
	case *IndexExpr:
		if _, ok := x.Table.(*NameExpr); !ok {
			return false
		}
		switch x.Key.(type) {
		case *StringExpr, *IntExpr, *FloatExpr, *NameExpr:
			return true
		}
	}
	return false
}

func exprEndLine(e expr) int {
	switch x := e.(type) {
	case *BinaryExpr:
		return exprEndLine(x.R)
	case *UnaryExpr:
		return exprEndLine(x.X)
	case *ParenExpr:
		if x.EndLine > 0 {
			return x.EndLine
		}
		return x.Line
	default:
		return e.ExprLine()
	}
}

// isOwnVarargParam reports whether name currently resolves to the named
// vararg table parameter of the function being compiled. Such reads can use
// OP_VARARGINDEX, allowing the runtime to avoid materializing a table.
func (fc *funcCompile) isOwnVarargParam(name string) bool {
	for i := len(fc.active) - 1; i >= 0; i-- {
		v := fc.active[i]
		if v.hidden {
			continue
		}
		if v.name == name {
			if v.kind == declLocal {
				return v.attr == "vararg"
			}
			if v.kind == declGlobal {
				return false
			}
		}
	}
	return false
}

// exprDesc returns Lua-style variable information for an operand, used in
// runtime error messages ("local 'x'", "field 'huge'", ...).
func (fc *funcCompile) exprDesc(e expr) string {
	switch x := e.(type) {
	case *NameExpr:
		ref := fc.resolveName(x.Name)
		switch ref.kind {
		case matchLocal:
			return "local '" + x.Name + "'"
		case matchUpval:
			return "upvalue '" + x.Name + "'"
		case matchGlobal:
			return "global '" + x.Name + "'"
		}
	case *IndexExpr:
		if k, ok := x.Key.(*StringExpr); ok {
			return "field '" + k.Value + "'"
		}
	case *StringExpr:
		return "constant '" + x.Value + "'"
	}
	return ""
}

// annotateFunctionNames gives anonymous function expressions a useful debug
// name based on the variable or field they are being assigned to. Lua derives
// such names from the call site; this definition-site hint covers the common
// cases (and is what debug.getinfo reports while the function is active).
func annotateFunctionNames(values []expr, names []string, whatFor func(int) string) {
	for i := 0; i < len(values) && i < len(names); i++ {
		if f, ok := values[i].(*FunctionExpr); ok && f.Name == "" && names[i] != "" {
			f.Name = names[i]
			f.NameWhat = whatFor(i)
			if f.NameWhat == "" {
				f.NameWhat = "local"
			}
		}
	}
}

func (fc *funcCompile) compileExpr(e expr) {
	fc.setLine(e.ExprLine())
	switch x := e.(type) {
	case *NilExpr:
		fc.emit(opLoadNil, 1, 0)
	case *BoolExpr:
		if x.Value {
			fc.emit(opLoadTrue, 0, 0)
		} else {
			fc.emit(opLoadFalse, 0, 0)
		}
	case *IntExpr:
		fc.loadConst(IntValue(x.Value))
	case *FloatExpr:
		fc.loadConst(FloatValue(x.Value))
	case *StringExpr:
		fc.loadConst(StringValue(x.Value))
	case *VarargExpr:
		fc.emit(opVararg, 1, 0)
	case *NameExpr:
		ref := fc.resolveName(x.Name)
		if ref.kind == matchGlobal {
			env := fc.resolveEnv(x.Name)
			fc.readVar(env)
			fc.loadConst(StringValue(x.Name))
			fc.emit(opGetTable, 0, 0)
		} else {
			fc.readVar(ref)
		}
	case *ParenExpr:
		fc.compileExpr(x.X)
	case *UnaryExpr:
		desc := fc.exprDesc(x.X)
		fc.compileExpr(x.X)
		fc.setLine(x.Line)
		switch x.Op {
		case "not":
			fc.emit(opNot, 0, 0)
		case "-":
			pc := fc.emit(opUnm, 0, 0)
			fc.proto.code[pc].aName = desc
		case "~":
			pc := fc.emit(opBNot, 0, 0)
			fc.proto.code[pc].aName = desc
		case "#":
			pc := fc.emit(opLen, 0, 0)
			fc.proto.code[pc].aName = desc
		}
	case *BinaryExpr:
		fc.compileBinary(x)
	case *IndexExpr:
		if ne, ok := x.Table.(*NameExpr); ok && fc.isOwnVarargParam(ne.Name) {
			fc.compileExpr(x.Key)
			fc.emit(opVarargIndex, 0, 0)
		} else {
			td := fc.exprDesc(x.Table)
			kd := fc.exprDesc(x.Key)
			fc.compileExpr(x.Table)
			fc.compileExpr(x.Key)
			pc := fc.emit(opGetTable, 0, 0)
			fc.proto.code[pc].aName = td
			fc.proto.code[pc].bName = kd
		}
	case *CallExpr:
		fc.compileCallExpr(x.Func, x.Args, 1, x.Line)
	case *MethodCallExpr:
		fc.compileMethodCall(x, 1)
	case *FunctionExpr:
		idx := fc.compileFunction(x, "")
		fc.setLine(x.EndLine)
		fc.emit(opClosure, idx, 0)
	case *TableExpr:
		fc.compileTable(x)
	default:
		fc.errorAt(e.ExprLine(), "internal: unknown expression")
	}
}

func (fc *funcCompile) compileBinary(x *BinaryExpr) {
	switch x.Op {
	case "and":
		fc.compileExpr(x.L)
		j := fc.emitJump(opJumpIfFalseKeep, 0)
		fc.emit(opPop, 1, 0)
		fc.compileExpr(x.R)
		fc.patchJump(j, len(fc.proto.code))
		return
	case "or":
		fc.compileExpr(x.L)
		j := fc.emitJump(opJumpIfTrueKeep, 0)
		fc.emit(opPop, 1, 0)
		fc.compileExpr(x.R)
		fc.patchJump(j, len(fc.proto.code))
		return
	}
	da := fc.exprDesc(x.L)
	db := fc.exprDesc(x.R)
	if isSimpleDeferred(x.L) {
		// Lua defers code for simple operands until the operator is read.
		fc.withLine(x.Line, func() { fc.compileExpr(x.L) })
	} else {
		fc.compileExpr(x.L)
	}
	fc.compileExpr(x.R)
	fc.setLine(x.Line)
	var op opcode
	switch x.Op {
	case "+":
		op = opAdd
	case "-":
		op = opSub
	case "*":
		op = opMul
	case "/":
		op = opDiv
	case "//":
		op = opIDiv
	case "%":
		op = opMod
	case "^":
		op = opPow
	case "&":
		op = opBAnd
	case "|":
		op = opBOr
	case "~":
		op = opBXor
	case "<<":
		op = opShl
	case ">>":
		op = opShr
	case "..":
		op = opConcat
	case "==":
		op = opEq
	case "~=":
		op = opNe
	case "<":
		op = opLt
	case "<=":
		op = opLe
	case ">":
		op = opGt
	case ">=":
		op = opGe
	default:
		fc.errorAt(x.Line, "internal: unknown binary operator")
	}
	if op == opConcat {
		pc := fc.emit(op, 2, 0)
		fc.proto.code[pc].aName = da
		fc.proto.code[pc].bName = db
	} else {
		pc := fc.emit(op, 0, 0)
		fc.proto.code[pc].aName = da
		fc.proto.code[pc].bName = db
	}
}

// compileArgs emits function-call arguments after the function (and implicit
// self, if any) is on the stack, then emits the call itself. wanted is the
// number of results, or -1 for all results.
func (fc *funcCompile) compileArgs(args []expr, extraNargs int, wanted int, funcDesc string, line int) {
	if extraNargs+len(args)+1 > 255 {
		fc.errorAt(line, "too many registers (limit is 255)")
	}
	if len(args) > 0 && isMultiExpr(args[len(args)-1]) {
		for i := 0; i < len(args)-1; i++ {
			fc.compileExpr(args[i])
		}
		fc.emit(opMark, 0, 0)
		fc.compileMultiAll(args[len(args)-1])
		// The marker records the stack position after the function and all
		// fixed arguments. Encode how many fixed arguments precede it so the
		// runtime can find the function below them.
		fc.setLine(line)
		pc := fc.emit(opCallMark, extraNargs+len(args)-1, wanted)
		fc.proto.code[pc].aName = funcDesc
		return
	}
	for _, a := range args {
		fc.compileExpr(a)
	}
	fc.setLine(line)
	pc := fc.emit(opCall, extraNargs+len(args), wanted)
	fc.proto.code[pc].aName = funcDesc
}

func (fc *funcCompile) compileTailArgs(args []expr, extraNargs int, funcDesc string, line int) {
	if extraNargs+len(args)+1 > 255 {
		fc.errorAt(line, "too many registers (limit is 255)")
	}
	if len(args) > 0 && isMultiExpr(args[len(args)-1]) {
		for i := 0; i < len(args)-1; i++ {
			fc.compileExpr(args[i])
		}
		fc.emit(opMark, 0, 0)
		fc.compileMultiAll(args[len(args)-1])
		fc.setLine(line)
		pc := fc.emit(opTailCallMark, extraNargs+len(args)-1, 0)
		fc.proto.code[pc].aName = funcDesc
		return
	}
	for _, a := range args {
		fc.compileExpr(a)
	}
	fc.setLine(line)
	pc := fc.emit(opTailCall, extraNargs+len(args), 0)
	fc.proto.code[pc].aName = funcDesc
}

func (fc *funcCompile) compileTailCall(e expr) {
	switch x := e.(type) {
	case *CallExpr:
		desc := fc.exprDesc(x.Func)
		fc.compileExpr(x.Func)
		fc.compileTailArgs(x.Args, 0, desc, x.Line)
	case *MethodCallExpr:
		objDesc := fc.exprDesc(x.Obj)
		fc.compileExpr(x.Obj)
		fc.emit(opDup, 0, 0)
		fc.loadConst(StringValue(x.Method))
		pc := fc.emit(opGetTable, 0, 0)
		fc.proto.code[pc].aName = objDesc
		fc.emit(opSwap, 0, 0)
		desc := "method '" + x.Method + "'"
		if fc.nextSlot > 255 {
			desc = "field '" + x.Method + "'"
		}
		fc.compileTailArgs(x.Args, 1, desc, x.Line)
	}
}

func (fc *funcCompile) compileCallExpr(fn expr, args []expr, wanted int, line int) {
	desc := fc.exprDesc(fn)
	fc.compileExpr(fn)
	fc.compileArgs(args, 0, wanted, desc, line)
}

func (fc *funcCompile) compileMethodCall(x *MethodCallExpr, wanted int) {
	objDesc := fc.exprDesc(x.Obj)
	fc.compileExpr(x.Obj)
	fc.emit(opDup, 0, 0)
	fc.loadConst(StringValue(x.Method))
	pc := fc.emit(opGetTable, 0, 0)
	fc.proto.code[pc].aName = objDesc
	// Method calls pass the receiver as an implicit first argument. The call
	// convention expects [function, arguments...], so swap the fetched method
	// (top) with the receiver (below it).
	fc.emit(opSwap, 0, 0)
	desc := "method '" + x.Method + "'"
	if fc.nextSlot > 255 {
		desc = "field '" + x.Method + "'"
	}
	fc.compileArgs(x.Args, 1, wanted, desc, x.Line)
}

func (fc *funcCompile) compileMultiAll(e expr) {
	fc.setLine(e.ExprLine())
	switch x := e.(type) {
	case *CallExpr:
		fc.compileCallExpr(x.Func, x.Args, -1, x.Line)
	case *MethodCallExpr:
		fc.compileMethodCall(x, -1)
	case *VarargExpr:
		fc.emit(opVarargAll, 0, 0)
	default:
		fc.compileExpr(e)
	}
}

// compileMultiFixed compiles an expression that may return multiple values
// into exactly wanted results. It is only used for multi-result expressions.
func (fc *funcCompile) compileMultiFixed(e expr, wanted int) {
	fc.setLine(e.ExprLine())
	switch x := e.(type) {
	case *CallExpr:
		fc.compileCallExpr(x.Func, x.Args, wanted, x.Line)
	case *MethodCallExpr:
		fc.compileMethodCall(x, wanted)
	case *VarargExpr:
		if wanted == 0 {
			// Producing no values is a no-op.
		} else {
			fc.emit(opVararg, wanted, 0)
		}
	default:
		if wanted <= 0 {
			fc.compileExpr(e)
			fc.emit(opPop, 1, 0)
		} else {
			fc.compileExpr(e)
			if wanted > 1 {
				fc.emit(opLoadNil, wanted-1, 0)
			}
		}
	}
}

// compileExprListFixed compiles an expression list with adjustment to exactly
// n values on the stack.
func (fc *funcCompile) compileExprListFixed(list []expr, n int) {
	if n < 0 {
		n = 0
	}
	if len(list) == 0 {
		if n > 0 {
			fc.emit(opLoadNil, n, 0)
		}
		return
	}
	if len(list) > n {
		for i := 0; i < n; i++ {
			fc.compileExpr(list[i])
		}
		for i := n; i < len(list); i++ {
			last := i == len(list)-1
			if last {
				fc.compileMultiFixed(list[i], 0)
			} else {
				fc.compileExpr(list[i])
				fc.emit(opPop, 1, 0)
			}
		}
		return
	}
	for i := 0; i < len(list)-1; i++ {
		fc.compileExpr(list[i])
	}
	last := list[len(list)-1]
	wanted := n - (len(list) - 1)
	if isMultiExpr(last) {
		fc.compileMultiFixed(last, wanted)
	} else {
		fc.compileExpr(last)
		if wanted > 1 {
			fc.emit(opLoadNil, wanted-1, 0)
		}
	}
	// The formula above already pads non-multi expressions. For a multi
	// expression, compiled CALL/VARARG instructions pad or truncate to the
	// requested count.
}

// compileAllExprListFixed returns n values on the stack, including nil
// padding and evaluation of extra expressions for side effects.
func (fc *funcCompile) evalListToTempSlots(list []expr, slots []int) {
	fc.compileExprListFixed(list, len(slots))
	for i := len(slots) - 1; i >= 0; i-- {
		fc.emitHidden(opNewCell, slots[i], 0)
		fc.emitHidden(opSetLocal, slots[i], 0)
	}
}

func (fc *funcCompile) evalListToTemps(list []expr, n int) []int {
	slots := make([]int, n)
	for i := range slots {
		slots[i] = fc.newTemp()
	}
	fc.evalListToTempSlots(list, slots)
	return slots
}

func (fc *funcCompile) compileTable(x *TableExpr) {
	for i := range x.Fields {
		f := &x.Fields[i]
		if fn, ok := f.Value.(*FunctionExpr); ok && fn.Name == "" {
			if f.Kind == 1 {
				fn.Name = f.Name
				fn.NameWhat = "field"
			} else if f.Kind == 2 {
				if k, ok := f.Key.(*StringExpr); ok {
					fn.Name = k.Value
					fn.NameWhat = "field"
				}
			}
		}
	}
	narr, nrec := 0, 0
	for i := range x.Fields {
		if x.Fields[i].Kind == 0 {
			narr++
		} else {
			nrec++
		}
	}
	fc.emit(opNewTable, narr, nrec)
	arrayIndex := 1
	for i, f := range x.Fields {
		fc.setLine(f.Value.ExprLine())
		switch f.Kind {
		case 0:
			lastMulti := i == len(x.Fields)-1 && isMultiExpr(f.Value)
			if lastMulti {
				fc.emit(opMark, 0, 0)
				fc.compileMultiAll(f.Value)
				fc.emit(opSetArrayMark, arrayIndex, 0)
				arrayIndex++ // no further fields follow
			} else {
				fc.compileExpr(f.Value)
				fc.emit(opSetArray, arrayIndex, 0)
				arrayIndex++
			}
		case 1:
			fc.loadConst(StringValue(f.Name))
			fc.compileExpr(f.Value)
			fc.emit(opSetTableKeep, 0, 0)
		case 2:
			fc.compileExpr(f.Key)
			fc.compileExpr(f.Value)
			fc.emit(opSetTableKeep, 0, 0)
		}
	}
}

func (fc *funcCompile) evalToTemp(e expr) int {
	slot := fc.newTemp()
	fc.compileExpr(e)
	fc.emitHidden(opNewCell, slot, 0)
	fc.emitHidden(opSetLocal, slot, 0)
	return slot
}

func (fc *funcCompile) storeTopToTemp(slot int) {
	fc.emitHidden(opNewCell, slot, 0)
	fc.emitHidden(opSetLocal, slot, 0)
}

func (fc *funcCompile) compileBlock(b *Block) {
	if b == nil {
		return
	}
	for _, s := range b.Stmts {
		if s != nil {
			fc.compileStmt(s)
		}
	}
}

type assignTarget struct {
	ref       varRef
	kind      int // 0 local/upvalue, 1 global, 2 indexed
	tableTemp int
	keyTemp   int
	keyName   string
	tableDesc string
	keyDesc   string
}

func (fc *funcCompile) compileAssign(stmt *AssignStmt) {
	targets := make([]assignTarget, 0, len(stmt.LHS))
	for _, lhs := range stmt.LHS {
		fc.setLine(lhs.ExprLine())
		switch x := lhs.(type) {
		case *NameExpr:
			ref := fc.resolveName(x.Name)
			fc.checkAssignable(ref, lhs.ExprLine())
			if ref.kind == matchGlobal {
				env := fc.resolveEnv(x.Name)
				envTemp := fc.newTemp()
				fc.withHidden(func() { fc.readVar(env) })
				fc.storeTopToTemp(envTemp)
				targets = append(targets, assignTarget{ref: ref, kind: 1, tableTemp: envTemp, keyName: x.Name})
			} else {
				targets = append(targets, assignTarget{ref: ref})
			}
		case *IndexExpr:
			tableDesc := fc.exprDesc(x.Table)
			keyDesc := fc.exprDesc(x.Key)
			tableTemp := fc.evalToTemp(x.Table)
			keyTemp := fc.evalToTemp(x.Key)
			targets = append(targets, assignTarget{ref: varRef{name: "indexed"}, kind: 2, tableTemp: tableTemp, keyTemp: keyTemp, tableDesc: tableDesc, keyDesc: keyDesc})
		default:
			fc.errorAt(lhs.ExprLine(), "syntax error")
		}
	}
	for i := 0; i < len(stmt.RHS) && i < len(targets); i++ {
		fn, ok := stmt.RHS[i].(*FunctionExpr)
		if !ok {
			continue
		}
		switch lhs := stmt.LHS[i].(type) {
		case *NameExpr:
			fn.Name = lhs.Name
			if targets[i].kind == 1 {
				fn.NameWhat = "global"
			} else if targets[i].ref.kind == matchUpval {
				fn.NameWhat = "upvalue"
			} else {
				fn.NameWhat = "local"
			}
		case *IndexExpr:
			if fn.NameWhat != "method" {
				if k, ok := lhs.Key.(*StringExpr); ok {
					fn.Name = k.Value
					fn.NameWhat = "field"
				}
			}
		}
	}
	valueTemps := fc.evalListToTemps(stmt.RHS, len(targets))
	rhsEnd := stmt.Line
	if len(stmt.RHS) > 0 {
		rhsEnd = exprEndLine(stmt.RHS[len(stmt.RHS)-1])
	}
	// Lua performs the stores of a multiple assignment from right to left.
	for i := len(targets) - 1; i >= 0; i-- {
		t := targets[i]
		fc.setLine(rhsEnd)
		switch t.kind {
		case 0:
			fc.emitHidden(opGetLocal, valueTemps[i], 0)
			fc.writeVar(t.ref)
		case 1:
			fc.withHidden(func() {
				fc.emit(opGetLocal, t.tableTemp, 0)
				fc.loadConst(StringValue(t.keyName))
				fc.emit(opGetLocal, valueTemps[i], 0)
			})
			fc.emit(opSetTable, 0, 0)
		case 2:
			fc.withHidden(func() {
				fc.emit(opGetLocal, t.tableTemp, 0)
				fc.emit(opGetLocal, t.keyTemp, 0)
				fc.emit(opGetLocal, valueTemps[i], 0)
			})
			pc := fc.emit(opSetTable, 0, 0)
			fc.proto.code[pc].aName = t.tableDesc
			fc.proto.code[pc].bName = t.keyDesc
		}
	}
	for _, t := range targets {
		switch t.kind {
		case 1:
			fc.clearTemp(t.tableTemp)
		case 2:
			fc.clearTemp(t.tableTemp)
			fc.clearTemp(t.keyTemp)
		}
	}
	for _, slot := range valueTemps {
		fc.clearTemp(slot)
	}
}

func (fc *funcCompile) compileLocal(stmt *LocalStmt) {
	fc.setLine(stmt.Line)
	closeCount := 0
	for _, n := range stmt.Names {
		if n.Attrib == "close" {
			closeCount++
		}
	}
	if closeCount > 1 {
		fc.errorAt(stmt.Line, "multiple to-be-closed variables in local list")
	}
	n := len(stmt.Names)
	if fc.countLocals()+n > 200 {
		fc.errorAt(stmt.Line, "too many local variables (limit is 200) in function at line %d", fc.proto.lineDefined)
	}
	slots := make([]int, n)
	for i := range slots {
		slots[i] = fc.newTemp()
	}
	if stmt.HasInit {
		names := make([]string, len(stmt.Names))
		for i, n := range stmt.Names {
			names[i] = n.Name
		}
		annotateFunctionNames(stmt.Values, names, func(int) string { return "local" })
		fc.compileExprListFixed(stmt.Values, n)
	} else {
		fc.emit(opLoadNil, n, 0)
	}
	startPC := len(fc.proto.code)
	for i := n - 1; i >= 0; i-- {
		fc.emitHidden(opNewCell, slots[i], 0)
		fc.emitHidden(opSetLocal, slots[i], 0)
	}
	for i, name := range stmt.Names {
		v := &varInfo{name: name.Name, kind: declLocal, attr: name.Attrib, slot: slots[i], debugIdx: -1}
		fc.active = append(fc.active, v)
		fc.addLocalDebug(v, startPC)
	}
	for i, name := range stmt.Names {
		if name.Attrib == "close" {
			fc.emit(opTBC, slots[i], fc.constant(StringValue(name.Name)))
			fc.tbcDepth++
		}
	}
}

func (fc *funcCompile) compileLocalFunction(stmt *LocalFunctionStmt) {
	fc.setLine(stmt.Func.EndLine)
	slot := fc.newTemp()
	v := &varInfo{name: stmt.Name, kind: declLocal, slot: slot, debugIdx: -1}
	if fc.countLocals()+1 > 200 {
		fc.errorAt(stmt.Line, "too many local variables (limit is 200) in function at line %d", fc.proto.lineDefined)
	}
	fc.active = append(fc.active, v)
	fc.emit(opNewCell, slot, 0)
	idx := fc.compileFunction(stmt.Func, stmt.Name)
	fc.emit(opClosure, idx, 0)
	fc.emitHidden(opSetLocal, slot, 0)
	fc.addLocalDebug(v, len(fc.proto.code))
}

func (fc *funcCompile) declareGlobal(name, attr string) {
	fc.active = append(fc.active, &varInfo{name: name, kind: declGlobal, attr: attr, debugIdx: -1})
}

func (fc *funcCompile) emitGlobalCheckAndSet(name string, envTemp, valTemp int, line int) {
	fc.setLine(line)
	fc.emit(opGetLocal, envTemp, 0)
	fc.loadConst(StringValue(name))
	fc.emit(opGetTable, 0, 0)
	j := fc.emitJump(opJumpIfNil, 0)
	fc.emit(opErrGlobal, fc.constant(StringValue(name)), 0)
	fc.patchJump(j, len(fc.proto.code))
	fc.emit(opGetLocal, envTemp, 0)
	fc.loadConst(StringValue(name))
	fc.emit(opGetLocal, valTemp, 0)
	fc.emit(opSetTable, 0, 0)
}

func (fc *funcCompile) compileGlobal(stmt *GlobalStmt) {
	fc.setLine(stmt.Line)
	if stmt.Star {
		fc.active = append(fc.active, &varInfo{kind: declCollective, attr: stmt.Attrib, debugIdx: -1})
		return
	}
	if !stmt.HasInit {
		for _, name := range stmt.Names {
			fc.declareGlobal(name.Name, name.Attrib)
		}
		return
	}
	envTemp := fc.newTemp()
	env := fc.resolveEnv(stmt.Names[0].Name)
	fc.readVar(env)
	fc.storeTopToTemp(envTemp)
	names := make([]string, len(stmt.Names))
	for i, n := range stmt.Names {
		names[i] = n.Name
	}
	annotateFunctionNames(stmt.Values, names, func(int) string { return "global" })
	valueTemps := fc.evalListToTemps(stmt.Values, len(stmt.Names))
	for _, name := range stmt.Names {
		fc.declareGlobal(name.Name, name.Attrib)
	}
	for i := len(stmt.Names) - 1; i >= 0; i-- {
		fc.emitGlobalCheckAndSet(stmt.Names[i].Name, envTemp, valueTemps[i], stmt.Line)
	}
	fc.clearTemp(envTemp)
	for _, slot := range valueTemps {
		fc.clearTemp(slot)
	}
}

func (fc *funcCompile) compileGlobalFunction(stmt *GlobalFunctionStmt) {
	fc.setLine(stmt.Line)
	fc.declareGlobal(stmt.Name, "")
	envTemp := fc.newTemp()
	env := fc.resolveEnv(stmt.Name)
	fc.readVar(env)
	fc.storeTopToTemp(envTemp)
	idx := fc.compileFunction(stmt.Func, stmt.Name)
	fc.emit(opClosure, idx, 0)
	fc.storeTopToTemp(fc.newTemp())
	// The temporary just allocated is the last slot in the function; recover it
	// by storing it explicitly rather than trying to infer it.
	valTemp := fc.nextSlot - 1
	fc.emitGlobalCheckAndSet(stmt.Name, envTemp, valTemp, stmt.Line)
	fc.clearTemp(envTemp)
	fc.clearTemp(valTemp)
}

func (fc *funcCompile) compileReturn(stmt *ReturnStmt) {
	fc.setLine(stmt.Line)
	if len(stmt.Values) == 0 {
		fc.emit(opReturn, 0, 0)
		return
	}
	if len(stmt.Values) > 254 {
		fc.errorAt(stmt.Line, "too many returns")
	}
	if len(stmt.Values) == 1 && fc.tbcDepth == 0 {
		switch stmt.Values[0].(type) {
		case *CallExpr, *MethodCallExpr:
			fc.compileTailCall(stmt.Values[0])
			return
		}
	}
	for i := 0; i < len(stmt.Values)-1; i++ {
		fc.compileExpr(stmt.Values[i])
	}
	last := stmt.Values[len(stmt.Values)-1]
	if isMultiExpr(last) {
		fc.compileMultiAll(last)
	} else {
		fc.compileExpr(last)
	}
	fc.emit(opReturnAll, 0, 0)
}

func (fc *funcCompile) compileBreak(line int) {
	fc.setLine(line)
	if len(fc.loops) == 0 {
		fc.errorAt(line, "break outside loop")
	}
	loop := fc.loops[len(fc.loops)-1]
	if n := fc.tbcDepth - loop.entryTBC; n > 0 {
		fc.emit(opCloseTBC, n, 0)
	}
	for _, slot := range loop.hiddenTemps {
		fc.clearTempHidden(slot)
	}
	p := fc.emitJump(opJump, -1)
	loop.breaks = append(loop.breaks, p)
}

func (fc *funcCompile) compileGoto(stmt *GotoStmt) {
	fc.setLine(stmt.Line)
	jp := fc.emitJump(opJump, -1)
	fc.emit(opCloseTBC, 0, 0) // placeholder, kept dead unless a close is needed
	g := &pendingGoto{name: stmt.Name, line: stmt.Line, jumpPC: jp, activeCount: len(fc.active), tbcDepth: fc.tbcDepth}
	fc.gotos = append(fc.gotos, g)
}

func (fc *funcCompile) compileLabel(stmt *LabelStmt) {
	fc.setLine(stmt.Line)
	for _, l := range fc.labels {
		if l.name == stmt.Name {
			fc.errorAt(stmt.Line, "label '%s' already defined on line %d", stmt.Name, l.line)
		}
	}
	names := make([]string, len(fc.active))
	for i, v := range fc.active {
		if v.kind == declCollective {
			names[i] = "*"
		} else {
			names[i] = v.name
		}
	}
	l := &labelInfo{name: stmt.Name, line: stmt.Line, pc: len(fc.proto.code), activeCount: len(fc.active), tbcDepth: fc.tbcDepth, activeNames: names}
	if stmt.Last && len(fc.blocks) > 0 {
		b := fc.blocks[len(fc.blocks)-1]
		l.activeCount = b.activeLen
		l.tbcDepth = b.entryTBC
		if len(l.activeNames) > b.activeLen {
			l.activeNames = l.activeNames[:b.activeLen]
		}
	}
	fc.labels = append(fc.labels, l)
}

func (fc *funcCompile) compileIf(stmt *IfStmt) {
	fc.setLine(stmt.Line)
	var endJumps []int
	fc.compileExpr(stmt.Cond)
	fail := fc.emitJump(opJumpIfFalse, 0)
	fc.beginBlock(false)
	fc.compileBlock(stmt.Then)
	fc.endBlock()
	if len(stmt.ElseIfs) > 0 || stmt.Else != nil {
		endJumps = append(endJumps, fc.emitJump(opJump, 0))
	}
	fc.patchJump(fail, len(fc.proto.code))
	for idx, ei := range stmt.ElseIfs {
		fc.setLine(ei.Line)
		fc.compileExpr(ei.Cond)
		fail = fc.emitJump(opJumpIfFalse, 0)
		fc.beginBlock(false)
		fc.compileBlock(ei.Body)
		fc.endBlock()
		if idx < len(stmt.ElseIfs)-1 || stmt.Else != nil {
			endJumps = append(endJumps, fc.emitJump(opJump, 0))
		}
		fc.patchJump(fail, len(fc.proto.code))
	}
	if stmt.Else != nil {
		fc.beginBlock(false)
		fc.compileBlock(stmt.Else)
		fc.endBlock()
	}
	for _, j := range endJumps {
		fc.patchJump(j, len(fc.proto.code))
	}
}

func (fc *funcCompile) compileWhile(stmt *WhileStmt) {
	fc.setLine(stmt.Line)
	fc.beginBlock(true)
	start := len(fc.proto.code)
	fc.compileExpr(stmt.Cond)
	exit := fc.emitJump(opJumpIfFalse, 0)
	fc.beginBlock(false)
	fc.compileBlock(stmt.Body)
	fc.endBlock()
	fc.emitJump(opJump, start)
	fc.patchJump(exit, len(fc.proto.code))
	fc.endBlock()
}

func (fc *funcCompile) compileRepeat(stmt *RepeatStmt) {
	fc.setLine(stmt.Line)
	fc.beginBlock(true)
	start := len(fc.proto.code)
	fc.beginBlock(false)
	fc.compileBlock(stmt.Body)
	fc.compileExpr(stmt.Cond)
	// The scope of the body includes the condition. Close its to-be-closed
	// variables before either jumping back or leaving on success.
	b := fc.blocks[len(fc.blocks)-1]
	if n := fc.tbcDepth - b.entryTBC; n > 0 {
		fc.emit(opCloseTBC, n, 0)
		fc.tbcDepth -= n
		b.entryTBC = fc.tbcDepth
	}
	fc.emitJump(opJumpIfFalse, start)
	fc.endBlock()
	fc.endBlock()
}

func (fc *funcCompile) compileForNum(stmt *ForNumStmt) {
	fc.setLine(stmt.Line)
	loopBlock := fc.beginBlock(true)
	base := fc.newTemp()
	limitSlot := fc.newTemp()
	stepSlot := fc.newTemp()
	loopBlock.loop.hiddenTemps = []int{base, limitSlot, stepSlot}
	fc.compileExpr(stmt.Init)
	fc.storeTopToTemp(base)
	fc.compileExpr(stmt.Limit)
	fc.storeTopToTemp(limitSlot)
	if stmt.Step != nil {
		fc.compileExpr(stmt.Step)
	} else {
		fc.loadConst(IntValue(1))
	}
	fc.storeTopToTemp(stepSlot)
	fc.setLine(stmt.Line)
	prep := fc.emit(opForPrep, base, 0)
	loopStart := len(fc.proto.code)
	fc.beginBlock(false)
	v := fc.newLocal(stmt.Var, "const", false)
	fc.addLocalDebug(v, len(fc.proto.code))
	fc.emitHidden(opNewCell, v.slot, 0)
	fc.emitHidden(opGetLocal, stepSlot, 0) // during iteration, stepSlot holds the current control value
	fc.emitHidden(opSetLocal, v.slot, 0)
	fc.compileBlock(stmt.Body)
	fc.endBlock()
	fc.setLine(stmt.Line)
	fc.emit(opForNext, base, loopStart)
	fc.proto.code[prep].b = int32(len(fc.proto.code))
	for _, slot := range []int{base, limitSlot, stepSlot} {
		fc.clearTempHidden(slot)
	}
	fc.endBlock()
}

func (fc *funcCompile) compileForIn(stmt *ForInStmt) {
	fc.setLine(stmt.Line)
	loopBlock := fc.beginBlock(true)
	iterSlot := fc.newTemp()
	stateSlot := fc.newTemp()
	closingSlot := fc.newTemp()
	controlSlot := fc.newTemp()
	// The initial expression list is adjusted to iterator, state, control,
	// and closing values. (The reference VM swaps control/closing before its
	// loop; our runtime uses this layout directly.)
	fc.evalListToTempSlots(stmt.Exprs, []int{iterSlot, stateSlot, controlSlot, closingSlot})
	fc.emit(opTBC, closingSlot, fc.constant(StringValue("(for state)")))
	fc.tbcDepth++
	stateDebugPC := len(fc.proto.code)
	var stateDebugIdx []int
	for _, slot := range []int{iterSlot, stateSlot, closingSlot, controlSlot} {
		stateDebugIdx = append(stateDebugIdx, len(fc.proto.locals))
		fc.proto.locals = append(fc.proto.locals, localDebug{name: "(for state)", slot: slot, startPC: stateDebugPC, endPC: -1})
	}
	nvars := len(stmt.Names)
	resSlots := make([]int, nvars)
	for i := range resSlots {
		resSlots[i] = fc.newTemp()
		fc.emitHidden(opNewCell, resSlots[i], 0)
	}
	loopBlock.loop.hiddenTemps = []int{iterSlot, stateSlot, closingSlot, controlSlot}
	loopBlock.loop.hiddenTemps = append(loopBlock.loop.hiddenTemps, resSlots...)
	loopStart := len(fc.proto.code)
	fc.emit(opGetLocal, iterSlot, 0)
	fc.emit(opGetLocal, stateSlot, 0)
	fc.emit(opGetLocal, controlSlot, 0)
	fc.emit(opCallIter, 2, nvars)
	for i := nvars - 1; i >= 0; i-- {
		fc.emit(opSetLocal, resSlots[i], 0)
	}
	fc.emit(opGetLocal, resSlots[0], 0)
	fc.emit(opSetLocal, controlSlot, 0)
	fc.emit(opGetLocal, controlSlot, 0)
	exit := fc.emitJump(opJumpIfNil, 0)
	fc.beginBlock(false)
	for i, name := range stmt.Names {
		attr := ""
		if i == 0 {
			attr = "const"
		}
		v := fc.newLocal(name, attr, false)
		fc.addLocalDebug(v, len(fc.proto.code))
		fc.emitHidden(opNewCell, v.slot, 0)
		fc.emitHidden(opGetLocal, resSlots[i], 0)
		fc.emitHidden(opSetLocal, v.slot, 0)
	}
	fc.compileBlock(stmt.Body)
	fc.endBlock()
	fc.emitJump(opJump, loopStart)
	fc.patchJump(exit, len(fc.proto.code))
	for _, slot := range loopBlock.loop.hiddenTemps {
		fc.clearTempHidden(slot)
	}
	fc.endBlock()
	for _, idx := range stateDebugIdx {
		fc.proto.locals[idx].endPC = len(fc.proto.code)
	}
}

func (fc *funcCompile) compileFunctionStmt(stmt *FunctionStmt) {
	// Resolve and validate a simple name target before compiling the body, as
	// the reference parser does. The closure-creation instruction is
	// attributed to the function's final line; the store is attributed to the
	// statement's first line (observable through line hooks).
	if ne, ok := stmt.Target.(*NameExpr); ok {
		ref := fc.resolveName(ne.Name)
		fc.checkAssignable(ref, stmt.Line)
		stmt.Func.Name = ne.Name
		if ref.kind == matchGlobal {
			stmt.Func.NameWhat = "global"
		} else if ref.kind == matchUpval {
			stmt.Func.NameWhat = "upvalue"
		} else {
			stmt.Func.NameWhat = "local"
		}
		fc.setLine(stmt.Func.EndLine)
		valTemp := fc.newTemp()
		idx := fc.compileFunction(stmt.Func, "")
		fc.emit(opClosure, idx, 0)
		fc.emit(opNewCell, valTemp, 0)
		fc.emit(opSetLocal, valTemp, 0)
		fc.setLine(stmt.Line)
		if ref.kind == matchGlobal {
			env := fc.resolveEnv(ne.Name)
			envTemp := fc.newTemp()
			fc.readVar(env)
			fc.storeTopToTemp(envTemp)
			fc.emit(opGetLocal, envTemp, 0)
			fc.loadConst(StringValue(ne.Name))
			fc.emit(opGetLocal, valTemp, 0)
			fc.emit(opSetTable, 0, 0)
			fc.clearTemp(envTemp)
		} else {
			fc.emit(opGetLocal, valTemp, 0)
			fc.writeVar(ref)
		}
		fc.clearTemp(valTemp)
		return
	}
	idxExpr, ok := stmt.Target.(*IndexExpr)
	if !ok {
		fc.errorAt(stmt.Line, "syntax error")
	}
	if stmt.Func.NameWhat != "method" {
		if k, ok := idxExpr.Key.(*StringExpr); ok {
			stmt.Func.Name = k.Value
			stmt.Func.NameWhat = "field"
		}
	}
	fc.setLine(stmt.Func.EndLine)
	valTemp := fc.newTemp()
	fidx := fc.compileFunction(stmt.Func, "")
	fc.emit(opClosure, fidx, 0)
	fc.emit(opNewCell, valTemp, 0)
	fc.emit(opSetLocal, valTemp, 0)
	fc.setLine(stmt.Line)
	tableDesc := fc.exprDesc(idxExpr.Table)
	keyDesc := fc.exprDesc(idxExpr.Key)
	tableTemp := fc.evalToTemp(idxExpr.Table)
	keyTemp := fc.evalToTemp(idxExpr.Key)
	fc.emit(opGetLocal, tableTemp, 0)
	fc.emit(opGetLocal, keyTemp, 0)
	fc.emit(opGetLocal, valTemp, 0)
	pc := fc.emit(opSetTable, 0, 0)
	fc.proto.code[pc].aName = tableDesc
	fc.proto.code[pc].bName = keyDesc
	fc.clearTemp(tableTemp)
	fc.clearTemp(keyTemp)
	fc.clearTemp(valTemp)
}

func (fc *funcCompile) compileStmt(s stmt) {
	if s == nil {
		return
	}
	fc.setLine(s.StmtLine())
	switch x := s.(type) {
	case *AssignStmt:
		fc.compileAssign(x)
	case *CallStmt:
		fc.setLine(x.Line)
		switch c := x.Call.(type) {
		case *CallExpr:
			fc.compileCallExpr(c.Func, c.Args, 0, c.Line)
		case *MethodCallExpr:
			fc.compileMethodCall(c, 0)
		default:
			fc.errorAt(x.Line, "syntax error")
		}
	case *LocalStmt:
		fc.compileLocal(x)
	case *LocalFunctionStmt:
		fc.compileLocalFunction(x)
	case *GlobalStmt:
		fc.compileGlobal(x)
	case *GlobalFunctionStmt:
		fc.compileGlobalFunction(x)
	case *FunctionStmt:
		fc.compileFunctionStmt(x)
	case *DoStmt:
		fc.beginBlock(false)
		fc.compileBlock(x.Body)
		fc.endBlock()
	case *WhileStmt:
		fc.compileWhile(x)
	case *RepeatStmt:
		fc.compileRepeat(x)
	case *IfStmt:
		fc.compileIf(x)
	case *ForNumStmt:
		fc.compileForNum(x)
	case *ForInStmt:
		fc.compileForIn(x)
	case *BreakStmt:
		fc.compileBreak(x.Line)
	case *GotoStmt:
		fc.compileGoto(x)
	case *LabelStmt:
		fc.compileLabel(x)
	case *ReturnStmt:
		fc.compileReturn(x)
	default:
		fc.errorAt(s.StmtLine(), "internal: unknown statement")
	}
}

func (fc *funcCompile) compileFunction(fn *FunctionExpr, name string) int {
	if fn.Name != "" {
		name = fn.Name
	}
	extraParams := 0
	if fn.IsVararg {
		extraParams = 1
	}
	if len(fn.Params)+extraParams > 200 {
		fc.errorAt(fn.Line, "too many local variables (limit is 200) in function at line %d", fn.Line)
	}
	p := &proto{
		source:          fc.proto.source,
		shortSrc:        fc.proto.shortSrc,
		lineDefined:     fn.Line,
		lastLineDefined: fn.EndLine,
		params:          append([]string(nil), fn.Params...),
		isVararg:        fn.IsVararg,
		varargName:      fn.VarargName,
		varargSlot:      -1,
		name:            name,
		nameWhat:        fn.NameWhat,
	}
	child := &funcCompile{parent: fc, proto: p}
	for _, param := range fn.Params {
		v := &varInfo{name: param, kind: declLocal, slot: child.nextSlot, debugIdx: -1}
		child.nextSlot++
		child.active = append(child.active, v)
		child.addLocalDebug(v, 0)
	}
	if fn.IsVararg {
		varName := fn.VarargName
		if varName == "" {
			varName = "(vararg table)"
		}
		v := &varInfo{name: varName, kind: declLocal, attr: "vararg", slot: child.nextSlot, debugIdx: -1}
		child.nextSlot++
		child.active = append(child.active, v)
		child.addLocalDebug(v, 0)
		p.varargSlot = v.slot
	}
	child.beginBlock(false)
	child.compileBlock(fn.Body)
	child.setLine(fn.EndLine)
	child.endBlock()
	child.setLine(fn.EndLine)
	child.emit(opReturn, 0, 0)
	for _, v := range child.active {
		if v.debugIdx >= 0 {
			child.proto.locals[v.debugIdx].endPC = len(child.proto.code)
		}
	}
	if len(child.gotos) > 0 {
		g := child.gotos[0]
		child.errorAt(g.line, "no visible label '%s' for <goto> at line %d", g.name, g.line)
	}
	p.numLocals = child.nextSlot
	idx := len(fc.proto.nested)
	fc.proto.nested = append(fc.proto.nested, p)
	return idx
}

// compileChunk compiles an already parsed chunk. The returned error, if any,
// is a LuaError with a source:line prefix in its string value.
func compileChunk(block *Block, source, chunkName string) (p *proto, err *LuaError) {
	defer func() {
		if r := recover(); r != nil {
			if e, ok := r.(*LuaError); ok {
				p = nil
				err = e
				return
			}
			panic(r)
		}
	}()
	root := &proto{
		source:          chunkName,
		shortSrc:        shortSource(chunkName),
		lineDefined:     0,
		lastLineDefined: 0,
		isVararg:        true,
		varargSlot:      -1,
		name:            "main chunk",
		upvals:          []upvalDesc{{name: "_ENV", inStack: true, index: 0}},
	}
	fc := &funcCompile{proto: root}
	fc.beginBlock(false)
	fc.compileBlock(block)
	fc.setLine(block.EndLine)
	fc.endBlock()
	retLine := 1
	if block.EndLine > 0 {
		retLine = block.EndLine
	} else if len(fc.proto.code) > 0 {
		if ln := int(fc.proto.code[len(fc.proto.code)-1].line); ln > 0 {
			retLine = ln
		}
	}
	fc.setLine(retLine)
	fc.emit(opReturn, 0, 0)
	if len(fc.gotos) > 0 {
		g := fc.gotos[0]
		fc.errorAt(g.line, "no visible label '%s' for <goto> at line %d", g.name, g.line)
	}
	root.numLocals = fc.nextSlot
	return root, nil
}

// CompileSource parses and compiles a Lua 5.5 chunk.
func CompileSource(source, chunkName string) (*proto, *LuaError) {
	block, perr := parseChunk(source, chunkName)
	if perr != nil {
		return nil, perr
	}
	return compileChunk(block, source, chunkName)
}
