package vm

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"bramandscript/compiler"
	"bramandscript/lexer"
	"bramandscript/object"
	"bramandscript/parser"
)

func compileScriptForAudit(t *testing.T, src string, baseDir string) *compiler.Bytecode {
	t.Helper()
	l := lexer.New(src)
	p := parser.New(l)
	prog := p.ParseProgram()
	if len(p.Errors()) > 0 {
		t.Fatalf("parser errors: %v", p.Errors())
	}
	c := compiler.New()
	if baseDir != "" {
		c.SetBaseDir(baseDir)
	}
	if err := c.Compile(prog); err != nil {
		t.Fatalf("compile error: %v", err)
	}
	return c.Bytecode()
}

func runBMDWithPerms(t *testing.T, src string, perms *Permissions) (object.Object, error) {
	t.Helper()
	bc := compileScriptForAudit(t, src, "")
	v := New(bc)
	if perms != nil {
		v.SetPermissions(perms)
	}
	err := v.Run()
	return v.LastPoppedStackElem(), err
}

// [SEC-01] Unchecked Network Builtins & AI Builtins enforce PermNet and PackageContract
func TestAuditSEC01_NetworkAndAIPermissions(t *testing.T) {
	restrictedPerms := &Permissions{AllowNet: false, AllowRead: true, AllowWrite: false, AllowRun: false}

	netCases := []struct {
		name string
		code string
	}{
		{"http_get", `http_get("http://127.0.0.1:1/test");`},
		{"http_post", `http_post("http://127.0.0.1:1/test", "body");`},
		{"http_put", `http_put("http://127.0.0.1:1/test", "body");`},
		{"http_delete", `http_delete("http://127.0.0.1:1/test");`},
		{"http_request", `http_request({"method": "GET", "url": "http://127.0.0.1:1/test"});`},
		{"ws_connect", `ws_connect("ws://127.0.0.1:1/ws");`},
		{"udp_connect", `udp_connect("127.0.0.1:1");`},
		{"ai_prompt", `ai_prompt("llama3", "hello");`},
		{"ai_stream", `ai_stream({"url": "http://127.0.0.1:1/gen"}, fn(c) {});`},
		{"ai_structured", `ai_structured({"model": "llama3", "prompt": "hi", "url": "http://127.0.0.1:1/gen"}, {"ok": true});`},
	}

	for _, tc := range netCases {
		t.Run("PermNetDenied_"+tc.name, func(t *testing.T) {
			_, err := runBMDWithPerms(t, tc.code, restrictedPerms)
			if err == nil || !strings.Contains(err.Error(), "PermissionDenied") {
				t.Fatalf("%s: expected PermissionDenied error, got %v", tc.name, err)
			}
		})
	}

	// Verify PackageContract{Network: false} blocks http_get & ai_prompt even if VM perms allow net
	tempDir := t.TempDir()
	t.Setenv("BMD_LIBS_DIR", tempDir)
	pkgDir := filepath.Join(tempDir, "registry", "github.com", "sec01", "netpkg", "1.0.0")
	if err := os.MkdirAll(pkgDir, 0755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(pkgDir, "bmdpkg.json"), []byte(`{
		"name": "netpkg",
		"version": "1.0.0",
		"entry": "main.bmd",
		"permissions": { "network": false, "filesystem_write": false, "subprocess": false }
	}`), 0644)
	_ = os.WriteFile(filepath.Join(pkgDir, "main.bmd"), []byte(`
		let call_http = fn() { return http_get("http://127.0.0.1:1/"); };
		let call_ai = fn() { return ai_prompt("m", "p", {"url": "http://127.0.0.1:1/"}); };
	`), 0644)

	for _, fnCall := range []string{"call_http", "call_ai"} {
		src := fmt.Sprintf(`import "github.com/sec01/netpkg@1.0.0" as np; np.%s();`, fnCall)
		bc := compileScriptForAudit(t, src, tempDir)
		v := New(bc)
		v.SetPermissions(&Permissions{AllowAll: true})
		err := v.Run()
		if err == nil || !strings.Contains(err.Error(), "SecurityError") {
			t.Fatalf("%s under contract: expected SecurityError, got %v", fnCall, err)
		}
	}
}

