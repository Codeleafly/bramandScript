package ast

import (
	"bramandscript/token"
	"bytes"
	"fmt"
	"math/big"
	"strings"
)

type Node interface {
	TokenLiteral() string
	String() string
}

type Statement interface {
	Node
	statementNode()
}

type Expression interface {
	Node
	expressionNode()
}

type Program struct {
	Statements []Statement
}

func (p *Program) TokenLiteral() string {
	if len(p.Statements) > 0 {
		return p.Statements[0].TokenLiteral()
	}
	return ""
}

func (p *Program) String() string {
	if p == nil {
		return ""
	}
	var out bytes.Buffer
	for _, s := range p.Statements {
		if s != nil {
			out.WriteString(s.String())
		}
	}
	return out.String()
}

// ---------------- Statements ----------------

type LetStatement struct {
	Token   token.Token // token.LET
	Name    *Identifier
	Pattern Node // Pattern if destructuring (ArrayPattern or HashPattern)
	Value   Expression
}

func (ls *LetStatement) statementNode()       {}
func (ls *LetStatement) TokenLiteral() string {
	if ls == nil {
		return ""
	}
	return ls.Token.Literal
}
func (ls *LetStatement) String() string {
	if ls == nil {
		return ""
	}
	var out bytes.Buffer
	out.WriteString(ls.TokenLiteral() + " ")
	if ls.Name != nil {
		out.WriteString(ls.Name.String())
	} else if ls.Pattern != nil {
		out.WriteString(ls.Pattern.String())
	}
	out.WriteString(" = ")
	if ls.Value != nil {
		out.WriteString(ls.Value.String())
	}
	out.WriteString(";")
	return out.String()
}

type ConstStatement struct {
	Token   token.Token // token.CONST
	Name    *Identifier
	Pattern Node // Pattern if destructuring (ArrayPattern or HashPattern)
	Value   Expression
}

func (cs *ConstStatement) statementNode()       {}
func (cs *ConstStatement) TokenLiteral() string {
	if cs == nil {
		return ""
	}
	return cs.Token.Literal
}
func (cs *ConstStatement) String() string {
	if cs == nil {
		return ""
	}
	var out bytes.Buffer
	out.WriteString(cs.TokenLiteral() + " ")
	if cs.Name != nil {
		out.WriteString(cs.Name.String())
	} else if cs.Pattern != nil {
		out.WriteString(cs.Pattern.String())
	}
	out.WriteString(" = ")
	if cs.Value != nil {
		out.WriteString(cs.Value.String())
	}
	out.WriteString(";")
	return out.String()
}

type ReassignStatement struct {
	Token    token.Token // '=', '+=', etc.
	Name     *Identifier
	Operator string
	Value    Expression
}

func (rs *ReassignStatement) statementNode()       {}
func (rs *ReassignStatement) TokenLiteral() string { return rs.Token.Literal }
func (rs *ReassignStatement) String() string {
	if rs == nil {
		return ""
	}
	var out bytes.Buffer
	if rs.Name != nil {
		out.WriteString(rs.Name.String())
	}
	out.WriteString(" " + rs.Operator + " ")
	if rs.Value != nil {
		out.WriteString(rs.Value.String())
	}
	out.WriteString(";")
	return out.String()
}

type ReturnStatement struct {
	Token       token.Token // token.RETURN
	ReturnValue Expression
}

func (rs *ReturnStatement) statementNode()       {}
func (rs *ReturnStatement) TokenLiteral() string {
	if rs == nil {
		return ""
	}
	return rs.Token.Literal
}
func (rs *ReturnStatement) String() string {
	if rs == nil {
		return ""
	}
	var out bytes.Buffer
	out.WriteString(rs.TokenLiteral() + " ")
	if rs.ReturnValue != nil {
		out.WriteString(rs.ReturnValue.String())
	}
	out.WriteString(";")
	return out.String()
}

type IndexAssignStatement struct {
	Token    token.Token // '=', '+=', etc.
	Left     Expression
	Index    Expression
	Operator string
	Value    Expression
}

