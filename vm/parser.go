package luavm

import (
	"fmt"
)

type parser struct {
	lx            *lexer
	cur           token
	hasAhead      bool
	ahead         token
	varargs       []bool
	funcDepth     int
	lastTokenLine int
	depth         int
	funcLines     []int
}

func newParser(source, name string) *parser {
	p := &parser{lx: newLexer(source, name)}
	p.cur = p.lx.nextToken()
	return p
}

func (p *parser) next() {
	p.lastTokenLine = p.cur.line
	p.lx.lastLine = p.cur.line
	if p.hasAhead {
		p.cur = p.ahead
		p.hasAhead = false
		return
	}
	p.cur = p.lx.nextToken()
}

func (p *parser) lookahead() token {
	if !p.hasAhead {
		p.ahead = p.lx.nextToken()
		p.hasAhead = true
	}
	return p.ahead
}

func (p *parser) errorExpected(k tokenKind) {
	msg := fmt.Sprintf("'%s' expected", k.String())
	p.lx.syntaxErrorNear(p.cur, msg)
}

func (p *parser) semanticError(format string, args ...any) {
	p.lx.errorf(format, args...)
}

func (p *parser) check(k tokenKind) token {
	if p.cur.kind != k {
		p.errorExpected(k)
	}
	t := p.cur
	p.next()
	return t
}

func (p *parser) testNext(k tokenKind) bool {
	if p.cur.kind == k {
		p.next()
		return true
	}
	return false
}

func (p *parser) checkMatch(what tokenKind, who tokenKind, whoLine int) {
	if p.cur.kind == what {
		p.next()
		return
	}
	if whoLine == p.cur.line {
		p.lx.syntaxErrorNear(p.cur, "")
	}
	p.lx.syntaxErrorNear(p.cur, fmt.Sprintf("'%s' expected (to close '%s' at line %d)", what.String(), tokenKind(who).String(), whoLine))
}

func (p *parser) checkName() string {
	if p.cur.kind != tkName {
		p.errorExpected(tkName)
	}
	s := p.cur.s
	p.next()
	return s
}

func (p *parser) blockFollow(withUntil bool) bool {
	switch p.cur.kind {
	case tkElse, tkElseif, tkEnd, tkEOF:
		return true
	case tkUntil:
		return withUntil
	}
	return false
}

func markTrailingLabels(b *Block) {
	for i := len(b.Stmts) - 1; i >= 0; i-- {
		l, ok := b.Stmts[i].(*LabelStmt)
		if !ok {
			break
		}
		l.Last = true
	}
}

func (p *parser) parseBlock() *Block {
	p.depth++
	if p.depth > 200 {
		p.semanticError("too many C levels (limit is 200)")
	}
	defer func() { p.depth-- }()
	b := &Block{}
	for !p.blockFollow(true) {
		if p.cur.kind == tkReturn {
			b.Stmts = append(b.Stmts, p.parseReturn())
			break
		}
		s := p.parseStatement()
		if s != nil {
			b.Stmts = append(b.Stmts, s)
		}
	}
	if p.cur.kind == tkReturn {
		b.Stmts = append(b.Stmts, p.parseReturn())
	}
	// A label immediately before 'until' is not treated as a trailing label:
	// the repeat condition is still inside the locals' scope.
	if p.cur.kind != tkUntil {
		markTrailingLabels(b)
	}
	return b
}

func (p *parser) parseReturn() stmt {
	line := p.cur.line
	p.next()
	r := &ReturnStmt{baseStmt: baseStmt{Line: line}}
	if !p.blockFollow(true) && p.cur.kind != tkSemi {
		r.Values = p.parseExprList()
	}
	p.testNext(tkSemi)
	return r
}

func (p *parser) parseStatement() stmt {
	line := p.cur.line
	if p.cur.kind == tkName && p.cur.s == "global" {
		la := p.lookahead()
		switch la.kind {
		case tkLt, tkName, tkStar, tkFunction:
			return p.parseGlobal()
		}
	}
	switch p.cur.kind {
	case tkSemi:
		p.next()
		return nil
	case tkIf:
		return p.parseIf()
	case tkWhile:
		return p.parseWhile()
	case tkDo:
		p.next()
		body := p.parseBlock()
		p.checkMatch(tkEnd, tkDo, line)
		return &DoStmt{baseStmt: baseStmt{Line: line}, Body: body}
	case tkFor:
		return p.parseFor()
	case tkRepeat:
		return p.parseRepeat()
	case tkFunction:
		return p.parseFunctionStat()
	case tkLocal:
		return p.parseLocal()
	case tkGlobal:
		return p.parseGlobal()
	case tkDbColon:
		return p.parseLabel()
	case tkBreak:
		p.next()
		return &BreakStmt{baseStmt: baseStmt{Line: line}}
	case tkGoto:
		p.next()
		name := p.checkName()
		return &GotoStmt{baseStmt: baseStmt{Line: line}, Name: name}
	case tkReturn:
		return p.parseReturn()
	}
	return p.parseExprStat()
}

