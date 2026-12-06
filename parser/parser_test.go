package parser

import (
	"bramandscript/ast"
	"bramandscript/lexer"
	"testing"
)

func TestLetStatements(t *testing.T) {
	input := `
	let x = 5;
	let y = 10.5;
	let foobar = "universe";
	`

	l := lexer.New(input)
	p := New(l)

	program := p.ParseProgram()
	checkParserErrors(t, p)

	if len(program.Statements) != 3 {
		t.Fatalf("program.Statements does not contain 3 statements. got=%d", len(program.Statements))
	}

	tests := []struct {
		expectedIdentifier string
	}{
		{"x"},
		{"y"},
		{"foobar"},
	}

	for i, tt := range tests {
		stmt := program.Statements[i]
		letStmt, ok := stmt.(*ast.LetStatement)
		if !ok {
			t.Fatalf("stmt is not *ast.LetStatement. got=%T", stmt)
		}
		if letStmt.Name.Value != tt.expectedIdentifier {
			t.Fatalf("letStmt.Name.Value not %s. got=%s", tt.expectedIdentifier, letStmt.Name.Value)
		}
	}
}

func TestOperatorPrecedenceParsing(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{
			"-a * b",
			"((-a) * b)",
		},
		{
			"!-a",
			"(!(-a))",
		},
		{
			"a + b + c",
			"((a + b) + c)",
		},
		{
			"a * b * c",
			"((a * b) * c)",
		},
		{
			"a * b / c",
			"((a * b) / c)",
		},
		{
			"a + b * c + d / e - f",
			"(((a + (b * c)) + (d / e)) - f)",
		},
		{
			"3 + 4; -5 * 5",
			"(3 + 4)((-5) * 5)",
		},
		{
			"5 > 4 == 3 < 4",
			"((5 > 4) == (3 < 4))",
		},
		{
			"5 < 4 != 3 > 4",
			"((5 < 4) != (3 > 4))",
		},
		{
			"3 + 4 * 5 == 3 * 1 + 4 * 5",
			"((3 + (4 * 5)) == ((3 * 1) + (4 * 5)))",
		},
		{
			"true == false",
			"(true == false)",
		},
		{
			"a && b || c",
			"((a && b) || c)",
		},
		{
			"1 + (2 + 3) + 4",
			"((1 + (2 + 3)) + 4)",
		},
		{
			"!(true == true)",
			"(!(true == true))",
		},
		{
			"a + add(b * c) + d",
			"((a + add((b * c))) + d)",
		},
		{
			"add(a, b, 1, 2 * 3, 4 + 5, add(6, 7 * 8))",
			"add(a, b, 1, (2 * 3), (4 + 5), add(6, (7 * 8)))",
		},
		{
			"a * [1, 2, 3, 4][b * c] * d",
			"((a * ([1, 2, 3, 4][(b * c)])) * d)",
		},
		{
			"ch <- 42",
			"(ch <- 42)",
		},
		{
			"<-ch",
			"(<-ch)",
		},
		{
			"ch <- 1 + 2",
			"(ch <- (1 + 2))",
		},
	}

	for _, tt := range tests {
		l := lexer.New(tt.input)
		p := New(l)
		program := p.ParseProgram()
		checkParserErrors(t, p)

		actual := program.String()
		if actual != tt.expected {
			t.Errorf("expected=%q, got=%q", tt.expected, actual)
		}
	}
}

func checkParserErrors(t *testing.T, p *Parser) {
	errors := p.Errors()
	if len(errors) == 0 {
		return
	}

	t.Errorf("parser has %d errors", len(errors))
	for _, msg := range errors {
		t.Errorf("parser error: %q", msg)
	}
	t.FailNow()
}