func (ias *IndexAssignStatement) statementNode()       {}
func (ias *IndexAssignStatement) TokenLiteral() string { return ias.Token.Literal }
func (ias *IndexAssignStatement) String() string {
	if ias == nil {
		return ""
	}
	op := ias.Operator
	if op == "" {
		op = "="
	}
	var leftStr, idxStr, valStr string
	if ias.Left != nil {
		leftStr = ias.Left.String()
	}
	if ias.Index != nil {
		idxStr = ias.Index.String()
	}
	if ias.Value != nil {
		valStr = ias.Value.String()
	}
	return leftStr + "[" + idxStr + "] " + op + " " + valStr + ";"
}

type ForInStatement struct {
	Token    token.Token // token.FOR
	Item     *Identifier
	Index    *Identifier // optional
	Iterable Expression
	Body     *BlockStatement
}

func (fis *ForInStatement) statementNode()       {}
func (fis *ForInStatement) TokenLiteral() string { return fis.Token.Literal }
func (fis *ForInStatement) String() string {
	if fis == nil {
		return ""
	}
	var out bytes.Buffer
	out.WriteString("for ")
	if fis.Index != nil {
		out.WriteString(fis.Index.String() + ", ")
	}
	if fis.Item != nil {
		out.WriteString(fis.Item.String())
	}
	out.WriteString(" in ")
	if fis.Iterable != nil {
		out.WriteString(fis.Iterable.String())
	}
	out.WriteString(" ")
	if fis.Body != nil {
		out.WriteString(fis.Body.String())
	}
	return out.String()
}

type TryCatchStatement struct {
	Token        token.Token // token.TRY
	Block        *BlockStatement
	CatchVar     *Identifier // optional error variable e.g. err
	CatchBlock   *BlockStatement
	FinallyBlock *BlockStatement // optional
}

func (tcs *TryCatchStatement) statementNode()       {}
func (tcs *TryCatchStatement) TokenLiteral() string { return tcs.Token.Literal }
func (tcs *TryCatchStatement) String() string {
	if tcs == nil {
		return ""
	}
	var out bytes.Buffer
	out.WriteString("try ")
	if tcs.Block != nil {
		out.WriteString(tcs.Block.String())
	}
	if tcs.CatchBlock != nil {
		out.WriteString(" catch ")
		if tcs.CatchVar != nil {
			out.WriteString(tcs.CatchVar.String() + " ")
		}
		out.WriteString(tcs.CatchBlock.String())
	}
	if tcs.FinallyBlock != nil {
		out.WriteString(" finally ")
		out.WriteString(tcs.FinallyBlock.String())
	}
	return out.String()
}

type ThrowStatement struct {
	Token token.Token // token.THROW
	Value Expression
}

func (ts *ThrowStatement) statementNode()       {}
func (ts *ThrowStatement) TokenLiteral() string { return ts.Token.Literal }
func (ts *ThrowStatement) String() string {
	if ts == nil {
		return ""
	}
	var out bytes.Buffer
	out.WriteString("throw ")
	if ts.Value != nil {
		out.WriteString(ts.Value.String())
	}
	out.WriteString(";")
	return out.String()
}

type DeferStatement struct {
	Token token.Token // token.DEFER
	Call  Expression
}

func (ds *DeferStatement) statementNode()       {}
func (ds *DeferStatement) TokenLiteral() string { return ds.Token.Literal }
func (ds *DeferStatement) String() string {
	if ds == nil {
		return ""
	}
	var out bytes.Buffer
	out.WriteString("defer ")
	if ds.Call != nil {
		out.WriteString(ds.Call.String())
	}
	out.WriteString(";")
	return out.String()
}

type ImportStatement struct {
	Token token.Token // token.IMPORT
	Path  string
	Alias string
}

func (is *ImportStatement) statementNode()       {}
func (is *ImportStatement) TokenLiteral() string { return is.Token.Literal }
func (is *ImportStatement) String() string {
	if is == nil {
		return ""
	}
	if is.Alias != "" {
		return "import \"" + is.Path + "\" as " + is.Alias + ";"
	}
	return "import \"" + is.Path + "\";"
}

type StructStatement struct {
	Token   token.Token // token.STRUCT
	Name    *Identifier
	Embeds  []*Identifier
	Fields  []*Identifier
	Methods []*FunctionLiteral
}