func (p *parser) parseIf() stmt {
	line := p.cur.line
	startLine := line
	p.next()
	cond := p.parseExpr()
	p.check(tkThen)
	then := p.parseBlock()
	s := &IfStmt{baseStmt: baseStmt{Line: line}, Cond: cond, Then: then}
	for p.cur.kind == tkElseif {
		eline := p.cur.line
		p.next()
		c := p.parseExpr()
		p.check(tkThen)
		b := p.parseBlock()
		s.ElseIfs = append(s.ElseIfs, ElseIf{Line: eline, Cond: c, Body: b})
	}
	if p.testNext(tkElse) {
		s.Else = p.parseBlock()
	}
	p.checkMatch(tkEnd, tkIf, startLine)
	return s
}

func (p *parser) parseWhile() stmt {
	line := p.cur.line
	p.next()
	cond := p.parseExpr()
	p.check(tkDo)
	body := p.parseBlock()
	p.checkMatch(tkEnd, tkWhile, line)
	return &WhileStmt{baseStmt: baseStmt{Line: line}, Cond: cond, Body: body}
}

func (p *parser) parseRepeat() stmt {
	line := p.cur.line
	p.next()
	body := p.parseBlock()
	p.checkMatch(tkUntil, tkRepeat, line)
	cond := p.parseExpr()
	return &RepeatStmt{baseStmt: baseStmt{Line: line}, Body: body, Cond: cond}
}

func (p *parser) parseFor() stmt {
	line := p.cur.line
	p.next()
	name := p.checkName()
	switch p.cur.kind {
	case tkAssign:
		p.next()
		init := p.parseExpr()
		p.check(tkComma)
		limit := p.parseExpr()
		var step expr
		if p.testNext(tkComma) {
			step = p.parseExpr()
		}
		p.check(tkDo)
		body := p.parseBlock()
		p.checkMatch(tkEnd, tkFor, line)
		return &ForNumStmt{baseStmt: baseStmt{Line: line}, Var: name, Init: init, Limit: limit, Step: step, Body: body}
	case tkComma, tkIn:
		names := []string{name}
		for p.testNext(tkComma) {
			names = append(names, p.checkName())
		}
		p.check(tkIn)
		exprs := p.parseExprList()
		p.check(tkDo)
		body := p.parseBlock()
		p.checkMatch(tkEnd, tkFor, line)
		return &ForInStmt{baseStmt: baseStmt{Line: line}, Names: names, Exprs: exprs, Body: body}
	}
	p.lx.syntaxErrorNear(p.cur, "'=' or 'in' expected")
	return nil
}

func (p *parser) parseFunctionBody(line int, addSelf bool) *FunctionExpr {
	p.check(tkLParen)
	params := make([]string, 0, 4)
	if addSelf {
		params = append(params, "self")
	}
	isVararg := false
	varargName := ""
	if p.cur.kind != tkRParen {
		for {
			if p.cur.kind == tkDots {
				p.next()
				isVararg = true
				if p.cur.kind == tkName {
					varargName = p.cur.s
					p.next()
				}
				break
			}
			if p.cur.kind != tkName {
				p.errorExpected(tkName)
			}
			params = append(params, p.cur.s)
			p.next()
			if !p.testNext(tkComma) {
				break
			}
		}
	}
	p.check(tkRParen)
	p.varargs = append(p.varargs, isVararg)
	p.funcDepth++
	p.funcLines = append(p.funcLines, line)
	body := p.parseBlock()
	endLine := p.cur.line
	p.checkMatch(tkEnd, tkFunction, line)
	p.funcDepth--
	p.funcLines = p.funcLines[:len(p.funcLines)-1]
	p.varargs = p.varargs[:len(p.varargs)-1]
	return &FunctionExpr{baseExpr: baseExpr{Line: line}, Params: params, IsVararg: isVararg, VarargName: varargName, Body: body, EndLine: endLine}
}