func TestSpawnParsing(t *testing.T) {
	input := "spawn worker(10);"
	l := lexer.New(input)
	p := New(l)
	program := p.ParseProgram()
	checkParserErrors(t, p)

	if len(program.Statements) != 1 {
		t.Fatalf("program.Statements does not contain 1 statement. got=%d", len(program.Statements))
	}

	stmt, ok := program.Statements[0].(*ast.ExpressionStatement)
	if !ok {
		t.Fatalf("program.Statements[0] is not *ast.ExpressionStatement. got=%T", program.Statements[0])
	}

	spawnExp, ok := stmt.Expression.(*ast.SpawnExpression)
	if !ok {
		t.Fatalf("stmt.Expression is not *ast.SpawnExpression. got=%T", stmt.Expression)
	}

	callExp, ok := spawnExp.Call.(*ast.CallExpression)
	if !ok {
		t.Fatalf("spawnExp.Call is not *ast.CallExpression. got=%T", spawnExp.Call)
	}

	if callExp.Function.String() != "worker" {
		t.Errorf("callExp.Function is not 'worker'. got=%s", callExp.Function.String())
	}
	if len(callExp.Arguments) != 1 {
		t.Fatalf("callExp.Arguments does not contain 1 argument. got=%d", len(callExp.Arguments))
	}
}

func TestSliceExpressionsWithStep(t *testing.T) {
	tests := []struct {
		input       string
		hasStart    bool
		hasEnd      bool
		hasStep     bool
	}{
		{"arr[:]", false, false, false},
		{"arr[::]", false, false, false},
		{"arr[::2]", false, false, true},
		{"arr[1::2]", true, false, true},
		{"arr[:4:2]", false, true, true},
		{"arr[1:4:2]", true, true, true},
	}

	for _, tt := range tests {
		l := lexer.New(tt.input)
		p := New(l)
		program := p.ParseProgram()
		checkParserErrors(t, p)

		if len(program.Statements) != 1 {
			t.Fatalf("[%s] expected 1 statement, got=%d", tt.input, len(program.Statements))
		}
		stmt, ok := program.Statements[0].(*ast.ExpressionStatement)
		if !ok {
			t.Fatalf("[%s] stmt is not ExpressionStatement", tt.input)
		}
		sliceExp, ok := stmt.Expression.(*ast.SliceExpression)
		if !ok {
			t.Fatalf("[%s] expr is not SliceExpression", tt.input)
		}

		if (sliceExp.Start != nil) != tt.hasStart {
			t.Errorf("[%s] hasStart mismatch: want=%v got=%v", tt.input, tt.hasStart, sliceExp.Start != nil)
		}
		if (sliceExp.End != nil) != tt.hasEnd {
			t.Errorf("[%s] hasEnd mismatch: want=%v got=%v", tt.input, tt.hasEnd, sliceExp.End != nil)
		}
		if (sliceExp.Step != nil) != tt.hasStep {
			t.Errorf("[%s] hasStep mismatch: want=%v got=%v", tt.input, tt.hasStep, sliceExp.Step != nil)
		}
	}
}

func TestTryCatchParsing(t *testing.T) {
	input := `
	try {
		let a = 10 / 0;
	} catch err {
		print(err);
	} finally {
		print("done");
	}
	`
	l := lexer.New(input)
	p := New(l)
	prog := p.ParseProgram()
	checkParserErrors(t, p)

	if len(prog.Statements) != 1 {
		t.Fatalf("expected 1 statement, got=%d", len(prog.Statements))
	}
	tc, ok := prog.Statements[0].(*ast.TryCatchStatement)
	if !ok {
		t.Fatalf("expected *ast.TryCatchStatement, got=%T", prog.Statements[0])
	}
	if tc.CatchVar == nil || tc.CatchVar.Value != "err" {
		t.Fatalf("expected catch var 'err', got=%v", tc.CatchVar)
	}
	if tc.Block == nil || len(tc.Block.Statements) != 1 {
		t.Fatalf("expected 1 statement in try block, got=%v", tc.Block)
	}
	if tc.CatchBlock == nil || len(tc.CatchBlock.Statements) != 1 {
		t.Fatalf("expected 1 statement in catch block, got=%v", tc.CatchBlock)
	}
	if tc.FinallyBlock == nil || len(tc.FinallyBlock.Statements) != 1 {
		t.Fatalf("expected 1 statement in finally block, got=%v", tc.FinallyBlock)
	}
}

