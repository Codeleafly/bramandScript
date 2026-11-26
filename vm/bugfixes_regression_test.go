package vm

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"io"
	"math"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"bramandscript/compiler"
	"bramandscript/lexer"
	"bramandscript/object"
	"bramandscript/parser"
)

func compileAndRunOpt(t *testing.T, src string, baseDir string, optimize bool) (object.Object, error) {
	t.Helper()
	l := lexer.New(src)
	p := parser.New(l)
	prog := p.ParseProgram()
	if len(p.SyntaxErrors) > 0 || len(p.Errors()) > 0 {
		t.Fatalf("parse failed: syntax=%v errors=%v", p.SyntaxErrors, p.Errors())
	}

	var comp *compiler.Compiler
	if optimize {
		comp = compiler.NewOptimizingCompiler()
	} else {
		comp = compiler.New()
	}
	if baseDir != "" {
		comp.SetBaseDir(baseDir)
	}
	if err := comp.Compile(prog); err != nil {
		return nil, err
	}

	machine := New(comp.Bytecode())
	if err := machine.Run(); err != nil {
		return nil, err
	}
	return machine.LastPoppedStackElem(), nil
}

func TestRegression_VMAndLanguageFixes(t *testing.T) {
	t.Run("TernaryWithParensAndBareReturnAndLoopSemicolons", func(t *testing.T) {
		src := `
		fn early(n) {
			if n < 0 { return }
			return n * 2;
		}
		let a = true ? (1 + 2) : 4;
		let cnt = 0;
		for x in [1, 2, 3] { cnt += x };
		while false { cnt += 100 };
		[early(-1), early(5), a, cnt];
		`
		res, err := compileAndRunOpt(t, src, "", false)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		arr, ok := res.(*object.Array)
		if !ok || len(arr.Elements) != 4 {
			t.Fatalf("unexpected result: %T (%v)", res, res)
		}
		if arr.Elements[0] != Null || arr.Elements[1].(*object.Integer).Value != 10 ||
			arr.Elements[2].(*object.Integer).Value != 3 || arr.Elements[3].(*object.Integer).Value != 6 {
			t.Fatalf("unexpected values: %v", arr.Inspect())
		}
	})

	t.Run("BigIntConstantFoldingParity", func(t *testing.T) {
		src := `99999999999999999999999 + 1;`
		unopt, err := compileAndRunOpt(t, src, "", false)
		if err != nil {
			t.Fatalf("unopt error: %v", err)
		}
		opt, err := compileAndRunOpt(t, src, "", true)
		if err != nil {
			t.Fatalf("opt error: %v", err)
		}
		if unopt.Inspect() != "100000000000000000000000" || opt.Inspect() != unopt.Inspect() {
			t.Fatalf("BigInt folding mismatch: unopt=%s opt=%s", unopt.Inspect(), opt.Inspect())
		}
	})

	t.Run("TupleIterationAndSliceAndReadOnlyArray", func(t *testing.T) {
		src := `
		let sum = 0;
		for x in (10, 20, 30) { sum += x }
		let (head, ...tail) = (1, 2, 3, 4);
		[sum, head, len(tail), contains((10, 20), 20), reverse((1, 2))[0]];
		`
		res, err := compileAndRunOpt(t, src, "", false)
		if err != nil {
			t.Fatalf("tuple test failed: %v", err)
		}
		if res.Inspect() != "[60, 1, 3, true, 2]" {
			t.Fatalf("unexpected tuple result: %s", res.Inspect())
		}

		// ReadOnly array cannot be mutated via push, append, or pop
		roArr := &object.Array{Elements: []object.Object{&object.Integer{Value: 1}, &object.Integer{Value: 2}}, ReadOnly: true}
		for _, bName := range []string{"push", "append", "pop"} {
			b := getBuiltinByName(bName)
			if b == nil {
				t.Fatalf("missing builtin %s", bName)
			}
			var out object.Object
			if bName == "pop" {
				out = b.Fn(roArr)
			} else {
				out = b.Fn(roArr, &object.Integer{Value: 3})
			}
			errObj, isErr := out.(*object.Error)
			if !isErr || !strings.Contains(errObj.Message, "read-only array") {
				t.Fatalf("expected read-only array Error for %s, got %T (%v)", bName, out, out)
			}
		}
		if len(roArr.Elements) != 2 {
			t.Fatalf("read-only array was mutated: len=%d", len(roArr.Elements))
		}
	})

	t.Run("BuiltinChannelEqualityAndBigIntStringAndSort", func(t *testing.T) {
		src := `
		let eq1 = (print == len);
		let eq2 = (chan(1) == chan(1));
		let c = chan(1);
		let eq3 = (c == c);
		let s = "x=" + 99999999999999999999999;
		let cmpStr = (99999999999999999999999 == "abc");
		let sorted = sort([100, 100000000000000000000000, 20]);
		[eq1, eq2, eq3, s, cmpStr, sorted[2]];
		`
		res, err := compileAndRunOpt(t, src, "", false)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		arr := res.(*object.Array)
		if arr.Elements[0].(*object.Boolean).Value != false {
			t.Fatalf("expected print == len to be false")
		}
		if arr.Elements[1].(*object.Boolean).Value != false || arr.Elements[2].(*object.Boolean).Value != true {
			t.Fatalf("unexpected channel equality: eq2=%v eq3=%v", arr.Elements[1], arr.Elements[2])
		}
		if arr.Elements[3].Inspect() != "x=99999999999999999999999" {
			t.Fatalf("expected string+bigint concat, got %q", arr.Elements[3].Inspect())
		}
		if arr.Elements[4].(*object.Boolean).Value != false {
			t.Fatalf("expected BigInt == string to be false")
		}
		if arr.Elements[5].Inspect() != "100000000000000000000000" {
			t.Fatalf("expected numeric sort putting BigInt last, got %s", arr.Elements[5].Inspect())
		}
	})

	t.Run("MatchNonExpressionArmAndOpReturnCallableAndNamedFnLoop", func(t *testing.T) {
		src := `
		let m = match 1 {
			case 1 => { let a = 5 }
			default => { 10 }
		};
		let r = 100 + (match 1 {
			case 1 => { let a = 5 }
			default => { 10 }
		} ?? 0);
		let fm = Ok(5).flat_map(fn(x) { if x > 0 { return; } });
		let i = 0;
		while i < 5 {
			fn localHelper() { return 1 }
			i += localHelper();
		}
		[m == null, r == 100, fm == null, i];
		`
		res, err := compileAndRunOpt(t, src, "", false)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.Inspect() != "[true, true, true, 5]" {
			t.Fatalf("unexpected result: %s", res.Inspect())
		}
	})

	t.Run("TryBreakContinueReturnFinallyAndModuleIsolation", func(t *testing.T) {
		src := `
		let finRuns = 0;
		fn testRet() {
			try { return 42 } finally { finRuns += 1 }
		}
		let r = testRet();
		let i = 0;
		while i < 2 {
			try { break } catch e { finRuns += 100 } finally { finRuns += 10 }
			i += 1;
		}
		let caughtAfter = false;
		try {
			throw "after";
		} catch e {
			caughtAfter = (e == "after");
		}
		[r, finRuns, caughtAfter];
		`
		res, err := compileAndRunOpt(t, src, "", false)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.Inspect() != "[42, 11, true]" {
			t.Fatalf("expected [42, 11, true], got %s", res.Inspect())
		}

		// Namespaced module import must not overwrite caller's variable
		dir := t.TempDir()
		_ = os.WriteFile(filepath.Join(dir, "mod.bmd"), []byte(`let x = 999; fn get_x() { return x }`), 0644)
		modRes, err := compileAndRunOpt(t, `let x = 10; import "./mod.bmd" as m; [x, m.x, m.get_x()];`, dir, false)
		if err != nil {
			t.Fatalf("module test error: %v", err)
		}
		if modRes.Inspect() != "[10, 999, 999]" {
			t.Fatalf("expected module variable isolation [10, 999, 999], got %s", modRes.Inspect())
		}
	})

	t.Run("DeepRecursionAndStackOverflowAndStructCallback", func(t *testing.T) {
		src := `
		fn rec(n) {
			let a=1; let b=2; let c=3; let d=4; let e=5; let f=6; let g=7; let h=8; let i=9; let j=10;
			if n <= 0 { return 0 }
			return 1 + rec(n - 1);
		}
		struct Box {
			val
			fn run(cb) { return cb() }
		}
		fn outer() {
			let val = 999;
			let cb = fn() { val = val + 1; return val };
			let b = Box(10);
			return [cb(), b.run(cb), val, b.val];
		}
		[rec(250), outer()];
		`
		res, err := compileAndRunOpt(t, src, "", false)
		if err != nil {
			t.Fatalf("deep recursion / callback test failed: %v", err)
		}
		if res.Inspect() != "[250, [1000, 1001, 1001, 10]]" {
			t.Fatalf("unexpected result: %s", res.Inspect())
		}
	})

	t.Run("CryptoSafetyNonceJWTAndRandomInt", func(t *testing.T) {
		src := `
		let encErr = aes_gcm_encrypt("hello", "0123456789abcdef0123456789abcdef", "short");
		let decErr = aes_gcm_decrypt("0123456789abcdef0123456789abcdef", bytes(24), "short");
		let kp = ed25519_keypair();
		let forged = jwt_sign({"sub": "admin"}, kp.public_key, "HS256");
		let vPinned = jwt_verify(forged, kp.public_key, "EDDSA");
		let edTok = jwt_sign({"sub": "ok"}, kp.private_key, "EdDSA");
		let vUnpinnedEd = jwt_verify(edTok, kp.public_key);
		let vValidEd = jwt_verify(edTok, kp.public_key, "EdDSA");
		let r = random_int(-10, 10);
		[type(encErr), type(decErr), vPinned.valid, vUnpinnedEd.valid, vValidEd.valid, r >= -10 && r <= 10];
		`
		res, err := compileAndRunOpt(t, src, "", false)
		if err != nil {
			t.Fatalf("crypto test error: %v", err)
		}
		if res.Inspect() != "[ERROR, ERROR, false, false, true, true]" {
			t.Fatalf("unexpected crypto result: %s", res.Inspect())
		}

		// Overflow boundary on random_int must not panic
		b := getBuiltinByName("random_int")
		if b == nil {
			t.Fatalf("random_int builtin missing")
		}
		out := b.Fn(&object.Integer{Value: math.MinInt64}, &object.Integer{Value: math.MaxInt64})
		if _, isErr := out.(*object.Error); isErr {
			t.Fatalf("random_int overflow boundary failed: %v", out.Inspect())
		}
	})

	t.Run("CyclicInspectEqualNetEOFProcessWsFrameLimitsAndPermissions", func(t *testing.T) {
		a1 := &object.Array{Elements: make([]object.Object, 1)}
		a1.Elements[0] = a1
		h1 := &object.Hash{Pairs: make(map[object.HashKey]object.HashPair)}
		kSelf := &object.String{Value: "self"}
		h1.Pairs[kSelf.HashKey()] = object.HashPair{Key: kSelf, Value: h1}
		if s := a1.Inspect(); s == "" {
			t.Fatalf("cyclic array inspect failed")
		}
		if s := h1.Inspect(); s == "" {
			t.Fatalf("cyclic hash inspect failed")
		}
		h2 := &object.Hash{Pairs: make(map[object.HashKey]object.HashPair)}
		h2.Pairs[kSelf.HashKey()] = object.HashPair{Key: kSelf, Value: h2}
		_ = ObjectsEqual(h1, h2)

		// TcpConn.ReadLine EOF behavior
		c1, c2 := net.Pipe()
		tcp := &object.TcpConn{Conn: c1, Reader: bufio.NewReader(c1)}
		go func() {
			_, _ = c2.Write([]byte("hello\n"))
			_ = c2.Close()
		}()
		line1, err1 := tcp.ReadLine()
		if err1 != nil || line1 != "hello" {
			t.Fatalf("expected 'hello', nil; got %q, %v", line1, err1)
		}
		_, err2 := tcp.ReadLine()
		if err2 != io.EOF {
			t.Fatalf("expected io.EOF on closed socket ReadLine, got %v", err2)
		}
		_ = tcp.Close()

		// WsConn.Recv oversized 64-bit length check
		w1, w2 := net.Pipe()
		ws := &object.WsConn{Conn: w1, Reader: bufio.NewReader(w1)}
		go func() {
			hdr := []byte{0x81, 0x7F}
			var lenBuf [8]byte
			binary.BigEndian.PutUint64(lenBuf[:], uint64(512*1024*1024))
			_, _ = w2.Write(append(hdr, lenBuf[:]...))
			_ = w2.Close()
		}()
		_, wsErr := ws.Recv()
		if wsErr == nil || !strings.Contains(wsErr.Error(), "exceeds maximum") {
			t.Fatalf("expected oversized WsConn frame error, got %v", wsErr)
		}
		_ = ws.Close()

		// Process negative read bounds
		proc := &object.Process{Stdout: io.NopCloser(&bytes.Buffer{})}
		if _, pErr := proc.ReadStdout(-1); pErr == nil {
			t.Fatalf("expected error on negative ReadStdout count")
		}

		// Permission enforcement on list_dir / file_exists / is_dir / set_env / os_set_env under restricted contract
		tempLibs := t.TempDir()
		_ = os.Setenv("BMD_LIBS_DIR", tempLibs)
		defer os.Unsetenv("BMD_LIBS_DIR")
		pkgDir := filepath.Join(tempLibs, "registry", "github.com", "restricted", "envfs", "1.0.0")
		_ = os.MkdirAll(pkgDir, 0755)
		_ = os.WriteFile(filepath.Join(pkgDir, "bmdpkg.json"), []byte(`{
			"name": "envfs", "version": "1.0.0", "entry": "main.bmd",
			"permissions": {"network": false, "filesystem_read": false, "filesystem_write": false, "subprocess": false}
		}`), 0644)
		_ = os.WriteFile(filepath.Join(pkgDir, "main.bmd"), []byte(`
		let call_list = fn() { return list_dir("."); };
		let call_exists = fn() { return file_exists("go.mod"); };
		let call_isdir = fn() { return is_dir("."); };
		let call_setenv = fn() { return set_env("X", "1"); };
		let call_os_setenv = fn() { return os_set_env("X", "1"); };
		`), 0644)
		for _, fnCall := range []string{"call_list()", "call_exists()", "call_isdir()", "call_setenv()", "call_os_setenv()"} {
			src := `import "github.com/restricted/envfs@1.0.0" as p; p.` + fnCall + `;`
			_, permErr := compileAndRunOpt(t, src, tempLibs, false)
			if permErr == nil || !strings.Contains(permErr.Error(), "SecurityError") {
				t.Fatalf("expected SecurityError for %s, got %v", fnCall, permErr)
			}
		}
	})
}