func (ss *StructStatement) statementNode()       {}
func (ss *StructStatement) TokenLiteral() string { return ss.Token.Literal }
func (ss *StructStatement) String() string {
	if ss == nil {
		return ""
	}
	var out bytes.Buffer
	out.WriteString("struct ")
	if ss.Name != nil {
		out.WriteString(ss.Name.String())
	}
	out.WriteString(" { ")
	hasBody := false
	for _, e := range ss.Embeds {
		if e != nil {
			if hasBody {
				out.WriteString(" ")
			}
			out.WriteString("embed " + e.String() + ";")
			hasBody = true
		}
	}
	if len(ss.Fields) > 0 {
		if hasBody {
			out.WriteString(" ")
		}
		var fieldStrs []string
		for _, f := range ss.Fields {
			if f != nil {
				fieldStrs = append(fieldStrs, f.String())
			}
		}
		out.WriteString(strings.Join(fieldStrs, ", "))
		hasBody = true
	}
	for _, m := range ss.Methods {
		if m != nil {
			if hasBody {
				out.WriteString(" ")
			}
			out.WriteString(m.String())
			hasBody = true
		}
	}
	out.WriteString(" }")
	return out.String()
}

type EnumEntry struct {
	Name  *Identifier
	Value Expression
}

type EnumStatement struct {
	Token   token.Token // token.ENUM
	Name    *Identifier
	Entries []*EnumEntry
}

func (es *EnumStatement) statementNode()       {}
func (es *EnumStatement) TokenLiteral() string { return es.Token.Literal }
func (es *EnumStatement) String() string {
	if es == nil {
		return ""
	}
	var out bytes.Buffer
	out.WriteString("enum ")
	if es.Name != nil {
		out.WriteString(es.Name.String())
	}
	out.WriteString(" { ")
	wrote := false
	for _, entry := range es.Entries {
		if entry == nil {
			continue
		}
		if wrote {
			out.WriteString(", ")
		}
		wrote = true
		if entry.Name != nil {
			out.WriteString(entry.Name.String())
		}
		if entry.Value != nil {
			out.WriteString(" = ")
			out.WriteString(entry.Value.String())
		}
	}
	out.WriteString(" }")
	return out.String()
}

type ExpressionStatement struct {
	Token      token.Token // first token of expression
	Expression Expression
}

func (es *ExpressionStatement) statementNode()       {}
func (es *ExpressionStatement) TokenLiteral() string { return es.Token.Literal }
func (es *ExpressionStatement) String() string {
	if es == nil {
		return ""
	}
	if es.Expression != nil {
		return es.Expression.String()
	}
	return ""
}

type BlockStatement struct {
	Token      token.Token // token.LBRACE
	Statements []Statement
}

func (bs *BlockStatement) statementNode()       {}
func (bs *BlockStatement) TokenLiteral() string { return bs.Token.Literal }
func (bs *BlockStatement) String() string {
	if bs == nil {
		return ""
	}
	var out bytes.Buffer
	for _, s := range bs.Statements {
		if s != nil {
			out.WriteString(s.String())
		}
	}
	return out.String()
}

type WhileStatement struct {
	Token     token.Token // token.WHILE
	Condition Expression
	Body      *BlockStatement
}

func (ws *WhileStatement) statementNode()       {}
func (ws *WhileStatement) TokenLiteral() string { return ws.Token.Literal }
func (ws *WhileStatement) String() string {
	if ws == nil {
		return ""
	}
	var out bytes.Buffer
	out.WriteString("while ")
	if ws.Condition != nil {
		out.WriteString(ws.Condition.String())
	}
	out.WriteString(" ")
	if ws.Body != nil {
		out.WriteString(ws.Body.String())
	}
	return out.String()
}

type BreakStatement struct {
	Token token.Token // token.BREAK
}

func (bs *BreakStatement) statementNode()       {}
func (bs *BreakStatement) TokenLiteral() string { return bs.Token.Literal }
func (bs *BreakStatement) String() string       { return "break;" }

type ContinueStatement struct {
	Token token.Token // token.CONTINUE
}

func (cs *ContinueStatement) statementNode()       {}
func (cs *ContinueStatement) TokenLiteral() string { return cs.Token.Literal }
func (cs *ContinueStatement) String() string       { return "continue;" }

// ---------------- Expressions ----------------

type Identifier struct {
	Token token.Token // token.IDENT
	Value string
}

func (i *Identifier) expressionNode()      {}
func (i *Identifier) TokenLiteral() string { return i.Token.Literal }
func (i *Identifier) String() string {
	if i == nil {
		return ""
	}
	return i.Value
}

type IntegerLiteral struct {
	Token    token.Token
	Value    int64
	BigValue *big.Int
}

