package luavm

type opcode uint8

const (
	opNop opcode = iota
	opLoadNil
	opLoadTrue
	opLoadFalse
	opLoadK
	opPop
	opDup
	opSwap
	opNewCell
	opGetLocal
	opSetLocal
	opGetUpval
	opSetUpval
	opGetTable
	opSetTable
	opSetTableKeep
	opSetArray
	opSetArrayMark
	opAdd
	opSub
	opMul
	opDiv
	opIDiv
	opMod
	opPow
	opBAnd
	opBOr
	opBXor
	opShl
	opShr
	opUnm
	opBNot
	opNot
	opLen
	opConcat
	opJump
	opJumpIfFalse
	opJumpIfTrue
	opJumpIfFalseKeep
	opJumpIfTrueKeep
	opJumpIfNil
	opEq
	opNe
	opLt
	opLe
	opGt
	opGe
	opMark
	opCall
	opCallMark
	opCallIter
	opTailCall
	opTailCallMark
	opReturn
	opReturnAll
	opVararg
	opVarargAll
	opVarargIndex
	opClosure
	opNewTable
	opTBC
	opCloseTBC
	opForPrep
	opForNext
	opErrGlobal
)

type instr struct {
	op    opcode
	a, b  int32
	line  int32
	aName string
	bName string
}

type upvalDesc struct {
	name    string
	inStack bool
	index   int
	attr    string
}

type localDebug struct {
	name    string
	slot    int
	startPC int
	endPC   int
	hidden  bool
}

type proto struct {
	source           string
	shortSrc         string
	lineDefined      int
	lastLineDefined  int
	params           []string
	isVararg         bool
	varargName       string
	varargSlot       int
	varargNeedsTable bool
	code             []instr
	consts           []Value
	nested           []*proto
	upvals           []upvalDesc
	numLocals        int
	locals           []localDebug
	name             string
	nameWhat         string
	stripped         bool
}

type Cell struct {
	v  Value
	id uint64
}

type Closure struct {
	proto  *proto
	upvals []*Cell
	id     uint64
}

type NativeFunction struct {
	name   string
	fn     func(co *Thread, args []Value) []Value
	upvals []*Cell
	id     uint64
}

func (f *NativeFunction) String() string { return "function: builtin" }

// UserData is a full userdata object. Library objects (files, etc.) keep
// their Go representation in data.
type UserData struct {
	data           any
	meta           *Table
	uservalues     []Value
	id             uint64
	kind           string
	finalizerArmed bool
}

func (u *UserData) Data() any { return u.data }