func TestEnterpriseSyntaxParsing(t *testing.T) {
	// 1. Ternary expression
	inputTernary := `let res = active ? 100 : 200;`
	p := New(lexer.New(inputTernary))
	prog := p.ParseProgram()
	checkParserErrors(t, p)
	stmt := prog.Statements[0].(*ast.LetStatement)
	tern, ok := stmt.Value.(*ast.TernaryExpression)
	if !ok {
		t.Fatalf("expected *ast.TernaryExpression, got=%T", stmt.Value)
	}
	if tern.Condition.String() != "active" {
		t.Fatalf("expected condition 'active', got=%s", tern.Condition.String())
	}

	// 2. Null-coalescing and nullish assignment
	inputCoalesce := `
	let val = x ?? 42;
	x ??= 10;
	`
	p = New(lexer.New(inputCoalesce))
	prog = p.ParseProgram()
	checkParserErrors(t, p)
	stmt1 := prog.Statements[0].(*ast.LetStatement)
	if _, ok := stmt1.Value.(*ast.NullCoalesceExpression); !ok {
		t.Fatalf("expected *ast.NullCoalesceExpression, got=%T", stmt1.Value)
	}
	stmt2 := prog.Statements[1].(*ast.ReassignStatement)
	if stmt2.Operator != "??=" {
		t.Fatalf("expected operator '??=', got=%s", stmt2.Operator)
	}

	// 3. Optional chaining
	inputOpt := `
	let a = user?.profile?.name;
	let b = matrix?.[row];
	let c = service?.start(1, 2);
	`
	p = New(lexer.New(inputOpt))
	prog = p.ParseProgram()
	checkParserErrors(t, p)
	optStmt1 := prog.Statements[0].(*ast.LetStatement)
	if _, ok := optStmt1.Value.(*ast.OptionalDotExpression); !ok {
		t.Fatalf("expected *ast.OptionalDotExpression, got=%T", optStmt1.Value)
	}
	optStmt2 := prog.Statements[1].(*ast.LetStatement)
	if _, ok := optStmt2.Value.(*ast.OptionalIndexExpression); !ok {
		t.Fatalf("expected *ast.OptionalIndexExpression, got=%T", optStmt2.Value)
	}

	// 4. String interpolation
	inputInterp := `let msg = f"Hello, {name}! Count: {count + 1}.";`
	p = New(lexer.New(inputInterp))
	prog = p.ParseProgram()
	checkParserErrors(t, p)
	interpStmt := prog.Statements[0].(*ast.LetStatement)
	interp, ok := interpStmt.Value.(*ast.InterpolatedStringLiteral)
	if !ok {
		t.Fatalf("expected *ast.InterpolatedStringLiteral, got=%T", interpStmt.Value)
	}
	if len(interp.Parts) != 5 {
		t.Fatalf("expected 5 parts, got=%d", len(interp.Parts))
	}
}

func TestNestedTernaryConsequenceParsing(t *testing.T) {
	// Nested ternary in consequence: a ? b ? c : d : e
	input := `let res = a ? b ? 1 : 2 : 3;`
	p := New(lexer.New(input))
	prog := p.ParseProgram()
	checkParserErrors(t, p)

	stmt := prog.Statements[0].(*ast.LetStatement)
	outerTern, ok := stmt.Value.(*ast.TernaryExpression)
	if !ok {
		t.Fatalf("expected outer *ast.TernaryExpression, got=%T", stmt.Value)
	}

	innerTern, ok := outerTern.Consequence.(*ast.TernaryExpression)
	if !ok {
		t.Fatalf("expected inner *ast.TernaryExpression in consequence, got=%T", outerTern.Consequence)
	}

	if innerTern.Condition.String() != "b" {
		t.Errorf("expected inner condition 'b', got=%s", innerTern.Condition.String())
	}
	if outerTern.Alternative.String() != "3" {
		t.Errorf("expected outer alternative '3', got=%s", outerTern.Alternative.String())
	}
}