func (il *IntegerLiteral) expressionNode()      {}
func (il *IntegerLiteral) TokenLiteral() string { return il.Token.Literal }
func (il *IntegerLiteral) String() string       { return il.Token.Literal }

type FloatLiteral struct {
	Token token.Token
	Value float64
}

func (fl *FloatLiteral) expressionNode()      {}
func (fl *FloatLiteral) TokenLiteral() string { return fl.Token.Literal }
func (fl *FloatLiteral) String() string       { return fl.Token.Literal }

type StringLiteral struct {
	Token token.Token
	Value string
}

func (sl *StringLiteral) expressionNode()      {}
func (sl *StringLiteral) TokenLiteral() string { return sl.Token.Literal }
func (sl *StringLiteral) String() string       { return sl.Token.Literal }

type BooleanLiteral struct {
	Token token.Token
	Value bool
}

func (b *BooleanLiteral) expressionNode()      {}
func (b *BooleanLiteral) TokenLiteral() string { return b.Token.Literal }
func (b *BooleanLiteral) String() string       { return b.Token.Literal }

type NullLiteral struct {
	Token token.Token
}

func (n *NullLiteral) expressionNode()      {}
func (n *NullLiteral) TokenLiteral() string { return n.Token.Literal }
func (n *NullLiteral) String() string       { return "null" }

type PrefixExpression struct {
	Token    token.Token // '!', '-'
	Operator string
	Right    Expression
}

func (pe *PrefixExpression) expressionNode()      {}
func (pe *PrefixExpression) TokenLiteral() string { return pe.Token.Literal }
func (pe *PrefixExpression) String() string {
	if pe == nil {
		return ""
	}
	var out bytes.Buffer
	out.WriteString("(")
	out.WriteString(pe.Operator)
	if pe.Right != nil {
		out.WriteString(pe.Right.String())
	}
	out.WriteString(")")
	return out.String()
}

type InfixExpression struct {
	Token    token.Token
	Left     Expression
	Operator string
	Right    Expression
}

func (oe *InfixExpression) expressionNode()      {}
func (oe *InfixExpression) TokenLiteral() string { return oe.Token.Literal }
func (oe *InfixExpression) String() string {
	if oe == nil {
		return ""
	}
	var out bytes.Buffer
	out.WriteString("(")
	if oe.Left != nil {
		out.WriteString(oe.Left.String())
	}
	out.WriteString(" " + oe.Operator + " ")
	if oe.Right != nil {
		out.WriteString(oe.Right.String())
	}
	out.WriteString(")")
	return out.String()
}

type IfExpression struct {
	Token       token.Token // token.IF
	Condition   Expression
	Consequence *BlockStatement
	Alternative *BlockStatement
}

func (ie *IfExpression) expressionNode()      {}
func (ie *IfExpression) TokenLiteral() string { return ie.Token.Literal }
func (ie *IfExpression) String() string {
	if ie == nil {
		return ""
	}
	var out bytes.Buffer
	out.WriteString("if ")
	if ie.Condition != nil {
		out.WriteString(ie.Condition.String())
	}
	out.WriteString(" ")
	if ie.Consequence != nil {
		out.WriteString(ie.Consequence.String())
	}
	if ie.Alternative != nil {
		out.WriteString(" else ")
		out.WriteString(ie.Alternative.String())
	}
	return out.String()
}

type FunctionLiteral struct {
	Token      token.Token // token.FUNCTION
	Parameters []*Identifier
	Defaults   map[string]Expression
	Body       *BlockStatement
	Name       string // optional named function: fn add(a, b) {...}
	IsAsync    bool
}

func (fl *FunctionLiteral) expressionNode()      {}
func (fl *FunctionLiteral) TokenLiteral() string { return fl.Token.Literal }
func (fl *FunctionLiteral) String() string {
	if fl == nil {
		return ""
	}
	var out bytes.Buffer
	var params []string
	for _, p := range fl.Parameters {
		if p == nil {
			continue
		}
		if fl.Defaults != nil {
			if defVal, ok := fl.Defaults[p.Value]; ok && defVal != nil {
				params = append(params, p.String()+" = "+defVal.String())
				continue
			}
		}
		params = append(params, p.String())
	}
	if fl.IsAsync {
		out.WriteString("async fn")
	} else {
		lit := fl.TokenLiteral()
		if lit == "" {
			lit = "fn"
		}
		out.WriteString(lit)
	}
	if fl.Name != "" {
		out.WriteString(" " + fl.Name)
	}
	out.WriteString("(")
	out.WriteString(strings.Join(params, ", "))
	out.WriteString(") ")
	if fl.Body != nil {
		out.WriteString(fl.Body.String())
	}
	return out.String()
}