// [SEC-02] eval() and EvalSession inherit PackageContract, permissions, MaxSteps, and do not race
func TestAuditSEC02_EvalSandboxInheritanceAndConcurrency(t *testing.T) {
	tempDir := t.TempDir()
	t.Setenv("BMD_LIBS_DIR", tempDir)
	pkgDir := filepath.Join(tempDir, "registry", "github.com", "sec02", "evalpkg", "1.0.0")
	if err := os.MkdirAll(pkgDir, 0755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(pkgDir, "bmdpkg.json"), []byte(`{
		"name": "evalpkg",
		"version": "1.0.0",
		"entry": "main.bmd",
		"permissions": { "network": false, "filesystem_write": false, "subprocess": false }
	}`), 0644)
	_ = os.WriteFile(filepath.Join(pkgDir, "main.bmd"), []byte(`
		let try_net = fn() { return eval("http_get(\"http://127.0.0.1:1/\")"); };
		let try_exec = fn() { return eval("exec(\"echo escaped\")"); };
		let try_sess = fn() {
			let s = create_session();
			return eval("http_get(\"http://127.0.0.1:1/\")", s);
		};
	`), 0644)

	for _, method := range []string{"try_net", "try_exec", "try_sess"} {
		src := fmt.Sprintf(`import "github.com/sec02/evalpkg@1.0.0" as ep; ep.%s();`, method)
		bc := compileScriptForAudit(t, src, tempDir)
		v := New(bc)
		v.SetPermissions(&Permissions{AllowAll: true})
		err := v.Run()
		if err != nil {
			// eval returns *object.Error on runtime error unless caught; either runtime err or *object.Error with SecurityError
			if !strings.Contains(err.Error(), "SecurityError") {
				t.Fatalf("%s: unexpected error %v", method, err)
			}
			continue
		}
		res := v.LastPoppedStackElem()
		errObj, ok := res.(*object.Error)
		if !ok || !strings.Contains(errObj.Message, "SecurityError") {
			t.Fatalf("%s: expected SecurityError from eval, got %T (%v)", method, res, res)
		}
	}

	// Verify MaxSteps inheritance in eval()
	bc := compileScriptForAudit(t, `let r = eval("let i = 0; while i < 10000 { i += 1; }; i"); r`, "")
	v := New(bc)
	v.SetMaxSteps(200)
	runErr := v.Run()
	res := v.LastPoppedStackElem()
	errObj, isErrObj := res.(*object.Error)
	hasStepLimit := (runErr != nil && strings.Contains(runErr.Error(), "step limit")) ||
		(isErrObj && strings.Contains(errObj.Message, "step limit"))
	if !hasStepLimit {
		t.Fatalf("expected step limit error from eval(), got runErr=%v res=%T (%v)", runErr, res, res)
	}

	// Verify Timeout inheritance in eval()
	bcTimeout := compileScriptForAudit(t, `let r = eval("while true {}"); r`, "")
	vt := New(bcTimeout)
	vt.SetTimeout(25 * time.Millisecond)
	tErr := vt.Run()
	tRes := vt.LastPoppedStackElem()
	tErrObj, isTErrObj := tRes.(*object.Error)
	hasTimeout := (tErr != nil && strings.Contains(tErr.Error(), "timeout")) ||
		(isTErrObj && strings.Contains(tErrObj.Message, "timeout"))
	if !hasTimeout {
		t.Fatalf("expected timeout error from eval(), got tErr=%v res=%T (%v)", tErr, tRes, tRes)
	}

	// Verify concurrent eval(..., sess) & session_vars(sess) calls are race-free
	createSessFn := GetBuiltin("create_session").Fn
	evalFn := GetBuiltin("eval").Fn
	varsFn := GetBuiltin("session_vars").Fn
	sess := createSessFn()
	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 10; i++ {
				_ = evalFn(&object.String{Value: fmt.Sprintf("let v%d = %d;", id, i)}, sess)
				_ = varsFn(sess)
			}
		}(g)
	}
	wg.Wait()
}