func TestInterpolatedStringEscapeSequences(t *testing.T) {
	input := `let msg = f"Line1\nLine2\tTab\x41\u0042\{escaped\}";`
	p := New(lexer.New(input))
	prog := p.ParseProgram()
	checkParserErrors(t, p)

	stmt := prog.Statements[0].(*ast.LetStatement)
	interp, ok := stmt.Value.(*ast.InterpolatedStringLiteral)
	if !ok {
		t.Fatalf("expected *ast.InterpolatedStringLiteral, got=%T", stmt.Value)
	}

	if len(interp.Parts) != 1 {
		t.Fatalf("expected 1 part (literal with escaped braces), got=%d", len(interp.Parts))
	}

	strLit := interp.Parts[0].(*ast.StringLiteral)
	expected := "Line1\nLine2\tTabAB{escaped}"
	if strLit.Value != expected {
		t.Errorf("expected unescaped string %q, got %q", expected, strLit.Value)
	}
}

func TestRegressionParserFixes(t *testing.T) {
	t.Run("TernaryWithParensAndBrackets", func(t *testing.T) {
		cases := []string{
			`let x = true ? (1 + 2) : 4;`,
			`let x = false ? [1, 2] : [3, 4];`,
			`let x = foo(a? + 1, b ? 10 : 20);`,
			`let x = cond ? {a: 1} : {b: 2};`,
		}
		for _, src := range cases {
			p := New(lexer.New(src))
			_ = p.ParseProgram()
			if len(p.Errors()) > 0 || len(p.SyntaxErrors) > 0 {
				t.Fatalf("unexpected parse errors for %q: errors=%v syntax=%v", src, p.Errors(), p.SyntaxErrors)
			}
		}
	})

	t.Run("BareReturnBeforeClosingBraceAndLoopSemicolons", func(t *testing.T) {
		cases := []string{
			`fn f() { return }`,
			`fn f() { return };`,
			`for x in [1, 2] { };`,
			`while false { };`,
			"fn f() {}\n[1, 2]",
		}
		for _, src := range cases {
			p := New(lexer.New(src))
			_ = p.ParseProgram()
			if len(p.Errors()) > 0 || len(p.SyntaxErrors) > 0 {
				t.Fatalf("unexpected parse errors for %q: errors=%v syntax=%v", src, p.Errors(), p.SyntaxErrors)
			}
		}
	})

	t.Run("UnifiedSyntaxErrorsAndUnclosedBlocks", func(t *testing.T) {
		badCases := []string{
			`fn f(a, a) { return a }`,
			`struct S { x, x }`,
			`struct S { fn m() {} fn m() {} }`,
			`match 1 { default => { 1 } default => { 2 } }`,
			`if true { let x = 1`,
			`struct S { x`,
			`enum E { A`,
			`match 1 { case 1 => { 1 }`,
		}
		for _, src := range badCases {
			p := New(lexer.New(src))
			_ = p.ParseProgram()
			if len(p.SyntaxErrors) == 0 || len(p.Errors()) == 0 {
				t.Fatalf("expected unified SyntaxErrors & Errors for invalid input %q, got SyntaxErrors=%v Errors=%v",
					src, p.SyntaxErrors, p.Errors())
			}
		}
	})
}

