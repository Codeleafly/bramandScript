package compiler

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"bramandscript/ast"
	"bramandscript/code"
	"bramandscript/lexer"
	"bramandscript/object"
	"bramandscript/parser"
	"bramandscript/token"
)

func compileSource(t *testing.T, input string, optimize bool, baseDir ...string) (*Compiler, *Bytecode, error) {
	t.Helper()
	l := lexer.New(input)
	p := parser.New(l)
	prog := p.ParseProgram()
	if len(p.SyntaxErrors) > 0 {
		t.Fatalf("syntax errors for %q: %v", input, p.SyntaxErrors)
	}
	if len(p.Errors()) > 0 {
		t.Fatalf("parser errors for %q: %v", input, p.Errors())
	}
	var c *Compiler
	if optimize {
		c = NewOptimizingCompiler()
	} else {
		c = New()
	}
	if len(baseDir) > 0 && baseDir[0] != "" {
		c.SetBaseDir(baseDir[0])
	}
	err := c.Compile(prog)
	return c, c.Bytecode(), err
}

func hasOpcode(ins code.Instructions, target code.Opcode) bool {
	i := 0
	for i < len(ins) {
		op := code.Opcode(ins[i])
		if op == target {
			return true
		}
		def, err := code.Lookup(ins[i])
		if err != nil {
			i++
			continue
		}
		_, read := code.ReadOperands(def, ins[i+1:])
		i += 1 + read
	}
	return false
}

func countBuiltinCalls(ins code.Instructions, builtinName string) int {
	count := 0
	i := 0
	for i < len(ins) {
		op := code.Opcode(ins[i])
		def, err := code.Lookup(ins[i])
		if err != nil {
			i++
			continue
		}
		ops, read := code.ReadOperands(def, ins[i+1:])
		if op == code.OpGetBuiltin && len(ops) > 0 && ops[0] >= 0 && ops[0] < len(Builtins) {
			if Builtins[ops[0]].Name == builtinName {
				count++
			}
		}
		i += 1 + read
	}
	return count
}

func TestLoopVarLocalScopeAndOpDefLocal(t *testing.T) {
	// Top-level for-in with closure capture and loop-local let
	input := `
	let fns = [];
	for x in [10, 20, 30] {
		let y = x + 1;
		fns = push(fns, fn() { return y; });
	}
	let i = 0;
	while i < 3 {
		let c = i * 2;
		fns = push(fns, fn() { return c; });
		i = i + 1;
	}
	`
	_, bc, err := compileSource(t, input, false)
	if err != nil {
		t.Fatalf("compile failed: %v", err)
	}
	if bc.NumLocals == 0 {
		t.Fatalf("expected Bytecode.NumLocals > 0 for top-level loop locals, got 0")
	}
	if !hasOpcode(bc.Instructions, code.OpDefLocal) {
		t.Fatalf("expected OpDefLocal in top-level loop bytecode")
	}
	if !hasOpcode(bc.Instructions, code.OpGetLocalCell) {
		t.Fatalf("expected OpGetLocalCell when closure captures top-level loop variable")
	}
}

func TestForInHashAndStringOptimization(t *testing.T) {
	input := `
	let type = 999;
	let keys = 888;
	let split = 777;
	let h = {"a": 1, "b": 2};
	for k, v in h {
		let tmp = v;
	}
	for ch in "abc" {
		let c2 = ch;
	}
	`
	_, bc, err := compileSource(t, input, false)
	if err != nil {
		t.Fatalf("compile failed: %v", err)
	}
	if countBuiltinCalls(bc.Instructions, "keys") == 0 {
		t.Fatalf("expected OpGetBuiltin 'keys' for hash iteration")
	}
	if countBuiltinCalls(bc.Instructions, "split") == 0 {
		t.Fatalf("expected OpGetBuiltin 'split' for string iteration")
	}
	if countBuiltinCalls(bc.Instructions, "__iter_key") != 0 || countBuiltinCalls(bc.Instructions, "__iter_val") != 0 {
		t.Fatalf("expected __iter_key / __iter_val NOT to be emitted for ForInStatement")
	}
}