type CallExpression struct {
	Token     token.Token // '('
	Function  Expression  // Identifier or FunctionLiteral
	Arguments []Expression
}

func (ce *CallExpression) expressionNode()      {}
func (ce *CallExpression) TokenLiteral() string { return ce.Token.Literal }
func (ce *CallExpression) String() string {
	if ce == nil {
		return ""
	}
	var out bytes.Buffer
	var args []string
	for _, a := range ce.Arguments {
		if a != nil {
			args = append(args, a.String())
		}
	}
	if ce.Function != nil {
		out.WriteString(ce.Function.String())
	}
	out.WriteString("(")
	out.WriteString(strings.Join(args, ", "))
	out.WriteString(")")
	return out.String()
}

type ArrayLiteral struct {
	Token    token.Token // '['
	Elements []Expression
}

func (al *ArrayLiteral) expressionNode()      {}
func (al *ArrayLiteral) TokenLiteral() string { return al.Token.Literal }
func (al *ArrayLiteral) String() string {
	if al == nil {
		return ""
	}
	var out bytes.Buffer
	var elements []string
	for _, el := range al.Elements {
		if el != nil {
			elements = append(elements, el.String())
		}
	}
	out.WriteString("[")
	out.WriteString(strings.Join(elements, ", "))
	out.WriteString("]")
	return out.String()
}

type TupleLiteral struct {
	Token    token.Token // '('
	Elements []Expression
}

func (tl *TupleLiteral) expressionNode()      {}
func (tl *TupleLiteral) TokenLiteral() string { return tl.Token.Literal }
func (tl *TupleLiteral) String() string {
	if tl == nil {
		return ""
	}
	var out bytes.Buffer
	var elements []string
	for _, el := range tl.Elements {
		if el != nil {
			elements = append(elements, el.String())
		}
	}
	out.WriteString("(")
	out.WriteString(strings.Join(elements, ", "))
	if len(tl.Elements) == 1 {
		out.WriteString(",")
	}
	out.WriteString(")")
	return out.String()
}

type HashEntry struct {
	Key   Expression
	Value Expression // nil if spread entry
}

type HashLiteral struct {
	Token   token.Token // '{'
	Pairs   map[Expression]Expression
	Entries []HashEntry
}

func (hl *HashLiteral) expressionNode()      {}
func (hl *HashLiteral) TokenLiteral() string { return hl.Token.Literal }
func (hl *HashLiteral) String() string {
	if hl == nil {
		return ""
	}
	var out bytes.Buffer
	var pairs []string
	if len(hl.Entries) > 0 {
		for _, entry := range hl.Entries {
			if entry.Key == nil {
				continue
			}
			if entry.Value == nil {
				pairs = append(pairs, entry.Key.String())
			} else {
				pairs = append(pairs, entry.Key.String()+": "+entry.Value.String())
			}
		}
	} else {
		for key, value := range hl.Pairs {
			if key == nil {
				continue
			}
			if value == nil {
				pairs = append(pairs, key.String())
			} else {
				pairs = append(pairs, key.String()+": "+value.String())
			}
		}
	}
	out.WriteString("{")
	out.WriteString(strings.Join(pairs, ", "))
	out.WriteString("}")
	return out.String()
}

type SpreadExpression struct {
	Token token.Token // token.ELLIPSIS
	Value Expression
}

func (se *SpreadExpression) expressionNode()      {}
func (se *SpreadExpression) TokenLiteral() string { return se.Token.Literal }
func (se *SpreadExpression) String() string {
	if se == nil {
		return ""
	}
	if se.Value != nil {
		return "..." + se.Value.String()
	}
	return "..."
}

type IndexExpression struct {
	Token token.Token // '['
	Left  Expression
	Index Expression
}

func (ie *IndexExpression) expressionNode()      {}
func (ie *IndexExpression) TokenLiteral() string { return ie.Token.Literal }
func (ie *IndexExpression) String() string {
	if ie == nil {
		return ""
	}
	var out bytes.Buffer
	out.WriteString("(")
	if ie.Left != nil {
		out.WriteString(ie.Left.String())
	}
	out.WriteString("[")
	if ie.Index != nil {
		out.WriteString(ie.Index.String())
	}
	out.WriteString("])")
	return out.String()
}