func TestParserAuditFixes(t *testing.T) {
	t.Run("PARS01_ParenConditionsWithTrailingOps", func(t *testing.T) {
		cases := []struct {
			input    string
			expected string
		}{
			{`if (a + 1) * 2 == 10 { return 1; }`, `if ((((a + 1) * 2) == 10))`},
			{`while (x) && y { break; }`, `while (x && y)`},
			{`if (a) { 1 } else if (b) && c { 2 }`, ``},
		}
		for _, tc := range cases {
			p := New(lexer.New(tc.input))
			prog := p.ParseProgram()
			checkParserErrors(t, p)
			if len(prog.Statements) != 1 {
				t.Fatalf("%q: expected 1 statement, got %d", tc.input, len(prog.Statements))
			}
			if tc.input == `while (x) && y { break; }` {
				ws, ok := prog.Statements[0].(*ast.WhileStatement)
				if !ok || ws.Condition.String() != `(x && y)` {
					t.Fatalf("unexpected while condition: %v", prog.Statements[0])
				}
			}
		}
	})

	t.Run("PARS02_PostfixTryInsideTernaryAndPrecedence", func(t *testing.T) {
		// cond ? foo()? : bar
		p := New(lexer.New(`let r = cond ? foo()? : bar;`))
		prog := p.ParseProgram()
		checkParserErrors(t, p)
		ls := prog.Statements[0].(*ast.LetStatement)
		tern, ok := ls.Value.(*ast.TernaryExpression)
		if !ok {
			t.Fatalf("expected TernaryExpression, got %T", ls.Value)
		}
		if _, ok := tern.Consequence.(*ast.TryExpression); !ok {
			t.Fatalf("expected TryExpression consequence, got %T", tern.Consequence)
		}

		// x()?.y
		p = New(lexer.New(`let y = x()?.y;`))
		prog = p.ParseProgram()
		checkParserErrors(t, p)
		ls = prog.Statements[0].(*ast.LetStatement)
		if _, ok := ls.Value.(*ast.OptionalDotExpression); !ok {
			t.Fatalf("expected OptionalDotExpression, got %T", ls.Value)
		}

		// Postfix ? higher precedence than + and !
		p = New(lexer.New(`let s = 1 + foo()?; let n = !bar()?;`))
		prog = p.ParseProgram()
		checkParserErrors(t, p)
		ls1 := prog.Statements[0].(*ast.LetStatement)
		if ls1.Value.String() != "(1 + foo()?)" {
			t.Fatalf("expected (1 + foo()?), got %q", ls1.Value.String())
		}
		ls2 := prog.Statements[1].(*ast.LetStatement)
		if ls2.Value.String() != "(!bar()?)" {
			t.Fatalf("expected (!bar()?), got %q", ls2.Value.String())
		}

		// Cross-statement boundary does not swallow next line's ternary
		p = New(lexer.New("let a = foo()?\nlet b = cond ? 1 : 2"))
		prog = p.ParseProgram()
		checkParserErrors(t, p)
		if len(prog.Statements) != 2 {
			t.Fatalf("expected 2 statements, got %d", len(prog.Statements))
		}
	})

	t.Run("PARS04_RejectKeywordVarsBadParamsDestructuringAndTrailingCommas", func(t *testing.T) {
		badInputs := []string{
			`let if = 1;`,
			`const return = 2;`,
			`let true = 3;`,
			`fn f(if) { return 1; }`,
			`fn f(123) { return 1; }`,
			`fn f(a,) { return a; }`,
			`foo(1,)`,
			`[1, 2,]`,
			`let [123] = arr;`,
			`let [a b] = arr;`,
			`let [if] = arr;`,
			`let [a, b`,
			`let (123) = tup;`,
			`let {123} = obj;`,
			`struct S { fn() {} }`,
			`f"bad {1 2}"`,
			`let x = +;`,
			`if { }`,
			`match { }`,
		}
		for _, src := range badInputs {
			p := New(lexer.New(src))
			prog := p.ParseProgram()
			if len(p.Errors()) == 0 || len(p.SyntaxErrors) == 0 {
				t.Errorf("expected syntax error for invalid input %q, got none (ast=%q)", src, prog.String())
			}
			// Ensure String() on partially parsed program never panics
			_ = prog.String()
		}

		// Soft keywords required by language/stdlib compatibility: fn(yield) and let spawn
		softCases := []string{
			`let g = fn(yield) { yield 10; };`,
			`let spawn = fn() { return 1; };`,
		}
		for _, src := range softCases {
			p := New(lexer.New(src))
			_ = p.ParseProgram()
			checkParserErrors(t, p)
		}
	})

	t.Run("InterpolatedNestedBackticksAndLineOffset", func(t *testing.T) {
		p := New(lexer.New("let s = f\"a {`b ${x}`}\";"))
		prog := p.ParseProgram()
		checkParserErrors(t, p)
		if len(prog.Statements) != 1 {
			t.Fatalf("expected 1 statement, got %d", len(prog.Statements))
		}

		// Error on line 2 inside multi-line f-string reports line 2, not line 1
		p = New(lexer.New("let s = f\"line1\nline2 {1 2}\";"))
		_ = p.ParseProgram()
		if len(p.SyntaxErrors) == 0 {
			t.Fatal("expected syntax error for trailing token inside f-string")
		}
		if p.SyntaxErrors[0].Line != 2 {
			t.Errorf("expected error on line 2, got line %d (%+v)", p.SyntaxErrors[0].Line, p.SyntaxErrors[0])
		}
	})
}