func TestMatchNestedPatternsHashKeysAndShortCircuit(t *testing.T) {
	input := `
	let type = 1;
	let len = 2;
	let contains = 3;
	let slice = 4;
	let res = fn(val) {
		return match val {
			case [1, [a, ...rest]] => { a + len(rest) }
			case (x, (y, z)) => { x + y + z }
			case {"user": {"name": n}, "tag": _} => { n }
			case 10, 20 => { 99 }
			default => { 0 }
		};
	};
	`
	_, bc, err := compileSource(t, input, false)
	if err != nil {
		t.Fatalf("match compile failed: %v", err)
	}

	var fnObj *object.CompiledFunction
	for _, c := range bc.Constants {
		if cf, ok := c.(*object.CompiledFunction); ok && hasOpcode(code.Instructions(cf.Instructions), code.OpJumpNotTruthy) {
			fnObj = cf
			break
		}
	}
	if fnObj == nil {
		t.Fatalf("expected compiled function with match bytecode")
	}
	if hasOpcode(fnObj.Instructions, code.OpAnd) {
		t.Fatalf("expected short-circuit OpJumpNotTruthy instead of eager OpAnd in match")
	}
	if countBuiltinCalls(fnObj.Instructions, "contains") == 0 {
		t.Fatalf("expected OpGetBuiltin 'contains' check for hash pattern key existence")
	}
	if countBuiltinCalls(fnObj.Instructions, "type") == 0 || countBuiltinCalls(fnObj.Instructions, "slice") == 0 {
		t.Fatalf("expected direct OpGetBuiltin for type and slice even when shadowed by locals")
	}
}

func TestSpreadCallCompilation(t *testing.T) {
	input := `
	let f = fn(a, b, c) { return a + b + c; };
	let arr = [2, 3];
	f(1, ...arr);
	let obj = {"m": f};
	obj?.m(1, ...arr);
	f?.(1, ...arr);
	`
	_, bc, err := compileSource(t, input, false)
	if err != nil {
		t.Fatalf("spread call compile failed: %v", err)
	}
	if !hasOpcode(bc.Instructions, code.OpSpread) {
		t.Fatalf("expected OpSpread in spread call bytecode")
	}
	if !hasOpcode(bc.Instructions, code.OpCallSpread) {
		t.Fatalf("expected OpCallSpread in spread call bytecode")
	}
}

func TestImportRestrictionsConstAndStdlibPriority(t *testing.T) {
	// 1. Bare import inside function or block must fail
	if _, _, err := compileSource(t, `fn f() { import "std/math"; }`, false); err == nil {
		t.Fatalf("expected compile error for bare import inside function")
	}
	if _, _, err := compileSource(t, `if true { import "std/math"; }`, false); err == nil {
		t.Fatalf("expected compile error for bare import inside block")
	}

	// 2. Aliased import inside function compiles cleanly with lazy-init closure
	_, bcAliased, err := compileSource(t, `fn f() { import "std/math" as m; return m.PI; }`, false)
	if err != nil {
		t.Fatalf("expected aliased import inside function to compile, got: %v", err)
	}
	if len(bcAliased.Constants) == 0 {
		t.Fatalf("expected initFn and function constants")
	}

	// 3. Bare top-level import must NOT overwrite const
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "mod.bmd"), []byte(`let X = 42; const Y = 99;`), 0644)
	if _, _, err := compileSource(t, `const X = 1; import "./mod.bmd";`, false, dir); err == nil {
		t.Fatalf("expected compile error when bare import overwrites const X")
	}

	// 4. Bare import preserves IsConst on imported const
	if _, _, err := compileSource(t, `import "./mod.bmd"; Y = 100;`, false, dir); err == nil {
		t.Fatalf("expected compile error reassigning const Y from bare import")
	}

	// 5. Bare "math" resolves embedded stdlib even if local math.bmd exists, while "./math" resolves local
	_ = os.WriteFile(filepath.Join(dir, "math.bmd"), []byte(`let local_only = 12345;`), 0644)
	cStd, _, err := compileSource(t, `import "math" as m; let p = m.PI;`, false, dir)
	if err != nil {
		t.Fatalf("expected bare 'math' to resolve std/math, got: %v", err)
	}
	for k := range cStd.ImportedModuleSources() {
		if !strings.HasPrefix(k, "embed:stdlib/") {
			t.Fatalf("expected 'math' to resolve embed:stdlib/..., got %q", k)
		}
	}
	cLoc, _, err := compileSource(t, `import "./math" as m; let v = m.local_only;`, false, dir)
	if err != nil {
		t.Fatalf("expected './math' to resolve local file, got: %v", err)
	}
	for k := range cLoc.ImportedModuleSources() {
		if strings.HasPrefix(k, "embed:") {
			t.Fatalf("expected './math' to resolve local file, got %q", k)
		}
	}

	// 6. std/process exports "spawn" in moduleExports/moduleExportSymbols
	cProc, _, err := compileSource(t, `import "std/process" as p; let s = p.spawn;`, false)
	if err != nil {
		t.Fatalf("expected std/process import to succeed, got: %v", err)
	}
	foundProcSpawn := false
	for k, syms := range cProc.moduleExportSymbols {
		if strings.Contains(k, "process/index.bmd") {
			if _, ok := syms["spawn"]; ok {
				foundProcSpawn = true
			}
		}
	}
	if !foundProcSpawn {
		t.Fatalf("expected std/process export symbols to include 'spawn'")
	}
}