type SliceExpression struct {
	Token token.Token // '['
	Left  Expression
	Start Expression
	End   Expression
	Step  Expression
}

func (se *SliceExpression) expressionNode()      {}
func (se *SliceExpression) TokenLiteral() string { return se.Token.Literal }
func (se *SliceExpression) String() string {
	if se == nil {
		return ""
	}
	var out bytes.Buffer
	out.WriteString("(")
	if se.Left != nil {
		out.WriteString(se.Left.String())
	}
	out.WriteString("[")
	if se.Start != nil {
		out.WriteString(se.Start.String())
	}
	out.WriteString(":")
	if se.End != nil {
		out.WriteString(se.End.String())
	}
	if se.Step != nil {
		out.WriteString(":")
		out.WriteString(se.Step.String())
	}
	out.WriteString("])")
	return out.String()
}

type DotExpression struct {
	Token token.Token // token.DOT
	Left  Expression
	Field *Identifier
}

func (de *DotExpression) expressionNode()      {}
func (de *DotExpression) TokenLiteral() string { return de.Token.Literal }
func (de *DotExpression) String() string {
	if de == nil {
		return ""
	}
	var leftStr, fieldStr string
	if de.Left != nil {
		leftStr = de.Left.String()
	}
	if de.Field != nil {
		fieldStr = de.Field.String()
	}
	return leftStr + "." + fieldStr
}

type MatchClause struct {
	Values []Expression // nil indicates default
	Guard  Expression   // optional if <condition>
	Body   *BlockStatement
}

type MatchExpression struct {
	Token   token.Token // token.MATCH
	Subject Expression
	Clauses []*MatchClause
}

func (me *MatchExpression) expressionNode()      {}
func (me *MatchExpression) TokenLiteral() string { return me.Token.Literal }
func (me *MatchExpression) String() string {
	if me == nil {
		return ""
	}
	var out bytes.Buffer
	out.WriteString("match ")
	if me.Subject != nil {
		out.WriteString(me.Subject.String())
	}
	out.WriteString(" { ")
	for _, c := range me.Clauses {
		if c == nil {
			continue
		}
		if len(c.Values) == 0 {
			out.WriteString("default => ")
		} else {
			var vals []string
			for _, v := range c.Values {
				if v != nil {
					vals = append(vals, v.String())
				}
			}
			out.WriteString("case " + strings.Join(vals, ", "))
			if c.Guard != nil {
				out.WriteString(" if " + c.Guard.String())
			}
			out.WriteString(" => ")
		}
		if c.Body != nil {
			out.WriteString(c.Body.String())
		}
		out.WriteString(" ")
	}
	out.WriteString("}")
	return out.String()
}

type SpawnExpression struct {
	Token token.Token // token.SPAWN
	Call  Expression
}

func (se *SpawnExpression) expressionNode()      {}
func (se *SpawnExpression) TokenLiteral() string { return se.Token.Literal }
func (se *SpawnExpression) String() string {
	if se == nil {
		return ""
	}
	if se.Call != nil {
		return "spawn " + se.Call.String()
	}
	return "spawn"
}

type ActorExpression struct {
	Token        token.Token // token.ACTOR
	Handler      Expression
	InitialState Expression
	Name         Expression
}

func (ae *ActorExpression) expressionNode()      {}
func (ae *ActorExpression) TokenLiteral() string { return ae.Token.Literal }
func (ae *ActorExpression) String() string {
	if ae == nil {
		return ""
	}
	if ae.Handler != nil {
		if ae.InitialState != nil {
			return "actor(" + ae.Handler.String() + ", " + ae.InitialState.String() + ")"
		}
		return "actor " + ae.Handler.String()
	}
	return "actor"
}

type TryExpression struct {
	Token token.Token // token.QUESTION
	Value Expression
}

func (te *TryExpression) expressionNode()      {}
func (te *TryExpression) TokenLiteral() string { return te.Token.Literal }
func (te *TryExpression) String() string {
	if te == nil {
		return ""
	}
	if te.Value != nil {
		return te.Value.String() + "?"
	}
	return "?"
}

type PipeExpression struct {
	Token token.Token // token.PIPE_OP
	Left  Expression
	Right Expression
}

