package ast

import (
	"bramandscript/token"
	"strings"
	"testing"
)

func TestASTStringNilSafety(t *testing.T) {
	// Nil receivers and nil child pointers must not panic
	var nilProg *Program
	if nilProg.String() != "" {
		t.Errorf("nil Program String() = %q", nilProg.String())
	}

	nodes := []Node{
		&ReassignStatement{Operator: "="},
		&IndexAssignStatement{Operator: "+="},
		&ForInStatement{},
		&StructStatement{},
		&EnumStatement{Entries: []*EnumEntry{nil, {}}},
		&PrefixExpression{Operator: "-"},
		&InfixExpression{Operator: "+"},
		&IfExpression{},
		&FunctionLiteral{},
		&CallExpression{},
		&ArrayLiteral{Elements: []Expression{nil}},
		&TupleLiteral{Elements: []Expression{nil}},
		&HashLiteral{Entries: []HashEntry{{Key: nil, Value: nil}}},
		&IndexExpression{},
		&SliceExpression{},
		&DotExpression{},
		&MatchExpression{Clauses: []*MatchClause{nil, {Values: []Expression{nil}}}},
		&PipeExpression{},
		&ArrayPattern{Elements: []Expression{nil}},
		&HashPattern{Keys: []*Identifier{nil}},
		&TuplePattern{Elements: []Expression{nil}},
		&TernaryExpression{},
		&NullCoalesceExpression{},
		&OptionalDotExpression{},
		&OptionalIndexExpression{},
		&OptionalCallExpression{Arguments: []Expression{nil}},
		&InterpolatedStringLiteral{Parts: []Expression{nil}},
	}

	for i, n := range nodes {
		_ = n.String()
		if i < 0 {
			t.Fatal("unreachable")
		}
	}
}

func TestASTStringCompleteness(t *testing.T) {
	// 1. StructStatement includes Embeds
	ss := &StructStatement{
		Token:  token.Token{Type: token.STRUCT, Literal: "struct"},
		Name:   &Identifier{Value: "Admin"},
		Embeds: []*Identifier{{Value: "User"}},
		Fields: []*Identifier{{Value: "role"}},
	}
	if !strings.Contains(ss.String(), "embed User;") {
		t.Errorf("StructStatement.String() missing embed: %q", ss.String())
	}

	// 2. FunctionLiteral includes async modifier
	fl := &FunctionLiteral{
		Token:   token.Token{Type: token.ASYNC, Literal: "async"},
		IsAsync: true,
		Name:    "fetch",
		Body:    &BlockStatement{},
	}
	if !strings.HasPrefix(fl.String(), "async fn fetch(") {
		t.Errorf("FunctionLiteral.String() missing async fn: %q", fl.String())
	}

	// 3. InterpolatedStringLiteral wraps expressions in {}
	isl := &InterpolatedStringLiteral{
		Parts: []Expression{
			&StringLiteral{Value: "Hello, "},
			&Identifier{Value: "name"},
			&StringLiteral{Value: " {ok}"},
		},
	}
	wantInterp := `f"Hello, {name} {{ok}}"`
	if isl.String() != wantInterp {
		t.Errorf("InterpolatedStringLiteral.String() = %q, want %q", isl.String(), wantInterp)
	}

	// 4. MatchExpression renders case values, guard, and default accurately
	me := &MatchExpression{
		Subject: &Identifier{Value: "x"},
		Clauses: []*MatchClause{
			{
				Values: []Expression{&IntegerLiteral{Token: token.Token{Literal: "1"}, Value: 1}},
				Guard:  &BooleanLiteral{Token: token.Token{Literal: "true"}, Value: true},
				Body:   &BlockStatement{},
			},
			{
				Values: nil,
				Body:   &BlockStatement{},
			},
		},
	}
	ms := me.String()
	if !strings.Contains(ms, "case 1 if true =>") || !strings.Contains(ms, "default =>") {
		t.Errorf("MatchExpression.String() inaccurate: %q", ms)
	}
}