func (p *parser) parseFunctionStat() stmt {
	line := p.cur.line
	p.next()
	nameLine := p.cur.line
	name := p.checkName()
	var target expr = &NameExpr{baseExpr: baseExpr{Line: nameLine}, Name: name}
	fieldName := name
	hasField := false
	for p.cur.kind == tkDot {
		p.next()
		fieldLine := p.cur.line
		field := p.checkName()
		fieldName = field
		hasField = true
		target = &IndexExpr{baseExpr: baseExpr{Line: fieldLine}, Table: target, Key: &StringExpr{baseExpr: baseExpr{Line: fieldLine}, Value: field}}
	}
	addSelf := false
	if p.cur.kind == tkColon {
		p.next()
		fieldLine := p.cur.line
		field := p.checkName()
		fieldName = field
		target = &IndexExpr{baseExpr: baseExpr{Line: fieldLine}, Table: target, Key: &StringExpr{baseExpr: baseExpr{Line: fieldLine}, Value: field}}
		addSelf = true
	}
	fn := p.parseFunctionBody(line, addSelf)
	fn.Name = fieldName
	if addSelf {
		fn.NameWhat = "method"
	} else if hasField {
		fn.NameWhat = "field"
	} else {
		fn.NameWhat = "global"
	}
	return &FunctionStmt{baseStmt: baseStmt{Line: line}, Target: target, Func: fn}
}

func (p *parser) parseAttrib(def string) string {
	if !p.testNext(tkLt) {
		return def
	}
	line := p.cur.line
	name := p.checkName()
	p.check(tkGt)
	switch name {
	case "const", "close":
		return name
	}
	p.semanticError("unknown attribute '%s'", name)
	_ = line
	return def
}

func (p *parser) parseLocal() stmt {
	line := p.cur.line
	p.next()
	if p.cur.kind == tkFunction {
		p.next()
		name := p.checkName()
		fn := p.parseFunctionBody(line, false)
		fn.Name = name
		fn.NameWhat = "local"
		return &LocalFunctionStmt{baseStmt: baseStmt{Line: line}, Name: name, Func: fn}
	}
	def := p.parseAttrib("")
	s := &LocalStmt{baseStmt: baseStmt{Line: line}}
	for {
		nameLine := p.cur.line
		name := p.checkName()
		attr := p.parseAttrib(def)
		s.Names = append(s.Names, LocalName{Name: name, Attrib: attr, Line: nameLine})
		if !p.testNext(tkComma) {
			break
		}
	}
	if p.testNext(tkAssign) {
		s.Values = p.parseExprList()
		s.HasInit = true
	}
	if len(s.Names) > 200 {
		fl := 0
		if len(p.funcLines) > 0 {
			fl = p.funcLines[len(p.funcLines)-1]
		}
		p.semanticError("too many local variables (limit is 200) in function at line %d", fl)
	}
	return s
}

func (p *parser) parseGlobal() stmt {
	line := p.cur.line
	p.next()
	if p.cur.kind == tkFunction {
		p.next()
		name := p.checkName()
		fn := p.parseFunctionBody(line, false)
		fn.Name = name
		fn.NameWhat = "global"
		return &GlobalFunctionStmt{baseStmt: baseStmt{Line: line}, Name: name, Func: fn}
	}
	def := p.parseAttrib("")
	if p.cur.kind == tkStar {
		if def == "close" {
			p.semanticError("global variables cannot be to-be-closed")
		}
		p.next()
		return &GlobalStmt{baseStmt: baseStmt{Line: line}, Attrib: def, Star: true}
	}
	s := &GlobalStmt{baseStmt: baseStmt{Line: line}, Attrib: def}
	for {
		nameLine := p.cur.line
		name := p.checkName()
		attr := p.parseAttrib(def)
		if attr == "close" {
			p.semanticError("global variables cannot be to-be-closed")
		}
		s.Names = append(s.Names, LocalName{Name: name, Attrib: attr, Line: nameLine})
		if !p.testNext(tkComma) {
			break
		}
	}
	if p.testNext(tkAssign) {
		s.Values = p.parseExprList()
		s.HasInit = true
	}
	return s
}

func (p *parser) parseLabel() stmt {
	line := p.cur.line
	p.next()
	name := p.checkName()
	p.check(tkDbColon)
	return &LabelStmt{baseStmt: baseStmt{Line: line}, Name: name}
}