func (pe *PipeExpression) expressionNode()      {}
func (pe *PipeExpression) TokenLiteral() string { return pe.Token.Literal }
func (pe *PipeExpression) String() string {
	if pe == nil {
		return ""
	}
	var leftStr, rightStr string
	if pe.Left != nil {
		leftStr = pe.Left.String()
	}
	if pe.Right != nil {
		rightStr = pe.Right.String()
	}
	return "(" + leftStr + " |> " + rightStr + ")"
}

type ArrayPattern struct {
	Token    token.Token // token.LBRACKET
	Elements []Expression // *Identifier or *RestPattern
}

func (ap *ArrayPattern) expressionNode()      {}
func (ap *ArrayPattern) TokenLiteral() string { return ap.Token.Literal }
func (ap *ArrayPattern) String() string {
	if ap == nil {
		return ""
	}
	var out bytes.Buffer
	var elements []string
	for _, el := range ap.Elements {
		if el != nil {
			elements = append(elements, el.String())
		}
	}
	out.WriteString("[")
	out.WriteString(strings.Join(elements, ", "))
	out.WriteString("]")
	return out.String()
}

type RestPattern struct {
	Token  token.Token // token.ELLIPSIS
	Target *Identifier
}

func (rp *RestPattern) expressionNode()      {}
func (rp *RestPattern) TokenLiteral() string { return rp.Token.Literal }
func (rp *RestPattern) String() string {
	if rp == nil {
		return ""
	}
	if rp.Target != nil {
		return "..." + rp.Target.String()
	}
	return "..."
}

type HashPattern struct {
	Token token.Token // token.LBRACE
	Keys  []*Identifier
}

func (hp *HashPattern) expressionNode()      {}
func (hp *HashPattern) TokenLiteral() string { return hp.Token.Literal }
func (hp *HashPattern) String() string {
	if hp == nil {
		return ""
	}
	var out bytes.Buffer
	var keys []string
	for _, k := range hp.Keys {
		if k != nil {
			keys = append(keys, k.String())
		}
	}
	out.WriteString("{ ")
	out.WriteString(strings.Join(keys, ", "))
	out.WriteString(" }")
	return out.String()
}

type TuplePattern struct {
	Token    token.Token // token.LPAREN
	Elements []Expression // *Identifier or *RestPattern or nested patterns
}

func (tp *TuplePattern) expressionNode()      {}
func (tp *TuplePattern) TokenLiteral() string { return tp.Token.Literal }
func (tp *TuplePattern) String() string {
	if tp == nil {
		return ""
	}
	var out bytes.Buffer
	var elements []string
	for _, el := range tp.Elements {
		if el != nil {
			elements = append(elements, el.String())
		}
	}
	out.WriteString("(")
	out.WriteString(strings.Join(elements, ", "))
	if len(tp.Elements) == 1 {
		out.WriteString(",")
	}
	out.WriteString(")")
	return out.String()
}

type AwaitExpression struct {
	Token token.Token // token.AWAIT
	Value Expression
}

func (ae *AwaitExpression) expressionNode()      {}
func (ae *AwaitExpression) TokenLiteral() string { return ae.Token.Literal }
func (ae *AwaitExpression) String() string {
	if ae == nil {
		return ""
	}
	if ae.Value != nil {
		return "await " + ae.Value.String()
	}
	return "await"
}

type YieldExpression struct {
	Token token.Token // token.YIELD
	Value Expression
}

func (ye *YieldExpression) expressionNode()      {}
func (ye *YieldExpression) TokenLiteral() string { return ye.Token.Literal }
func (ye *YieldExpression) String() string {
	if ye == nil {
		return ""
	}
	if ye.Value != nil {
		return "yield " + ye.Value.String()
	}
	return "yield"
}

type ComptimeExpression struct {
	Token token.Token // token.COMPTIME
	Body  *BlockStatement
	Value Expression
}

func (ce *ComptimeExpression) expressionNode()      {}
func (ce *ComptimeExpression) TokenLiteral() string { return ce.Token.Literal }
func (ce *ComptimeExpression) String() string {
	if ce == nil {
		return ""
	}
	if ce.Body != nil {
		return "comptime " + ce.Body.String()
	}
	if ce.Value != nil {
		return "comptime " + ce.Value.String()
	}
	return "comptime"
}

// ---------------- Enterprise Language AST Nodes ----------------

