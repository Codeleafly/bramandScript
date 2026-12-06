package repl

import (
	"bytes"
	"math"
	"strings"
	"testing"

	"bramandscript/compiler"
	"bramandscript/diagnostics"
	"bramandscript/lexer"
	"bramandscript/object"
	"bramandscript/parser"
	"bramandscript/vm"
)

func TestReplDepthEscapedQuotesAndComments(t *testing.T) {
	srcBytes, err := EmbeddedREPL.ReadFile("depth.bmd")
	if err != nil {
		t.Fatalf("failed reading depth.bmd: %v", err)
	}
	src := string(srcBytes) + "\n"

	evalDepth := func(line string) int64 {
		code := src + "count_delimiter_depth(" + "`" + line + "`" + ");"
		_ = code
		l := lexer.New(src)
		p := parser.New(l)
		prog := p.ParseProgram()
		if len(p.SyntaxErrors) > 0 {
			t.Fatalf("syntax error in depth.bmd: %v", p.SyntaxErrors[0])
		}
		c := compiler.New()
		if err := c.Compile(prog); err != nil {
			t.Fatalf("compile error in depth.bmd: %v", err)
		}
		machine := vm.New(c.Bytecode())
		if err := machine.Run(); err != nil {
			t.Fatalf("run error in depth.bmd: %v", err)
		}
		// Invoke count_delimiter_depth via second statement
		l2 := lexer.New(src + "\nlet _r = count_delimiter_depth(" + strconvQuote(line) + "); _r;")
		p2 := parser.New(l2)
		prog2 := p2.ParseProgram()
		c2 := compiler.New()
		if err := c2.Compile(prog2); err != nil {
			t.Fatalf("compile2 failed: %v", err)
		}
		m2 := vm.New(c2.Bytecode())
		if err := m2.Run(); err != nil {
			t.Fatalf("run2 failed: %v", err)
		}
		res := m2.LastPoppedStackElem()
		iv, ok := res.(*object.Integer)
		if !ok {
			t.Fatalf("expected INTEGER, got %T (%v)", res, res)
		}
		return iv.Value
	}

	cases := []struct {
		name string
		line string
		want int64
	}{
		{"plain_open_brace", "fn foo() {", 1},
		{"escaped_quote_with_brace", `let s = "hello \" { world";`, 0},
		{"escaped_backslash_before_quote", `let s = "path \\"; if true {`, 1},
		{"line_comment_with_brace", `let x = 1; // TODO: { ( [`, 0},
		{"block_comment_with_brace", `/* { ( [ */ let x = {`, 1},
		{"backtick_with_escaped_tick", "let t = `a \\` { b`;", 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := evalDepth(tc.line); got != tc.want {
				t.Errorf("count_delimiter_depth(%q) = %d, want %d", tc.line, got, tc.want)
			}
		})
	}
}

func strconvQuote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		default:
			b.WriteByte(s[i])
		}
	}
	b.WriteByte('"')
	return b.String()
}

func TestFormatReplValueAuditEdgeCases(t *testing.T) {
	// NaN and Inf floats must not have ".0" appended
	nanStr := FormatReplValue(&object.Float{Value: math.NaN()})
	if strings.Contains(nanStr, "NaN.0") {
		t.Fatalf("unexpected NaN.0 formatting: %q", nanStr)
	}
	infStr := FormatReplValue(&object.Float{Value: math.Inf(1)})
	if strings.Contains(infStr, "Inf.0") {
		t.Fatalf("unexpected Inf.0 formatting: %q", infStr)
	}

	// Nil hash key must not panic
	h := &object.Hash{
		Pairs: map[object.HashKey]object.HashPair{
			{Type: object.NULL_OBJ, Value: 0}: {Key: nil, Value: &object.Integer{Value: 7}},
		},
	}
	got := FormatReplValue(h)
	if !strings.Contains(got, "null") || !strings.Contains(got, "7") {
		t.Fatalf("expected nil hash key formatted safely, got %q", got)
	}

	// Struct hash with nil key must not panic
	structHash := &object.Hash{
		Pairs: map[object.HashKey]object.HashPair{
			(&object.String{Value: "__struct__"}).HashKey(): {
				Key:   &object.String{Value: "__struct__"},
				Value: &object.String{Value: "Point"},
			},
			{Type: object.NULL_OBJ, Value: 1}: {Key: nil, Value: &object.Integer{Value: 9}},
		},
	}
	gotStruct := FormatReplValue(structHash)
	if !strings.Contains(gotStruct, "Point") {
		t.Fatalf("expected Point struct formatted safely, got %q", gotStruct)
	}
}

func TestReplMultilineEscapedStringAndCommands(t *testing.T) {
	var out bytes.Buffer
	input := strings.Join([]string{
		`let fn_test = fn() {`,
		`    let s = "escaped \" { brace";`,
		`    return len(s);`,
		`}`,
		`fn_test()`,
		`:disasm`,
		`:type`,
		`:time`,
		`:exit`,
	}, "\n") + "\n"

	Start(strings.NewReader(input), &out)
	got := out.String()
	if strings.Contains(got, "Runtime Error") {
		t.Fatalf("unexpected runtime error in REPL: %s", got)
	}
	if !strings.Contains(got, diagnostics.ColorYellow+"17"+diagnostics.ColorReset) {
		t.Fatalf("expected result 17 from multi-line fn with escaped quote, got: %s", got)
	}
	if !strings.Contains(got, "Usage: :disasm") || !strings.Contains(got, "Usage: :type") || !strings.Contains(got, "Usage: :time") {
		t.Fatalf("expected usage hints for bare commands, got: %s", got)
	}
}