func TestConstRedeclarationTryFinallyAndNullCoalesce(t *testing.T) {
	redeclCases := []struct {
		name string
		src  string
	}{
		{"fn over const", `const X = 1; fn X() { return 2; }`},
		{"struct over const", `const X = 1; struct X { a }`},
		{"enum over const", `const X = 1; enum X { A }`},
		{"array destruct over const", `const X = 1; let [X] = [2];`},
		{"rest destruct over const", `const X = 1; let [...X] = [2, 3];`},
		{"hash destruct over const", `const X = 1; let { X } = {"X": 2};`},
		{"tuple destruct over const", `const X = 1; let (X,) = (2,);`},
		{"import alias over const", `const M = 1; import "std/math" as M;`},
		{"null coalesce on builtin", `len ??= 1;`},
		{"null coalesce on function self", `fn f() { f ??= 1; }`},
	}
	for _, tc := range redeclCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := compileSource(t, tc.src, false); err == nil {
				t.Fatalf("expected compile error for %s", tc.name)
			}
		})
	}

	// try/catch/finally must emit handler around catch block when finally is present
	trySrc := `
	let x = 0;
	try {
		throw "err1";
	} catch (e) {
		throw "err2";
	} finally {
		x = 42;
	}
	`
	_, bc, err := compileSource(t, trySrc, false)
	if err != nil {
		t.Fatalf("try/catch/finally compile failed: %v", err)
	}
	pushHandlerCount := 0
	i := 0
	for i < len(bc.Instructions) {
		op := code.Opcode(bc.Instructions[i])
		if op == code.OpPushHandler {
			pushHandlerCount++
		}
		def, err := code.Lookup(bc.Instructions[i])
		if err != nil {
			i++
			continue
		}
		_, read := code.ReadOperands(def, bc.Instructions[i+1:])
		i += 1 + read
	}
	if pushHandlerCount != 2 {
		t.Fatalf("expected 2 OpPushHandler instructions (try + catch-finally), got %d", pushHandlerCount)
	}
}