type TernaryExpression struct {
	Token       token.Token // token.QUESTION '?'
	Condition   Expression
	Consequence Expression
	Alternative Expression
}

func (te *TernaryExpression) expressionNode()      {}
func (te *TernaryExpression) TokenLiteral() string { return te.Token.Literal }
func (te *TernaryExpression) String() string {
	if te == nil {
		return ""
	}
	var condStr, consStr, altStr string
	if te.Condition != nil {
		condStr = te.Condition.String()
	}
	if te.Consequence != nil {
		consStr = te.Consequence.String()
	}
	if te.Alternative != nil {
		altStr = te.Alternative.String()
	}
	return fmt.Sprintf("(%s ? %s : %s)", condStr, consStr, altStr)
}

type NullCoalesceExpression struct {
	Token token.Token // token.COALESCE '??'
	Left  Expression
	Right Expression
}

func (nce *NullCoalesceExpression) expressionNode()      {}
func (nce *NullCoalesceExpression) TokenLiteral() string { return nce.Token.Literal }
func (nce *NullCoalesceExpression) String() string {
	if nce == nil {
		return ""
	}
	var leftStr, rightStr string
	if nce.Left != nil {
		leftStr = nce.Left.String()
	}
	if nce.Right != nil {
		rightStr = nce.Right.String()
	}
	return fmt.Sprintf("(%s ?? %s)", leftStr, rightStr)
}

type OptionalDotExpression struct {
	Token token.Token // token.QUESTION_DOT '?.'
	Left  Expression
	Field *Identifier
}

func (ode *OptionalDotExpression) expressionNode()      {}
func (ode *OptionalDotExpression) TokenLiteral() string { return ode.Token.Literal }
func (ode *OptionalDotExpression) String() string {
	if ode == nil {
		return ""
	}
	var leftStr, fieldStr string
	if ode.Left != nil {
		leftStr = ode.Left.String()
	}
	if ode.Field != nil {
		fieldStr = ode.Field.String()
	}
	return leftStr + "?." + fieldStr
}

type OptionalIndexExpression struct {
	Token token.Token // token.QUESTION_DOT '?.'
	Left  Expression
	Index Expression
}

func (oie *OptionalIndexExpression) expressionNode()      {}
func (oie *OptionalIndexExpression) TokenLiteral() string { return oie.Token.Literal }
func (oie *OptionalIndexExpression) String() string {
	if oie == nil {
		return ""
	}
	var leftStr, idxStr string
	if oie.Left != nil {
		leftStr = oie.Left.String()
	}
	if oie.Index != nil {
		idxStr = oie.Index.String()
	}
	return leftStr + "?." + "[" + idxStr + "]"
}

type OptionalCallExpression struct {
	Token     token.Token // token.QUESTION_DOT '?.'
	Function  Expression
	Arguments []Expression
}

func (oce *OptionalCallExpression) expressionNode()      {}
func (oce *OptionalCallExpression) TokenLiteral() string { return oce.Token.Literal }
func (oce *OptionalCallExpression) String() string {
	if oce == nil {
		return ""
	}
	var out bytes.Buffer
	var args []string
	for _, a := range oce.Arguments {
		if a != nil {
			args = append(args, a.String())
		}
	}
	if oce.Function != nil {
		out.WriteString(oce.Function.String())
	}
	out.WriteString("?.(")
	out.WriteString(strings.Join(args, ", "))
	out.WriteString(")")
	return out.String()
}

type InterpolatedStringLiteral struct {
	Token token.Token // token.FORMAT_STRING
	Parts []Expression
}

func (isl *InterpolatedStringLiteral) expressionNode()      {}
func (isl *InterpolatedStringLiteral) TokenLiteral() string { return isl.Token.Literal }
func (isl *InterpolatedStringLiteral) String() string {
	if isl == nil {
		return ""
	}
	var out bytes.Buffer
	out.WriteString("f\"")
	for _, p := range isl.Parts {
		if p == nil {
			continue
		}
		if sl, ok := p.(*StringLiteral); ok {
			esc := strings.ReplaceAll(sl.Value, "{", "{{")
			esc = strings.ReplaceAll(esc, "}", "}}")
			out.WriteString(esc)
		} else {
			out.WriteString("{")
			out.WriteString(p.String())
			out.WriteString("}")
		}
	}
	out.WriteString("\"")
	return out.String()
}