func isAssignable(e expr) bool {
	switch e.(type) {
	case *NameExpr, *IndexExpr:
		return true
	}
	return false
}

func (p *parser) parseExprStat() stmt {
	line := p.cur.line
	e := p.parseSuffixed()
	if p.cur.kind == tkAssign || p.cur.kind == tkComma {
		lhs := []expr{e}
		if !isAssignable(e) {
			p.lx.syntaxErrorNear(p.cur, "syntax error")
		}
		for p.testNext(tkComma) {
			v := p.parseSuffixed()
			if !isAssignable(v) {
				p.lx.syntaxErrorNear(p.cur, "syntax error")
			}
			lhs = append(lhs, v)
		}
		if len(lhs) > 200 {
			p.semanticError("too many variables in assignment")
		}
		p.check(tkAssign)
		rhs := p.parseExprList()
		return &AssignStmt{baseStmt: baseStmt{Line: line}, LHS: lhs, RHS: rhs}
	}
	switch e.(type) {
	case *CallExpr, *MethodCallExpr:
		return &CallStmt{baseStmt: baseStmt{Line: line}, Call: e}
	}
	p.lx.syntaxErrorNear(p.cur, "syntax error")
	return nil
}

func (p *parser) parseExprList() []expr {
	list := []expr{p.parseExpr()}
	for p.testNext(tkComma) {
		list = append(list, p.parseExpr())
	}
	return list
}

func (p *parser) parseExpr() expr { return p.parseSubExpr(0) }

var binopPriority = map[tokenKind]struct {
	left, right int
	op          string
}{
	tkOr:      {1, 1, "or"},
	tkAnd:     {2, 2, "and"},
	tkLt:      {3, 3, "<"},
	tkGt:      {3, 3, ">"},
	tkLe:      {3, 3, "<="},
	tkGe:      {3, 3, ">="},
	tkNe:      {3, 3, "~="},
	tkEq:      {3, 3, "=="},
	tkPipe:    {4, 4, "|"},
	tkTilde:   {5, 5, "~"},
	tkAmp:     {6, 6, "&"},
	tkShl:     {7, 7, "<<"},
	tkShr:     {7, 7, ">>"},
	tkConcat:  {9, 8, ".."},
	tkPlus:    {10, 10, "+"},
	tkMinus:   {10, 10, "-"},
	tkStar:    {11, 11, "*"},
	tkSlash:   {11, 11, "/"},
	tkIdiv:    {11, 11, "//"},
	tkPercent: {11, 11, "%"},
	tkCaret:   {14, 13, "^"},
}

func (p *parser) parseSubExpr(limit int) expr {
	p.depth++
	if p.depth > 200 {
		p.semanticError("too many C levels (limit is 200)")
	}
	defer func() { p.depth-- }()
	var left expr
	switch p.cur.kind {
	case tkNot, tkMinus, tkHash, tkTilde:
		opLine := p.cur.line
		op := p.cur.kind.String()
		p.next()
		x := p.parseSubExpr(12)
		left = &UnaryExpr{baseExpr: baseExpr{Line: opLine}, Op: op, X: x}
	default:
		left = p.parseSimpleExpr()
	}
	for {
		info, ok := binopPriority[p.cur.kind]
		if !ok || info.left <= limit {
			break
		}
		line := p.cur.line
		op := info.op
		rightLimit := info.right
		p.next()
		right := p.parseSubExpr(rightLimit)
		left = &BinaryExpr{baseExpr: baseExpr{Line: line}, Op: op, L: left, R: right}
	}
	return left
}

func (p *parser) parseSimpleExpr() expr {
	t := p.cur
	switch t.kind {
	case tkNil:
		p.next()
		return &NilExpr{baseExpr: baseExpr{Line: t.line}}
	case tkFalse, tkTrue:
		p.next()
		return &BoolExpr{baseExpr: baseExpr{Line: t.line}, Value: t.kind == tkTrue}
	case tkInt:
		p.next()
		return &IntExpr{baseExpr: baseExpr{Line: t.line}, Value: t.num.Int()}
	case tkFloat:
		p.next()
		return &FloatExpr{baseExpr: baseExpr{Line: t.line}, Value: t.num.Float()}
	case tkString:
		p.next()
		return &StringExpr{baseExpr: baseExpr{Line: t.line}, Value: t.s}
	case tkDots:
		if len(p.varargs) == 0 || !p.varargs[len(p.varargs)-1] {
			p.semanticError("cannot use '...' outside a vararg function")
		}
		p.next()
		return &VarargExpr{baseExpr: baseExpr{Line: t.line}}
	case tkFunction:
		p.next()
		return p.parseFunctionBody(t.line, false)
	case tkLBrace:
		return p.parseTable()
	default:
		return p.parseSuffixed()
	}
}