func TestParserAudit_TernaryWithPostfixTryFollowedByMinus(t *testing.T) {
	// [PARS-02] Regression: postfix '?' followed by binary '-' (which also has a prefixParseFn)
	// inside a ternary consequence must not consume the outer ternary ':'.
	p := New(lexer.New(`let r = cond ? foo()? - 1 : bar;`))
	prog := p.ParseProgram()
	checkParserErrors(t, p)
	if len(prog.Statements) != 1 {
		t.Fatalf("expected 1 statement, got %d", len(prog.Statements))
	}
	ls, ok := prog.Statements[0].(*ast.LetStatement)
	if !ok {
		t.Fatalf("expected LetStatement, got %T", prog.Statements[0])
	}
	tern, ok := ls.Value.(*ast.TernaryExpression)
	if !ok {
		t.Fatalf("expected TernaryExpression, got %T (%s)", ls.Value, ls.Value.String())
	}
	infix, ok := tern.Consequence.(*ast.InfixExpression)
	if !ok || infix.Operator != "-" {
		t.Fatalf("expected InfixExpression '-' consequence, got %T (%s)", tern.Consequence, tern.Consequence.String())
	}
	if _, ok := infix.Left.(*ast.TryExpression); !ok {
		t.Fatalf("expected TryExpression on left of '-', got %T", infix.Left)
	}

	// Additional [PARS-02] forms:
	// 1. Ternary with unary -1
	p = New(lexer.New(`let a = (x == 1) ? -1 : 1;`))
	prog = p.ParseProgram()
	checkParserErrors(t, p)
	tern1, ok := prog.Statements[0].(*ast.LetStatement).Value.(*ast.TernaryExpression)
	if !ok {
		t.Fatalf("expected TernaryExpression for unary -1, got %T", prog.Statements[0])
	}
	if _, ok := tern1.Consequence.(*ast.PrefixExpression); !ok {
		t.Fatalf("expected PrefixExpression '-' consequence, got %T", tern1.Consequence)
	}

	// 2. Top-level postfix '?' followed by binary '-'
	p = New(lexer.New(`let b = a()? - 1;`))
	prog = p.ParseProgram()
	checkParserErrors(t, p)
	infix2, ok := prog.Statements[0].(*ast.LetStatement).Value.(*ast.InfixExpression)
	if !ok || infix2.Operator != "-" {
		t.Fatalf("expected InfixExpression '-' for a()? - 1, got %T", prog.Statements[0])
	}
	if _, ok := infix2.Left.(*ast.TryExpression); !ok {
		t.Fatalf("expected TryExpression on left of '-', got %T", infix2.Left)
	}

	// 3. Unparenthesized nested ternary with unary -1
	p = New(lexer.New(`let c = cond ? b ? -1 : 1 : 99;`))
	prog = p.ParseProgram()
	checkParserErrors(t, p)
	outer, ok := prog.Statements[0].(*ast.LetStatement).Value.(*ast.TernaryExpression)
	if !ok {
		t.Fatalf("expected outer TernaryExpression, got %T", prog.Statements[0])
	}
	inner, ok := outer.Consequence.(*ast.TernaryExpression)
	if !ok {
		t.Fatalf("expected inner TernaryExpression, got %T", outer.Consequence)
	}
	if _, ok := inner.Consequence.(*ast.PrefixExpression); !ok {
		t.Fatalf("expected PrefixExpression '-1' in inner ternary, got %T", inner.Consequence)
	}
}