func TestOptionalChainingFullChainCompilation(t *testing.T) {
	cases := []string{
		`let a = null; a?.b.c;`,
		`let a = null; a?.b[0];`,
		`let a = null; a?.b();`,
		`let a = null; a?.[0].x;`,
		`let a = null; a?.().x;`,
		`let a = null; a?.b[0:2].x;`,
	}
	for _, src := range cases {
		_, bc, err := compileSource(t, src, false)
		if err != nil {
			t.Fatalf("optional chain compile failed for %q: %v", src, err)
		}
		if !hasOpcode(bc.Instructions, code.OpJumpNull) {
			t.Fatalf("expected OpJumpNull for %q", src)
		}
		// Verify OpJumpNull target points right to the OpPop at end of ExpressionStatement
		i := 0
		jumpTarget := -1
		for i < len(bc.Instructions) {
			op := code.Opcode(bc.Instructions[i])
			def, _ := code.Lookup(bc.Instructions[i])
			ops, read := code.ReadOperands(def, bc.Instructions[i+1:])
			if op == code.OpJumpNull {
				jumpTarget = ops[0]
			}
			i += 1 + read
		}
		if jumpTarget < 0 || jumpTarget >= len(bc.Instructions) || code.Opcode(bc.Instructions[jumpTarget]) != code.OpPop {
			t.Fatalf("expected OpJumpNull target to jump past full chain to OpPop for %q, got target=%d (len=%d)", src, jumpTarget, len(bc.Instructions))
		}
	}
}

func TestOptimizerImmutabilityNaNSkipAndJumpTargetSafety(t *testing.T) {
	// FoldConstants must NOT mutate input AST nodes in-place
	inner := &ast.InfixExpression{
		Token:    token.Token{Type: token.PLUS, Literal: "+"},
		Left:     &ast.IntegerLiteral{Token: token.Token{Type: token.INT, Literal: "1"}, Value: 1},
		Operator: "+",
		Right:    &ast.IntegerLiteral{Token: token.Token{Type: token.INT, Literal: "2"}, Value: 2},
	}
	outer := &ast.InfixExpression{
		Token:    token.Token{Type: token.PLUS, Literal: "+"},
		Left:     inner,
		Operator: "+",
		Right:    &ast.Identifier{Token: token.Token{Type: token.IDENT, Literal: "x"}, Value: "x"},
	}
	folded := FoldConstants(outer)
	if outer.Left != inner {
		t.Fatalf("FoldConstants mutated original AST node in-place")
	}
	if folded == outer {
		t.Fatalf("expected FoldConstants to return new AST node when child folds")
	}

	// Skip folding runtime-error / NaN / Inf expressions
	_, bcDivZero, err := compileSource(t, `1 / 0; 1.0 / 0.0; (-1.0) ** 0.5; 1 << 2000;`, true)
	if err != nil {
		t.Fatalf("compile failed: %v", err)
	}
	if !hasOpcode(bcDivZero.Instructions, code.OpDiv) || !hasOpcode(bcDivZero.Instructions, code.OpPow) || !hasOpcode(bcDivZero.Instructions, code.OpShiftLeft) {
		t.Fatalf("expected FoldConstants to skip folding runtime-error / NaN / overflow expressions")
	}

	// Peephole optimizer must NOT remove OpDup + OpPop when OpPop is a jump target
	insProtected := code.Instructions{}
	insProtected = append(insProtected, code.Make(code.OpTrue)...)
	insProtected = append(insProtected, code.Make(code.OpJumpNotTruthy, 12)...) // jumps directly to OpPop at offset 12
	insProtected = append(insProtected, code.Make(code.OpTrue)...)             // offset 10
	insProtected = append(insProtected, code.Make(code.OpDup)...)              // offset 11
	insProtected = append(insProtected, code.Make(code.OpPop)...)              // offset 12 (jump target!)
	optProtected, _ := OptimizeBytecodeWithSourceMap(insProtected, nil)
	if len(optProtected) != len(insProtected) {
		t.Fatalf("optimizer illegally deleted OpPop that was a jump target: want len %d, got %d", len(insProtected), len(optProtected))
	}

	// High-bit invalid jump target must not cause negative slice panic
	insBadJump := code.Instructions{}
	insBadJump = append(insBadJump, byte(code.OpJump))
	var raw [8]byte
	binary.BigEndian.PutUint64(raw[:], ^uint64(0))
	insBadJump = append(insBadJump, raw[:]...)
	insBadJump = append(insBadJump, byte(code.OpNull))
	_, _ = OptimizeBytecodeWithSourceMap(insBadJump, nil)
}

