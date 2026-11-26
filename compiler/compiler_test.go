package compiler

import (
	"bramandscript/ast"
	"bramandscript/code"
	"bramandscript/lexer"
	"bramandscript/object"
	"bramandscript/parser"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

type compilerTestCase struct {
	input                string
	expectedConstants    []interface{}
	expectedInstructions []code.Instructions
}

func TestIntegerArithmetic(t *testing.T) {
	tests := []compilerTestCase{
		{
			input:             "1 + 2",
			expectedConstants: []interface{}{1, 2},
			expectedInstructions: []code.Instructions{
				code.Make(code.OpConstant, 0),
				code.Make(code.OpConstant, 1),
				code.Make(code.OpAdd),
				code.Make(code.OpPop),
			},
		},
		{
			input:             "1; 2",
			expectedConstants: []interface{}{1, 2},
			expectedInstructions: []code.Instructions{
				code.Make(code.OpConstant, 0),
				code.Make(code.OpPop),
				code.Make(code.OpConstant, 1),
				code.Make(code.OpPop),
			},
		},
	}

	runCompilerTests(t, tests)
}

func TestDay4Compilation(t *testing.T) {
	tests := []compilerTestCase{
		{
			input:             "let ch = 1; ch <- 2",
			expectedConstants: []interface{}{1, 2},
			expectedInstructions: []code.Instructions{
				code.Make(code.OpConstant, 0),
				code.Make(code.OpSetGlobal, 0),
				code.Make(code.OpGetGlobal, 0),
				code.Make(code.OpConstant, 1),
				code.Make(code.OpSend),
				code.Make(code.OpPop),
			},
		},
		{
			input:             "let ch = 1; <-ch",
			expectedConstants: []interface{}{1},
			expectedInstructions: []code.Instructions{
				code.Make(code.OpConstant, 0),
				code.Make(code.OpSetGlobal, 0),
				code.Make(code.OpGetGlobal, 0),
				code.Make(code.OpReceive),
				code.Make(code.OpPop),
			},
		},
		{
			input:             "let worker = 1; spawn worker(2)",
			expectedConstants: []interface{}{1, 2},
			expectedInstructions: []code.Instructions{
				code.Make(code.OpConstant, 0),
				code.Make(code.OpSetGlobal, 0),
				code.Make(code.OpGetGlobal, 0),
				code.Make(code.OpConstant, 1),
				code.Make(code.OpSpawn, 1),
				code.Make(code.OpPop),
			},
		},
	}

	runCompilerTests(t, tests)
}

func runCompilerTests(t *testing.T, tests []compilerTestCase) {
	t.Helper()

	for _, tt := range tests {
		program := parse(tt.input)

		compiler := New()
		err := compiler.Compile(program)
		if err != nil {
			t.Fatalf("compiler error: %s", err)
		}

		bytecode := compiler.Bytecode()

		err = testInstructions(tt.expectedInstructions, bytecode.Instructions)
		if err != nil {
			t.Fatalf("testInstructions failed: %s", err)
		}

		err = testConstants(tt.expectedConstants, bytecode.Constants)
		if err != nil {
			t.Fatalf("testConstants failed: %s", err)
		}
	}
}

func parse(input string) *ast.Program {
	l := lexer.New(input)
	p := parser.New(l)
	return p.ParseProgram()
}

func testInstructions(expected []code.Instructions, actual code.Instructions) error {
	concatted := concatInstructions(expected)

	if len(actual) != len(concatted) {
		return fmt.Errorf("wrong instructions length.\nwant=%q\ngot =%q",
			concatted.String(), actual.String())
	}

	for i, ins := range concatted {
		if actual[i] != ins {
			return fmt.Errorf("wrong instruction at %d.\nwant=%q\ngot =%q",
				i, concatted.String(), actual.String())
		}
	}

	return nil
}

func concatInstructions(s []code.Instructions) code.Instructions {
	out := code.Instructions{}
	for _, ins := range s {
		out = append(out, ins...)
	}
	return out
}

func testConstants(expected []interface{}, actual []object.Object) error {
	if len(expected) != len(actual) {
		return fmt.Errorf("wrong number of constants. got=%d, want=%d",
			len(actual), len(expected))
	}

	for i, constant := range expected {
		switch constant := constant.(type) {
		case int:
			err := testIntegerObject(int64(constant), actual[i])
			if err != nil {
				return fmt.Errorf("constant %d - testIntegerObject failed: %s", i, err)
			}
		}
	}

	return nil
}

func testIntegerObject(expected int64, actual object.Object) error {
	result, ok := actual.(*object.Integer)
	if !ok {
		return fmt.Errorf("object is not Integer. got=%T (%+v)", actual, actual)
	}

	if result.Value != expected {
		return fmt.Errorf("object has wrong value. got=%d, want=%d",
			result.Value, expected)
	}

	return nil
}

func TestBlockScopingCompilation(t *testing.T) {
	// A variable declared in an 'if' block should not be accessible outside
	input := `
	let x = 10;
	if (true) {
		let blockVar = 20;
	}
	blockVar;
	`
	l := lexer.New(input)
	p := parser.New(l)
	prog := p.ParseProgram()
	c := New()
	err := c.Compile(prog)
	if err == nil {
		t.Fatalf("expected error compiling out-of-scope variable, got nil")
	}
}

func TestConstRedeclarationCompilation(t *testing.T) {
	tests := []struct {
		name  string
		input string
	}{
		{
			name: "const re-declared with let",
			input: `
			const X = 100;
			let X = 200;
			`,
		},
		{
			name: "const re-declared with const",
			input: `
			const Y = 100;
			const Y = 200;
			`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := lexer.New(tt.input)
			p := parser.New(l)
			prog := p.ParseProgram()
			c := New()
			err := c.Compile(prog)
			if err == nil {
				t.Fatalf("[%s] expected compile error for const redeclaration, got nil", tt.name)
			}
		})
	}
}

func TestCollidingRelativeImportsTrackedSeparately(t *testing.T) {
	dir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir, "a"), 0755)
	_ = os.MkdirAll(filepath.Join(dir, "b"), 0755)
	_ = os.WriteFile(filepath.Join(dir, "a", "helper.bmd"), []byte(`let who = "A";`), 0644)
	_ = os.WriteFile(filepath.Join(dir, "b", "helper.bmd"), []byte(`let who = "B";`), 0644)
	_ = os.WriteFile(filepath.Join(dir, "a", "mod.bmd"), []byte(`import "./helper.bmd" as h; let name = h.who;`), 0644)
	_ = os.WriteFile(filepath.Join(dir, "b", "mod.bmd"), []byte(`import "./helper.bmd" as h; let name = h.who;`), 0644)

	mainSrc := `import "./a/mod.bmd" as ma; import "./b/mod.bmd" as mb;`
	prog := parse(mainSrc)
	c := New()
	c.SetBaseDir(dir)
	if err := c.Compile(prog); err != nil {
		t.Fatalf("compile failed: %v", err)
	}
	if len(c.ImportedModuleSources()) != 4 {
		t.Fatalf("expected 4 distinct module sources tracked, got %d", len(c.ImportedModuleSources()))
	}
	if len(c.ImportedModulePaths()) < 4 {
		t.Fatalf("expected colliding ./helper.bmd paths preserved without overwriting, got %v", c.ImportedModulePaths())
	}
}
