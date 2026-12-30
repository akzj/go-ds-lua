package luavm

type expr interface {
	isExpr()
	ExprLine() int
}

type stmt interface {
	isStmt()
	StmtLine() int
}

type baseExpr struct{ Line int }

func (baseExpr) isExpr()         {}
func (b baseExpr) ExprLine() int { return b.Line }

type baseStmt struct{ Line int }

func (baseStmt) isStmt()         {}
func (b baseStmt) StmtLine() int { return b.Line }

type Block struct {
	Stmts   []stmt
	EndLine int
}

type NilExpr struct{ baseExpr }
type BoolExpr struct {
	baseExpr
	Value bool
}
type IntExpr struct {
	baseExpr
	Value int64
}
type FloatExpr struct {
	baseExpr
	Value float64
}
type StringExpr struct {
	baseExpr
	Value string
}
type VarargExpr struct{ baseExpr }
type NameExpr struct {
	baseExpr
	Name string
}
type ParenExpr struct {
	baseExpr
	X       expr
	EndLine int
}
type UnaryExpr struct {
	baseExpr
	Op string
	X  expr
}
type BinaryExpr struct {
	baseExpr
	Op   string
	L, R expr
}
type IndexExpr struct {
	baseExpr
	Table expr
	Key   expr
}
type CallExpr struct {
	baseExpr
	Func expr
	Args []expr
}
type MethodCallExpr struct {
	baseExpr
	Obj    expr
	Method string
	Args   []expr
}
type FunctionExpr struct {
	baseExpr
	Params     []string
	IsVararg   bool
	VarargName string
	Name       string
	NameWhat   string
	Body       *Block
	EndLine    int
}
type TableField struct {
	Kind  int // 0 = positional, 1 = name, 2 = computed key
	Name  string
	Key   expr
	Value expr
}
type TableExpr struct {
	baseExpr
	Fields []TableField
}

type LocalName struct {
	Name   string
	Attrib string
	Line   int
}

type AssignStmt struct {
	baseStmt
	LHS []expr
	RHS []expr
}
type CallStmt struct {
	baseStmt
	Call expr
}
type LocalStmt struct {
	baseStmt
	Names   []LocalName
	Values  []expr
	HasInit bool
}
type LocalFunctionStmt struct {
	baseStmt
	Name string
	Func *FunctionExpr
}
type GlobalStmt struct {
	baseStmt
	Attrib  string // prefix attribute, "" / "const"
	Names   []LocalName
	Values  []expr
	HasInit bool
	Star    bool
}
type GlobalFunctionStmt struct {
	baseStmt
	Name string
	Func *FunctionExpr
}
type FunctionStmt struct {
	baseStmt
	Target expr
	Func   *FunctionExpr
}
type DoStmt struct {
	baseStmt
	Body *Block
}
type WhileStmt struct {
	baseStmt
	Cond expr
	Body *Block
}
type RepeatStmt struct {
	baseStmt
	Body *Block
	Cond expr
}
type ElseIf struct {
	Line int
	Cond expr
	Body *Block
}
type IfStmt struct {
	baseStmt
	Cond    expr
	Then    *Block
	ElseIfs []ElseIf
	Else    *Block
}
type ForNumStmt struct {
	baseStmt
	Var   string
	Init  expr
	Limit expr
	Step  expr
	Body  *Block
}
type ForInStmt struct {
	baseStmt
	Names []string
	Exprs []expr
	Body  *Block
}
type BreakStmt struct{ baseStmt }
type GotoStmt struct {
	baseStmt
	Name string
}
type LabelStmt struct {
	baseStmt
	Name string
	Last bool
}
type ReturnStmt struct {
	baseStmt
	Values []expr
}