func TestDisasmSafetyAndAnnotations(t *testing.T) {
	if FormatBytecode(nil) != "" {
		t.Fatalf("expected empty output for nil Bytecode")
	}

	fnObj := &object.CompiledFunction{Name: "myFn", Instructions: code.Make(code.OpReturn)}
	bc := &Bytecode{
		Instructions: append(
			append(
				append(code.Make(code.OpClosure, 0, 1), code.Make(code.OpDefLocal, 2)...),
				code.Make(code.OpCallSpread)...,
			),
			code.Make(code.OpSpawnSpread)...,
		),
		Constants: []object.Object{fnObj, nil},
	}
	out := FormatBytecode(bc)
	if !strings.Contains(out, "; fn: myFn (free: 1)") {
		t.Fatalf("expected OpClosure annotation in disasm, got:\n%s", out)
	}
	if !strings.Contains(out, "OpDefLocal") || !strings.Contains(out, "OpCallSpread") || !strings.Contains(out, "OpSpawnSpread") {
		t.Fatalf("expected OpDefLocal, OpCallSpread, and OpSpawnSpread in disasm, got:\n%s", out)
	}
	if !strings.Contains(out, "NULL") {
		t.Fatalf("expected safe nil constant rendering in disasm, got:\n%s", out)
	}

	// Truncated instruction must not panic or misformat
	trunc := code.Instructions{byte(code.OpConstant), 0, 1}
	truncOut := FormatInstructions(trunc, nil, "")
	if !strings.Contains(truncOut, "ERROR: truncated operands") {
		t.Fatalf("expected truncated operand error in disasm, got:\n%s", truncOut)
	}
}

func TestCompilerAudit_SpawnWithSpreadArgs(t *testing.T) {
	// [COMP-02] Regression: spawn f(...arr) must expand spread arguments via OpArray + OpSpawnSpread.
	input := `
	let ch = chan(1);
	fn add2(a, b) { ch <- (a + b); }
	let pair = [10, 32];
	spawn add2(...pair);
	`
	_, bc, err := compileSource(t, input, false)
	if err != nil {
		t.Fatalf("compile failed: %v", err)
	}
	if !hasOpcode(bc.Instructions, code.OpSpread) {
		t.Fatalf("expected OpSpread in spawn spread bytecode")
	}
	if !hasOpcode(bc.Instructions, code.OpArray) {
		t.Fatalf("expected OpArray in spawn spread bytecode")
	}
	if !hasOpcode(bc.Instructions, code.OpSpawnSpread) {
		t.Fatalf("expected OpSpawnSpread in spawn spread bytecode")
	}
	if hasOpcode(bc.Instructions, code.OpSpawn) {
		t.Fatalf("unexpected OpSpawn in spawn spread bytecode; expected OpSpawnSpread")
	}
}

func TestCompilerAudit_BareImportedConstProtection(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "consts.bmd"), []byte(`const Y = 99; let Z = 10;`), 0644)

	cases := []struct {
		name string
		src  string
	}{
		{"let over bare imported const", `import "./consts.bmd"; let Y = 1;`},
		{"const over bare imported const", `import "./consts.bmd"; const Y = 1;`},
		{"fn over bare imported const", `import "./consts.bmd"; fn Y() { return 1; }`},
		{"struct over bare imported const", `import "./consts.bmd"; struct Y { a }`},
		{"enum over bare imported const", `import "./consts.bmd"; enum Y { A }`},
		{"array destructuring over bare imported const", `import "./consts.bmd"; let [Y] = [1];`},
		{"rest destructuring over bare imported const", `import "./consts.bmd"; let [...Y] = [1, 2];`},
		{"hash destructuring over bare imported const", `import "./consts.bmd"; let { Y } = {"Y": 1};`},
		{"tuple destructuring over bare imported const", `import "./consts.bmd"; let (Y,) = (1,);`},
		{"import alias over bare imported const", `import "./consts.bmd"; import "std/math" as Y;`},
		{"const over bare imported let", `import "./consts.bmd"; const Z = 20;`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := compileSource(t, tc.src, false, dir); err == nil {
				t.Fatalf("[%s] expected compile error protecting bare-imported binding, got nil", tc.name)
			}
		})
	}
}