// [STD-07] StartTermReader exits cleanly on EOF without 10ms CPU busy-loop
func TestAuditSTD07_TermReaderExitsOnEOF(t *testing.T) {
	origStdin := os.Stdin
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_ = w.Close() // Immediate EOF
	os.Stdin = r
	defer func() {
		os.Stdin = origStdin
		_ = r.Close()
		termReaderLock.Lock()
		termReaderStarted = false
		termReaderLock.Unlock()
	}()

	termReaderLock.Lock()
	termReaderStarted = false
	termReaderLock.Unlock()

	StartTermReader()
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if !IsTermReaderActive() {
			return // exited cleanly on EOF
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("StartTermReader did not stop on EOF; busy-loop regression")
}

// [STD-08] Datetime longest-token scanner preserves literal words and zero-pads years < 1000
func TestAuditSTD08_DatetimeLayoutScannerAndYearPadding(t *testing.T) {
	src := `
		let parsed = datetime_parse("2026-11-09 14:30:05", "YYYY-MM-DD HH:mm:ss");
		let s1 = datetime_format(parsed["unix_ms"], "YYYY-MM-DD at HH:mm:ss A");
		let s2 = datetime_format(parsed["unix_ms"], "YYYY 'at' hh:mm a 'Zone' America");
		let d_early = datetime_parse("0476-09-04T00:00:00Z");
		let s_early = datetime_format(d_early["unix_ms"], "YYYY-MM-DD");
		[s1, s2, d_early["year"], s_early]
	`
	res, err := runBMDWithPerms(t, src, nil)
	if err != nil {
		t.Fatalf("vm error: %v", err)
	}
	arr := res.(*object.Array)
	if arr.Elements[0].(*object.String).Value != "2026-11-09 at 14:30:05 PM" {
		t.Errorf("unexpected s1: %q", arr.Elements[0].Inspect())
	}
	if arr.Elements[1].(*object.String).Value != "2026 at 02:30 pm Zone America" {
		t.Errorf("unexpected s2: %q", arr.Elements[1].Inspect())
	}
	if arr.Elements[2].(*object.Integer).Value != 476 {
		t.Errorf("expected year 476, got %v", arr.Elements[2])
	}
	if !strings.HasPrefix(arr.Elements[3].(*object.String).Value, "0476-") {
		t.Errorf("expected 4-digit zero-padded year 0476-..., got %q", arr.Elements[3].Inspect())
	}
}

// [STD-09] ANSI SQL Engine edge cases: unquoteSQLString, negative LIMIT/OFFSET, non-equi JOIN, literal vs col, NULL
func TestAuditSTD09_SQLEdgeCases(t *testing.T) {
	if got := unquoteSQLString("'"); got != "'" {
		t.Errorf("unquoteSQLString(\"'\") = %q, want \"'\"", got)
	}
	if got := unquoteSQLString("\""); got != "\"" {
		t.Errorf("unquoteSQLString(\"\\\"\") = %q, want \"\\\"\"", got)
	}

	if _, err := ParseSQL("SELECT * FROM users LIMIT -1"); err == nil {
		t.Errorf("expected error for negative LIMIT")
	}
	if _, err := ParseSQL("SELECT * FROM users LIMIT 1 OFFSET -2"); err == nil {
		t.Errorf("expected error for negative OFFSET")
	}

	src := `
		let users = [
			{"id": 1, "name": "role", "role": "admin", "score": 50},
			{"id": 2, "name": "alice", "role": "role", "score": 90},
			{"id": 3, "name": "bob", "role": null, "score": null}
		];
		let tiers = [
			{"tier": "gold", "min_score": 80}
		];
		let lit_res = sql_query("SELECT id FROM users WHERE name = 'role'", {"users": users});
		let null_eq = sql_query("SELECT id FROM users WHERE role = NULL", {"users": users});
		let null_is = sql_query("SELECT id FROM users WHERE role IS NULL", {"users": users});
		let non_equi = sql_query("SELECT u.name, t.tier FROM users u INNER JOIN tiers t ON u.score >= t.min_score", {"users": users, "tiers": tiers});
		[len(lit_res), lit_res[0]["id"], len(null_eq), len(null_is), null_is[0]["id"], len(non_equi), non_equi[0]["u.name"]]
	`
	res, err := runBMDWithPerms(t, src, nil)
	if err != nil {
		t.Fatalf("vm error: %v", err)
	}
	arr := res.(*object.Array)
	if arr.Elements[0].(*object.Integer).Value != 1 || arr.Elements[1].(*object.Integer).Value != 1 {
		t.Errorf("literal vs column disambiguation failed: len=%v id=%v", arr.Elements[0], arr.Elements[1])
	}
	if arr.Elements[2].(*object.Integer).Value != 0 {
		t.Errorf("expected 0 rows for role = NULL, got %v", arr.Elements[2])
	}
	if arr.Elements[3].(*object.Integer).Value != 1 || arr.Elements[4].(*object.Integer).Value != 3 {
		t.Errorf("expected id 3 for role IS NULL, got len=%v id=%v", arr.Elements[3], arr.Elements[4])
	}
	if arr.Elements[5].(*object.Integer).Value != 1 || arr.Elements[6].(*object.String).Value != "alice" {
		t.Errorf("non-equi JOIN failed: len=%v name=%v", arr.Elements[5], arr.Elements[6])
	}
}

func TestAuditSTD09_SQLOffsetClauseAndNaNComparison(t *testing.T) {
	if _, err := ParseSQL("SELECT id FROM users WHERE id >= 1 OFFSET -1"); err == nil {
		t.Errorf("expected error for negative OFFSET after WHERE without LIMIT")
	}

	src := `
		let users = [
			{"id": 1, "name": "a", "score": 50},
			{"id": 2, "name": "b", "score": 90},
			{"id": 3, "name": "c", "score": 10}
		];
		let r_where_off = sql_query("SELECT id FROM users WHERE id >= 1 OFFSET 1", {"users": users});
		let r_order_off = sql_query("SELECT id FROM users ORDER BY id OFFSET 1", {"users": users});
		let r_nan_eq = sql_query("SELECT id FROM users WHERE score = 'NaN'", {"users": users});
		[len(r_where_off), r_where_off[0]["id"], len(r_order_off), r_order_off[0]["id"], len(r_nan_eq)]
	`
	res, err := runBMDWithPerms(t, src, nil)
	if err != nil {
		t.Fatalf("vm error: %v", err)
	}
	arr := res.(*object.Array)
	if arr.Elements[0].(*object.Integer).Value != 2 || arr.Elements[1].(*object.Integer).Value != 2 {
		t.Errorf("WHERE ... OFFSET 1 without LIMIT failed: len=%v first_id=%v", arr.Elements[0], arr.Elements[1])
	}
	if arr.Elements[2].(*object.Integer).Value != 2 || arr.Elements[3].(*object.Integer).Value != 2 {
		t.Errorf("ORDER BY ... OFFSET 1 without LIMIT failed: len=%v first_id=%v", arr.Elements[2], arr.Elements[3])
	}
	if arr.Elements[4].(*object.Integer).Value != 0 {
		t.Errorf("expected 0 rows for WHERE score = 'NaN', got %v", arr.Elements[4])
	}
}

// [STD-10] & [VM-01] & [VM-04] Builtins: assert_null, assert_not_null, struct_unpack, MsgPack >255B, bombs, NaN sort, types
func TestAuditSTD10_VM01_VM04_Builtins(t *testing.T) {
	// 1. assert_null & assert_not_null
	_, err := runBMDWithPerms(t, `assert_null(null); assert_not_null(42);`, nil)
	if err != nil {
		t.Fatalf("assert_null / assert_not_null valid case failed: %v", err)
	}
	_, err = runBMDWithPerms(t, `assert_null(123);`, nil)
	if err == nil || !strings.Contains(err.Error(), "AssertionError") {
		t.Fatalf("expected AssertionError for assert_null(123), got %v", err)
	}
	_, err = runBMDWithPerms(t, `assert_not_null(null);`, nil)
	if err == nil || !strings.Contains(err.Error(), "AssertionError") {
		t.Fatalf("expected AssertionError for assert_not_null(null), got %v", err)
	}

	// 2. struct_unpack short-read error & MsgPack >255B fallback & truncated input
	unpackFn := GetBuiltin("struct_unpack").Fn
	if r := unpackFn(&object.String{Value: ">II"}, object.NewBytes([]byte{1, 2, 3})); r.Type() != object.ERROR_OBJ {
		t.Errorf("expected error for short struct_unpack, got %v", r)
	}
	if r := unpackFn(&object.String{Value: "10s"}, object.NewBytes([]byte("abc"))); r.Type() != object.ERROR_OBJ {
		t.Errorf("expected error for short 10s struct_unpack, got %v", r)
	}

	longTuple := &object.Tuple{Elements: []object.Object{&object.String{Value: strings.Repeat("x", 300)}}}
	mpEnc := GetBuiltin("msgpack_encode").Fn
	mpDec := GetBuiltin("msgpack_decode").Fn
	encoded := mpEnc(longTuple)
	if encoded.Type() == object.ERROR_OBJ {
		t.Fatalf("msgpack_encode failed: %v", encoded)
	}
	decoded := mpDec(encoded)
	if decoded.Type() != object.STRING_OBJ || len(decoded.(*object.String).Value) < 300 {
		t.Fatalf("expected decoded >300B string, got %T (%v)", decoded, decoded)
	}
	if r := mpDec(object.NewBytes([]byte{0xd9, 50, 'a'})); r.Type() != object.ERROR_OBJ {
		t.Errorf("expected error on truncated msgpack payload, got %v", r)
	}

	// 3. Decompression bomb & Zip-Slip & symlink rejection
	var gzBuf bytes.Buffer
	gw := gzip.NewWriter(&gzBuf)
	chunk := bytes.Repeat([]byte("A"), 1<<20)
	for i := 0; i < 65; i++ {
		_, _ = gw.Write(chunk)
	}
	_ = gw.Close()
	if r := GetBuiltin("gzip_decompress").Fn(object.NewBytes(gzBuf.Bytes())); r.Type() != object.ERROR_OBJ {
		t.Errorf("expected error for >64MB gzip bomb, got %T", r)
	}

	var zlBuf bytes.Buffer
	zw := zlib.NewWriter(&zlBuf)
	for i := 0; i < 65; i++ {
		_, _ = zw.Write(chunk)
	}
	_ = zw.Close()
	if r := GetBuiltin("zlib_decompress").Fn(object.NewBytes(zlBuf.Bytes())); r.Type() != object.ERROR_OBJ {
		t.Errorf("expected error for >64MB zlib bomb, got %T", r)
	}

	var tarBuf bytes.Buffer
	tw := tar.NewWriter(&tarBuf)
	_ = tw.WriteHeader(&tar.Header{Name: "../escape.txt", Mode: 0644, Size: 3})
	_, _ = tw.Write([]byte("bad"))
	_ = tw.Close()
	if r := GetBuiltin("tar_unpack").Fn(object.NewBytes(tarBuf.Bytes())); r.Type() != object.ERROR_OBJ {
		t.Errorf("expected error for tar Zip-Slip path, got %T", r)
	}

	var tarSymBuf bytes.Buffer
	tw2 := tar.NewWriter(&tarSymBuf)
	_ = tw2.WriteHeader(&tar.Header{Name: "link", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd", Mode: 0777})
	_ = tw2.Close()
	if r := GetBuiltin("tar_unpack").Fn(object.NewBytes(tarSymBuf.Bytes())); r.Type() != object.ERROR_OBJ {
		t.Errorf("expected error for tar symlink, got %T", r)
	}

	// 4. Crypto caps & AAD propagation & non-mutating nonce
	if r := GetBuiltin("random_bytes").Fn(&object.Integer{Value: -1}); r.Type() != object.ERROR_OBJ {
		t.Errorf("expected error for random_bytes(-1)")
	}
	if r := GetBuiltin("random_bytes").Fn(&object.Integer{Value: 100 << 20}); r.Type() != object.ERROR_OBJ {
		t.Errorf("expected error for huge random_bytes")
	}
	nonce := object.NewBytes(make([]byte, 12))
	if r := GetBuiltin("aes_gcm_encrypt").Fn(&object.String{Value: "secret"}, &object.String{Value: "hello"}, nonce, &object.Integer{Value: 42}); r.Type() != object.ERROR_OBJ {
		t.Errorf("expected error for invalid AAD type in aes_gcm_encrypt, got %v", r)
	}
	for i, b := range nonce.Value {
		if b != 0 {
			t.Fatalf("nonce mutated at byte %d", i)
		}
	}

	// 5. chan buffer cap
	if r := GetBuiltin("chan").Fn(&object.Integer{Value: 100000000}); r.Type() != object.ERROR_OBJ {
		t.Errorf("expected error for oversized chan")
	}

	// 6. json_stringify cyclic check & Tuple/Bytes in bramandObjectToNative
	cyc := &object.Array{}
	cyc.Elements = []object.Object{cyc}
	if r := GetBuiltin("json_stringify").Fn(cyc); r.Type() != object.ERROR_OBJ {
		t.Errorf("expected error for cyclic json_stringify, got %v", r)
	}
	tup := &object.Tuple{Elements: []object.Object{&object.Integer{Value: 1}, &object.String{Value: "a"}}}
	if r := GetBuiltin("json_stringify").Fn(tup); r.(*object.String).Value != `[1,"a"]` {
		t.Errorf("expected [1,\"a\"] for Tuple json_stringify, got %v", r)
	}

	// 7. write_file / append_file raw *object.Bytes
	tmpPath := filepath.Join(t.TempDir(), "raw.bin")
	rawBytes := object.NewBytes([]byte{0xFF, 0x00, 0xFE, 0x80})
	if r := GetBuiltin("write_file").Fn(&object.String{Value: tmpPath}, rawBytes); r != True {
		t.Fatalf("write_file bytes failed: %v", r)
	}
	if r := GetBuiltin("append_file").Fn(&object.String{Value: tmpPath}, object.NewBytes([]byte{0x01, 0x02})); r != True {
		t.Fatalf("append_file bytes failed: %v", r)
	}
	diskData, err := os.ReadFile(tmpPath)
	if err != nil || !bytes.Equal(diskData, []byte{0xFF, 0x00, 0xFE, 0x80, 0x01, 0x02}) {
		t.Fatalf("raw bytes mismatch on disk: %x (err=%v)", diskData, err)
	}

	// 8. [VM-01] & [VM-04] NaN sort, big_float NaN/Inf/prec, int/float BigInt/BigFloat, big_int("010")
	nanVal := &object.Float{Value: math.NaN()}
	sorted := GetBuiltin("sort").Fn(&object.Array{Elements: []object.Object{
		nanVal, &object.Float{Value: 3.0}, &object.Integer{Value: 1}, nanVal, &object.Float{Value: 2.0},
	}})
	sArr := sorted.(*object.Array)
	if sArr.Elements[0].(*object.Integer).Value != 1 || sArr.Elements[1].(*object.Float).Value != 2.0 || sArr.Elements[2].(*object.Float).Value != 3.0 {
		t.Errorf("unexpected NaN sort order: %v", sArr.Inspect())
	}
	if r := GetBuiltin("big_float").Fn(nanVal); r.Type() != object.ERROR_OBJ {
		t.Errorf("expected error for big_float(NaN)")
	}
	if r := GetBuiltin("big_float").Fn(&object.String{Value: "Inf"}); r.Type() != object.ERROR_OBJ {
		t.Errorf("expected error for big_float(\"Inf\")")
	}
	if r := GetBuiltin("big_float").Fn(&object.Float{Value: 1.0}, &object.Integer{Value: 0}); r.Type() != object.ERROR_OBJ {
		t.Errorf("expected error for big_float precision 0")
	}
	if r := GetBuiltin("int").Fn(nanVal); r.Type() != object.ERROR_OBJ {
		t.Errorf("expected error for int(NaN)")
	}
	if r := GetBuiltin("big_int").Fn(&object.String{Value: "010"}); r.(*object.BigInt).Value.Int64() != 10 {
		t.Errorf("expected big_int(\"010\") == 10, got %v", r)
	}
	if r := GetBuiltin("int").Fn(GetBuiltin("big_int").Fn(&object.Integer{Value: 99})); r.(*object.Integer).Value != 99 {
		t.Errorf("expected int(big_int(99)) == 99, got %v", r)
	}
	if r := GetBuiltin("float").Fn(GetBuiltin("big_float").Fn(&object.String{Value: "3.5"})); r.(*object.Float).Value != 3.5 {
		t.Errorf("expected float(big_float(\"3.5\")) == 3.5, got %v", r)
	}

	// 9. Stream FnVM & Hash.Internal (no global streamRegistry)
	res, err := runBMDWithPerms(t, `
		let s = stream([1, 2, 3, 4]).filter(fn(x) { return x % 2 == 0; }).map(fn(x) { return x * 10; });
		let out = s.collect();
		let tg = task_group();
		tg.spawn(fn(a, b) { return a + b; }, 10, 20);
		let tg_res = tg.wait_all().unwrap();
		[out[0], out[1], tg_res[0]]
	`, nil)
	if err != nil {
		t.Fatalf("stream/task_group FnVM test failed: %v", err)
	}
	resArr := res.(*object.Array)
	if resArr.Elements[0].(*object.Integer).Value != 20 || resArr.Elements[1].(*object.Integer).Value != 40 || resArr.Elements[2].(*object.Integer).Value != 30 {
		t.Errorf("unexpected stream/task_group result: %v", resArr.Inspect())
	}
}

func TestAuditWaveD_OverflowDeadlockAndContractSnapshot(t *testing.T) {
	// 1. Signed int64 overflow (math.MaxInt64) on binary & bytes read/write builtins
	b := object.NewBytes([]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10})
	maxOff := &object.Integer{Value: math.MaxInt64}
	outOfBoundsVal := &object.Integer{Value: 42}

	overflowCalls := []struct {
		name string
		res  object.Object
	}{
		{"read_u16", GetBuiltin("read_u16").Fn(b, maxOff)},
		{"write_u16", GetBuiltin("write_u16").Fn(b, maxOff, outOfBoundsVal)},
		{"read_u32", GetBuiltin("read_u32").Fn(b, maxOff)},
		{"write_u32", GetBuiltin("write_u32").Fn(b, maxOff, outOfBoundsVal)},
		{"read_u64", GetBuiltin("read_u64").Fn(b, maxOff)},
		{"write_u64", GetBuiltin("write_u64").Fn(b, maxOff, outOfBoundsVal)},
		{"buf_read_u16_be", GetBuiltin("buf_read_u16_be").Fn(b, maxOff)},
		{"buf_write_u16_be", GetBuiltin("buf_write_u16_be").Fn(b, outOfBoundsVal, maxOff)},
		{"buf_write_u16_be_both_max", GetBuiltin("buf_write_u16_be").Fn(b, maxOff, maxOff)},
		{"buf_read_u32_be", GetBuiltin("buf_read_u32_be").Fn(b, maxOff)},
		{"buf_write_u32_be", GetBuiltin("buf_write_u32_be").Fn(b, outOfBoundsVal, maxOff)},
		{"buf_read_i32_be", GetBuiltin("buf_read_i32_be").Fn(b, maxOff)},
		{"buf_write_i32_be", GetBuiltin("buf_write_i32_be").Fn(b, outOfBoundsVal, maxOff)},
		{"buf_read_f32_be", GetBuiltin("buf_read_f32_be").Fn(b, maxOff)},
		{"buf_write_f32_be", GetBuiltin("buf_write_f32_be").Fn(b, &object.Float{Value: 1.5}, maxOff)},
		{"buf_write_f32_be_int", GetBuiltin("buf_write_f32_be").Fn(b, outOfBoundsVal, maxOff)},
		{"buf_read_f64_be", GetBuiltin("buf_read_f64_be").Fn(b, maxOff)},
		{"buf_write_f64_be", GetBuiltin("buf_write_f64_be").Fn(b, &object.Float{Value: 1.5}, maxOff)},
		{"buf_write_f64_be_int", GetBuiltin("buf_write_f64_be").Fn(b, outOfBoundsVal, maxOff)},
	}
	for _, tc := range overflowCalls {
		if tc.res == nil || tc.res.Type() != object.ERROR_OBJ {
			t.Errorf("%s(MaxInt64): expected clean Error, got %T (%v)", tc.name, tc.res, tc.res)
		}
	}

	// 2. buf_copy(b, b) self-deadlock & concurrent buf_copy / buf_compare ABBA deadlock tests
	bufCopyFn := GetBuiltin("buf_copy").Fn
	bufCmpFn := GetBuiltin("buf_compare").Fn

	selfBuf := object.NewBytes([]byte("abcdef"))
	copied := bufCopyFn(selfBuf, &object.Integer{Value: 2}, selfBuf, &object.Integer{Value: 0}, &object.Integer{Value: 3})
	if copied.Type() != object.INTEGER_OBJ || copied.(*object.Integer).Value != 3 {
		t.Fatalf("buf_copy(self, self) failed: %v", copied)
	}
	if string(selfBuf.Value) != "ababcf" {
		t.Fatalf("buf_copy(self, self) unexpected bytes: %q", string(selfBuf.Value))
	}
	if cmpSelf := bufCmpFn(selfBuf, selfBuf); cmpSelf.Type() != object.INTEGER_OBJ || cmpSelf.(*object.Integer).Value != 0 {
		t.Fatalf("buf_compare(self, self) expected 0, got %v", cmpSelf)
	}

	bufA := object.NewBytes(bytes.Repeat([]byte{'A'}, 64))
	bufB := object.NewBytes(bytes.Repeat([]byte{'B'}, 64))
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				if (id+i)%2 == 0 {
					_ = bufCopyFn(bufA, bufB)
					_ = bufCmpFn(bufA, bufB)
				} else {
					_ = bufCopyFn(bufB, bufA)
					_ = bufCmpFn(bufB, bufA)
				}
			}
		}(g)
	}
	doneWait := make(chan struct{})
	go func() {
		wg.Wait()
		close(doneWait)
	}()
	select {
	case <-doneWait:
	case <-time.After(5 * time.Second):
		t.Fatal("concurrent buf_copy/buf_compare deadlocked")
	}

	// 3. frame.contract synchronous snapshot inheritance in actor, task_group, and stream
	tempDir := t.TempDir()
	t.Setenv("BMD_LIBS_DIR", tempDir)
	pkgDir := filepath.Join(tempDir, "registry", "github.com", "waved", "contractpkg", "1.0.0")
	if err := os.MkdirAll(pkgDir, 0755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(pkgDir, "bmdpkg.json"), []byte(`{
		"name": "contractpkg",
		"version": "1.0.0",
		"entry": "main.bmd",
		"permissions": { "network": false, "filesystem_write": false, "subprocess": false }
	}`), 0644)
	_ = os.WriteFile(filepath.Join(pkgDir, "main.bmd"), []byte(`
		let spawn_pkg_actor = fn() {
			return actor_spawn(fn(state, msg) {
				http_get("http://127.0.0.1:1/blocked");
				return [state, "ok"];
			}, 0);
		};
		let run_pkg_taskgroup = fn() {
			let tg = task_group();
			tg.spawn(fn() {
				return http_get("http://127.0.0.1:1/blocked");
			});
			return tg.wait_all();
		};
		let build_pkg_stream = fn() {
			return stream([1, 2]).map(fn(x) {
				return http_get("http://127.0.0.1:1/blocked");
			});
		};
		let run_pkg_stream_collect = fn() {
			return stream([1]).map(fn(x) {
				return http_get("http://127.0.0.1:1/blocked");
			}).collect();
		};
	`), 0644)

	// Actor: returned from package call (package frame popped), later ask() must still enforce contract
	srcActor := `
		import "github.com/waved/contractpkg@1.0.0" as cp;
		let a = cp.spawn_pkg_actor();
		a.ask("ping");
	`
	bcActor := compileScriptForAudit(t, srcActor, tempDir)
	vActor := New(bcActor)
	vActor.SetPermissions(&Permissions{AllowAll: true})
	errActor := vActor.Run()
	actorRes := vActor.LastPoppedStackElem()
	actorErrObj, isActorErrObj := actorRes.(*object.Error)
	hasActorSecErr := (errActor != nil && strings.Contains(errActor.Error(), "SecurityError")) ||
		(isActorErrObj && strings.Contains(actorErrObj.Message, "SecurityError"))
	if !hasActorSecErr {
		t.Fatalf("actor created in contract package escaped sandbox: err=%v res=%T (%v)", errActor, actorRes, actorRes)
	}

	// TaskGroup: spawned inside contract package must enforce frame.contract
	srcTG := `
		import "github.com/waved/contractpkg@1.0.0" as cp;
		let r = cp.run_pkg_taskgroup();
		r.unwrap_err();
	`
	bcTG := compileScriptForAudit(t, srcTG, tempDir)
	vTG := New(bcTG)
	vTG.SetPermissions(&Permissions{AllowAll: true})
	if err := vTG.Run(); err != nil {
		t.Fatalf("task_group run failed unexpectedly: %v", err)
	}
	tgErrMsg := vTG.LastPoppedStackElem().Inspect()
	if !strings.Contains(tgErrMsg, "SecurityError") {
		t.Fatalf("task_group inside contract package escaped sandbox, got %q", tgErrMsg)
	}

	// Stream: both deferred collection outside package and collection inside package enforce contract
	srcStreamDeferred := `
		import "github.com/waved/contractpkg@1.0.0" as cp;
		let s = cp.build_pkg_stream();
		let out = s.collect();
		out[0];
	`
	bcStream1 := compileScriptForAudit(t, srcStreamDeferred, tempDir)
	vStream1 := New(bcStream1)
	vStream1.SetPermissions(&Permissions{AllowAll: true})
	if err := vStream1.Run(); err != nil {
		t.Fatalf("deferred stream run failed: %v", err)
	}
	if errObj, ok := vStream1.LastPoppedStackElem().(*object.Error); !ok || !strings.Contains(errObj.Message, "SecurityError") {
		t.Fatalf("deferred stream escaped contract sandbox: got %T (%v)", vStream1.LastPoppedStackElem(), vStream1.LastPoppedStackElem())
	}

	srcStreamImmediate := `
		import "github.com/waved/contractpkg@1.0.0" as cp;
		let out = cp.run_pkg_stream_collect();
		out[0];
	`
	bcStream2 := compileScriptForAudit(t, srcStreamImmediate, tempDir)
	vStream2 := New(bcStream2)
	vStream2.SetPermissions(&Permissions{AllowAll: true})
	if err := vStream2.Run(); err != nil {
		t.Fatalf("immediate stream run failed: %v", err)
	}
	if errObj, ok := vStream2.LastPoppedStackElem().(*object.Error); !ok || !strings.Contains(errObj.Message, "SecurityError") {
		t.Fatalf("immediate stream escaped contract sandbox: got %T (%v)", vStream2.LastPoppedStackElem(), vStream2.LastPoppedStackElem())
	}
}