func (p *parser) parseSuffixed() expr {
	line := p.cur.line
	var e expr
	switch p.cur.kind {
	case tkName:
		name := p.cur.s
		p.next()
		e = &NameExpr{baseExpr: baseExpr{Line: line}, Name: name}
	case tkLParen:
		p.next()
		inner := p.parseExpr()
		closeLine := p.cur.line
		p.checkMatch(tkRParen, tkLParen, line)
		e = &ParenExpr{baseExpr: baseExpr{Line: line}, X: inner, EndLine: closeLine}
	default:
		p.lx.syntaxErrorNear(p.cur, "")
	}
	for {
		switch p.cur.kind {
		case tkDot:
			p.next()
			fl := p.cur.line
			name := p.checkName()
			e = &IndexExpr{baseExpr: baseExpr{Line: fl}, Table: e, Key: &StringExpr{baseExpr: baseExpr{Line: fl}, Value: name}}
		case tkLBracket:
			p.next()
			key := p.parseExpr()
			p.check(tkRBracket)
			e = &IndexExpr{baseExpr: baseExpr{Line: line}, Table: e, Key: key}
		case tkColon:
			p.next()
			method := p.checkName()
			argsLine := p.cur.line
			args := p.parseFuncArgs()
			e = &MethodCallExpr{baseExpr: baseExpr{Line: argsLine}, Obj: e, Method: method, Args: args}
		case tkLParen, tkString, tkLBrace:
			argsLine := p.cur.line
			args := p.parseFuncArgs()
			e = &CallExpr{baseExpr: baseExpr{Line: argsLine}, Func: e, Args: args}
		default:
			return e
		}
	}
}

func (p *parser) parseFuncArgs() []expr {
	switch p.cur.kind {
	case tkLParen:
		line := p.cur.line
		p.next()
		var args []expr
		if p.cur.kind != tkRParen {
			args = p.parseExprList()
		}
		p.checkMatch(tkRParen, tkLParen, line)
		return args
	case tkString:
		t := p.cur
		p.next()
		return []expr{&StringExpr{baseExpr: baseExpr{Line: t.line}, Value: t.s}}
	case tkLBrace:
		return []expr{p.parseTable()}
	}
	p.lx.syntaxErrorNear(p.cur, "function arguments expected")
	return nil
}

func (p *parser) parseTable() expr {
	line := p.cur.line
	p.check(tkLBrace)
	t := &TableExpr{baseExpr: baseExpr{Line: line}}
	for p.cur.kind != tkRBrace {
		var f TableField
		switch p.cur.kind {
		case tkLBracket:
			p.next()
			f.Kind = 2
			f.Key = p.parseExpr()
			p.check(tkRBracket)
			p.check(tkAssign)
			f.Value = p.parseExpr()
		case tkName:
			if p.lookahead().kind == tkAssign {
				f.Kind = 1
				f.Name = p.cur.s
				p.next()
				p.next()
				f.Value = p.parseExpr()
			} else {
				f.Kind = 0
				f.Value = p.parseExpr()
			}
		default:
			f.Kind = 0
			f.Value = p.parseExpr()
		}
		t.Fields = append(t.Fields, f)
		if p.cur.kind != tkRBrace {
			if p.cur.kind != tkComma && p.cur.kind != tkSemi {
				p.lx.syntaxErrorNear(p.cur, "'}' expected")
			}
			p.next()
		}
	}
	p.check(tkRBrace)
	return t
}

// parseChunk parses a complete chunk and returns its block.
func parseChunk(source, name string) (b *Block, err *LuaError) {
	defer func() {
		if r := recover(); r != nil {
			if e, ok := r.(*LuaError); ok {
				b = nil
				err = e
				return
			}
			panic(r)
		}
	}()
	p := newParser(source, name)
	p.varargs = append(p.varargs, true) // main chunk is vararg
	p.funcLines = append(p.funcLines, 0)
	b = p.parseBlock()
	if p.cur.kind != tkEOF {
		p.lx.syntaxErrorNear(p.cur, "'<eof>' expected")
	}
	b.EndLine = p.lastTokenLine
	return b, nil
}
