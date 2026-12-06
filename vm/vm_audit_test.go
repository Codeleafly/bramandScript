package vm

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"bramandscript/compiler"
	"bramandscript/lexer"
	"bramandscript/object"
	"bramandscript/parser"
)

func compileProgramForAudit(t *testing.T, src string) *compiler.Bytecode {
	t.Helper()
	l := lexer.New(src)
	p := parser.New(l)
	prog := p.ParseProgram()
	if len(p.SyntaxErrors) > 0 || len(p.Errors()) > 0 {
		t.Fatalf("parse failed: syntax=%v errors=%v", p.SyntaxErrors, p.Errors())
	}
	c := compiler.New()
	if err := c.Compile(prog); err != nil {
		t.Fatalf("compile failed: %v", err)
	}
	return c.Bytecode()
}

func runAuditScript(t *testing.T, src string) (object.Object, error) {
	t.Helper()
	bc := compileProgramForAudit(t, src)
	machine := New(bc)
	err := machine.Run()
	if err != nil {
		return nil, err
	}
	return machine.LastPoppedStackElem(), nil
}

func TestM3_Sec03_Sec04_PerVMContextAndIsolation(t *testing.T) {
	// 1. Verify Run() does NOT mutate global activeVM
	SetActiveVM(nil)
	bc := compileProgramForAudit(t, `1 + 2 * 3;`)
	m := New(bc)
	if err := m.Run(); err != nil {
		t.Fatalf("unexpected run error: %v", err)
	}
	if GetActiveVM() != nil {
		t.Fatalf("VM.Run() mutated global activeVM; expected nil, got %v", GetActiveVM())
	}
	if got := m.LastPoppedStackElem().Inspect(); got != "7" {
		t.Fatalf("expected 7, got %s", got)
	}

	// 2. Verify explicit SetPermissions is NOT bypassed by flag.Lookup("test.v")
	restrictedPerms := &Permissions{AllowRead: true, AllowNet: false, AllowRun: false, AllowWrite: false}
	SetPermissions(restrictedPerms)
	if err := CheckPermission(PermNet); err == nil {
		ResetPermissions()
		t.Fatalf("expected PermissionDenied when SetPermissions explicitly sets AllowNet=false")
	}
	ResetPermissions()
	if err := CheckPermission(PermNet); err != nil {
		t.Fatalf("expected ResetPermissions to restore default test mode permissions, got %v", err)
	}

	// 3. Concurrent opposing VMs with isolated permissions & package contracts
	var wg sync.WaitGroup
	errs := make(chan string, 40)
	for i := 0; i < 20; i++ {
		wg.Add(2)
		go func(id int) {
			defer wg.Done()
			v := New(compileProgramForAudit(t, `let x = 10 + 5; x;`))
			v.SetPermissions(&Permissions{AllowNet: true})
			v.activeContracts = []*object.PackageContract{{PackageName: "allowed_pkg", Network: true}}
			if err := v.Run(); err != nil {
				errs <- fmt.Sprintf("allowed VM %d failed run: %v", id, err)
				return
			}
			if err := v.CheckPermission(PermNet); err != nil {
				errs <- fmt.Sprintf("allowed VM %d denied net: %v", id, err)
			}
		}(i)

		go func(id int) {
			defer wg.Done()
			v := New(compileProgramForAudit(t, `let y = 20 + 5; y;`))
			v.SetPermissions(&Permissions{AllowNet: false})
			v.activeContracts = []*object.PackageContract{{PackageName: "blocked_pkg", Network: false}}
			if err := v.Run(); err != nil {
				errs <- fmt.Sprintf("blocked VM %d failed run: %v", id, err)
				return
			}
			if err := v.CheckPermission(PermNet); err == nil {
				errs <- fmt.Sprintf("blocked VM %d unexpectedly allowed net", id)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatal(e)
	}
}

func TestM3_Sec03_SpawnBuiltinContractPropagation(t *testing.T) {
	ch := make(chan error, 2)
	b := &object.Builtin{
		Fn: func(args ...object.Object) object.Object {
			ch <- CheckPermission(PermRun)
			return Null
		},
		FnVM: func(vmCtx any, args ...object.Object) object.Object {
			v, ok := vmCtx.(*VM)
			if !ok || v == nil {
				ch <- fmt.Errorf("expected non-nil *VM in FnVM")
				return Null
			}
			ch <- v.CheckPermission(PermRun)
			return Null
		},
	}

	// Build a closure that calls OpSpawn on the passed builtin
	bc4 := compileProgramForAudit(t, `fn(target) { spawn target(); }`)
	vmSpawn := New(bc4)
	vmSpawn.activeContracts = []*object.PackageContract{{PackageName: "no_subproc", Subprocess: false}}
	if err := vmSpawn.Run(); err != nil {
		t.Fatalf("compile closure failed: %v", err)
	}
	closure := vmSpawn.LastPoppedStackElem()
	if _, err := vmSpawn.ExecuteCallable(closure, b); err != nil {
		t.Fatalf("ExecuteCallable failed: %v", err)
	}
	select {
	case permErr := <-ch:
		if permErr == nil || !strings.Contains(permErr.Error(), "SecurityError") {
			t.Fatalf("expected SecurityError inside spawned builtin, got %v", permErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for spawned builtin")
	}

	// Now verify permitted VM succeeds
	vmAllowed := New(bc4)
	vmAllowed.activeContracts = []*object.PackageContract{{PackageName: "ok_subproc", Subprocess: true}}
	if err := vmAllowed.Run(); err != nil {
		t.Fatalf("run failed: %v", err)
	}
	closure2 := vmAllowed.LastPoppedStackElem()
	if _, err := vmAllowed.ExecuteCallable(closure2, b); err != nil {
		t.Fatalf("ExecuteCallable failed: %v", err)
	}
	select {
	case permErr := <-ch:
		if permErr != nil {
			t.Fatalf("expected nil permission error in allowed VM, got %v", permErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for spawned builtin")
	}
}

func TestM3_Sec04_HttpServerAndMonadFnVM(t *testing.T) {
	// 1. HttpServer.listen rejects PermNet denial via vm.CheckPermission
	srcDeny := `
		let srv = http_server();
		srv.get("/hi", fn(req, res) { res.send("ok"); });
		srv.listen("127.0.0.1:0");
	`
	vDeny := New(compileProgramForAudit(t, srcDeny))
	vDeny.SetPermissions(&Permissions{AllowNet: false})
	if err := vDeny.Run(); err == nil || !strings.Contains(err.Error(), "PermissionDenied") {
		t.Fatalf("expected PermissionDenied on HttpServer.listen when AllowNet=false, got %v", err)
	}

	// 2. HttpServer.listen runs handlers via callerVM (with GetActiveVM() == nil) and sets Location before WriteHeader on redirect
	SetActiveVM(nil)
	srcServer := `
		let srv = http_server();
		let tag = "VM_ISOLATED";
		srv.get("/hello", fn(req, res) {
			res.send(tag + ":" + req.query["name"]);
		});
		srv.get("/redir", fn(req, res) {
			res.redirect("/target", 301);
		});
		srv.listen("127.0.0.1:19876");
		srv;
	`
	resObj, err := runAuditScript(t, srcServer)
	if err != nil {
		t.Fatalf("http server start failed: %v", err)
	}
	srv := resObj.(*object.HttpServer)
	defer srv.Close()

	client := &http.Client{
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Get("http://127.0.0.1:19876/hello?name=Bramand")
	if err != nil {
		t.Fatalf("HTTP GET /hello failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "VM_ISOLATED:Bramand" {
		t.Fatalf("expected 'VM_ISOLATED:Bramand', got %q", string(body))
	}

	redirResp, err := client.Get("http://127.0.0.1:19876/redir")
	if err != nil {
		t.Fatalf("HTTP GET /redir failed: %v", err)
	}
	redirResp.Body.Close()
	if redirResp.StatusCode != 301 || redirResp.Header.Get("Location") != "/target" {
		t.Fatalf("expected 301 Location=/target, got status=%d location=%q", redirResp.StatusCode, redirResp.Header.Get("Location"))
	}

	// 3. Result/Option map & and_then use FnVM without global activeVM
	monadSrc := `
		let mul = 10;
		let r1 = Ok(4).map(fn(x) { return x * mul; });
		let r2 = Ok(4).and_then(fn(x) { return Ok(x + mul); });
		let o1 = Some(3).map(fn(x) { return x + mul; });
		let o2 = Some(3).and_then(fn(x) { return Some(x * mul); });
		[r1.unwrap(), r2.unwrap(), o1.unwrap(), o2.unwrap()];
	`
	monadRes, err := runAuditScript(t, monadSrc)
	if err != nil {
		t.Fatalf("monad test failed: %v", err)
	}
	if monadRes.Inspect() != "[40, 14, 13, 30]" {
		t.Fatalf("expected [40, 14, 13, 30], got %s", monadRes.Inspect())
	}
}

func TestM3_Conc01_LoopVarCellCapture(t *testing.T) {
	src := `
		// Top-level for-in closure capture
		let top_fns = [];
		for x in [10, 20, 30] {
			top_fns = push(top_fns, fn() { return x; });
		}
		let top_vals = [top_fns[0](), top_fns[1](), top_fns[2]()];

		// Top-level for k, v in hash closure capture
		let kv_fns = [];
		for k, v in {"b": 2, "a": 1} {
			kv_fns = push(kv_fns, fn() { return k + "=" + str(v); });
		}
		let kv_vals = sort([kv_fns[0](), kv_fns[1]()]);

		// Inside function: for-in + while block let + mutation after capture
		fn inside_fn() {
			let fns = [];
			for item in [1, 2, 3] {
				let doubled = item * 2;
				fns = push(fns, fn() { return [item, doubled]; });
				item = item + 100; // mutates current iteration's cell only
			}
			let w_fns = [];
			let i = 0;
			while i < 3 {
				let captured = i * 10;
				w_fns = push(w_fns, fn() { return captured; });
				i += 1;
			}
			return [
				fns[0](), fns[1](), fns[2](),
				w_fns[0](), w_fns[1](), w_fns[2]()
			];
		}

		[top_vals, kv_vals, inside_fn()];
	`
	res, err := runAuditScript(t, src)
	if err != nil {
		t.Fatalf("loop capture test failed: %v", err)
	}
	expected := "[[10, 20, 30], [a=1, b=2], [[101, 2], [102, 4], [103, 6], 0, 10, 20]]"
	if res.Inspect() != expected {
		t.Fatalf("expected %s, got %s", expected, res.Inspect())
	}
}

func TestM3_Conc02_BytesAndArrayConcurrencyAndLockOrder(t *testing.T) {
	b1 := object.NewBytes([]byte{1, 2, 3, 4})
	b2 := object.NewBytes([]byte{1, 2, 3, 4})
	a1 := &object.Array{Elements: []object.Object{&object.Integer{Value: 1}, &object.Integer{Value: 2}}}
	a2 := &object.Array{Elements: []object.Object{&object.Integer{Value: 1}, &object.Integer{Value: 2}}}

	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				if id%2 == 0 {
					_ = ObjectsEqual(b1, b2)
					_ = ObjectsEqual(a1, a2)
				} else {
					_ = ObjectsEqual(b2, b1)
					_ = ObjectsEqual(a2, a1)
				}
				b1.Mu.Lock()
				b1.Value[0] = byte(j)
				b1.Mu.Unlock()

				a1.Mu.Lock()
				a1.Elements[0] = &object.Integer{Value: int64(j)}
				a1.Mu.Unlock()
			}
		}(g)
	}
	wg.Wait()

	// Concurrent array concatenation in VM
	src := `
		let shared = [1, 2, 3];
		let ch = chan(10);
		let i = 0;
		while i < 10 {
			spawn fn() {
				let combined = shared + [4, 5];
				ch <- len(combined);
			}();
			i += 1;
		}
		let sum = 0;
		let j = 0;
		while j < 10 {
			sum += <-ch;
			j += 1;
		}
		sum;
	`
	res, err := runAuditScript(t, src)
	if err != nil {
		t.Fatalf("concurrent array concat failed: %v", err)
	}
	if res.Inspect() != "50" {
		t.Fatalf("expected 50, got %s", res.Inspect())
	}
}

func TestM3_VM01_BigFloatNaNInfAndFloatToIntSafety(t *testing.T) {
	// Comparisons with NaN must not panic
	srcCmp := `
		let nan = 0.0 / 0.0;
		let bf = big_float("12.5");
		let eq = (bf == nan);
		let ne = (bf != nan);
		let lt = (bf < nan);
		let gt = (bf > nan);
		let obj_eq = ObjectsEqualCheck;
	`
	_ = srcCmp

	res, err := runAuditScript(t, `
		let nan = float("NaN");
		let bf = big_float("12.5");
		[bf == nan, bf != nan, bf < nan, bf > nan, bf >= nan];
	`)
	if err != nil {
		t.Fatalf("BigFloat NaN comparison failed: %v", err)
	}
	if res.Inspect() != "[false, true, false, false, false]" {
		t.Fatalf("unexpected BigFloat NaN comparison result: %s", res.Inspect())
	}

	// Arithmetic with NaN / indeterminate Inf must return clean catchable error, never panic
	for _, expr := range []string{
		`big_float("1.0") + float("NaN");`,
		`big_float("1.0").add(float("NaN"));`,
		`big_float("1.0").cmp(float("NaN"));`,
		`big_float("1.0").str(0);`,
		`big_float("1.0").str(2000000);`,
		`float("NaN").to_int();`,
		`float("Inf").to_int();`,
		`(1e30).to_int();`,
		`big_float("Infinity") - big_float("Infinity");`,
		`big_float("Infinity") * 0.0;`,
	} {
		val, runErr := runAuditScript(t, expr)
		if runErr == nil {
			if errObj, isErr := val.(*object.Error); !isErr {
				t.Fatalf("expected error for %q, got %T (%s)", expr, val, val.Inspect())
			} else {
				_ = errObj
			}
		}
	}

	// ObjectsEqual on Float(NaN) must be false and not panic on BigFloat
	nanObj := &object.Float{Value: 0.0}
	nanObj.Value = nanObj.Value / nanObj.Value
	bfNaN := &object.BigFloat{Value: nil}
	if ObjectsEqual(nanObj, nanObj) {
		t.Fatalf("expected ObjectsEqual(NaN, NaN) == false")
	}
	if !ObjectsEqual(bfNaN, &object.BigFloat{Value: nil}) {
		t.Fatalf("expected nil BigFloat == nil BigFloat")
	}
}

func TestM3_VM02_VM03_TryPropagateExecuteCallableAndStructSync(t *testing.T) {
	// 1. [VM-02] OpTryPropagate at framesIndex == 1 inside ExecuteCallable runs defer and returns Err/None
	srcProp := `
		let defer_ran = false;
		let top_err = fn() {
			defer fn() { defer_ran = true; }();
			let v = Err("bad_input")?;
			return Ok(v);
		};
		let top_none = fn() {
			defer fn() { defer_ran = true; }();
			let v = None()?;
			return Some(v);
		};
		[top_err, top_none, fn() { return defer_ran; }];
	`
	bc := compileProgramForAudit(t, srcProp)
	m := New(bc)
	if err := m.Run(); err != nil {
		t.Fatalf("setup failed: %v", err)
	}
	arr := m.LastPoppedStackElem().(*object.Array)
	errRes, err := m.ExecuteCallable(arr.Elements[0])
	if err != nil {
		t.Fatalf("ExecuteCallable(top_err) error: %v", err)
	}
	rObj, ok := errRes.(*object.Result)
	if !ok || rObj.IsOk || rObj.Err.Inspect() != "bad_input" {
		t.Fatalf("expected Err(bad_input) from OpTryPropagate at frame 1, got %T (%v)", errRes, errRes)
	}
	ranObj, _ := m.ExecuteCallable(arr.Elements[2])
	if ranObj != True {
		t.Fatalf("expected defer_ran == true after OpTryPropagate at frame 1, got %v", ranObj)
	}
	noneRes, err := m.ExecuteCallable(arr.Elements[1])
	if err != nil {
		t.Fatalf("ExecuteCallable(top_none) error: %v", err)
	}
	oObj, ok := noneRes.(*object.Option)
	if !ok || oObj.HasValue {
		t.Fatalf("expected None from OpTryPropagate at frame 1, got %T (%v)", noneRes, noneRes)
	}

	// 2. [VM-03] ExecuteCallable on __call__ struct, bound method, async fn, Builtin fatal vs non-fatal
	srcExec := `
		struct Greeter {
			prefix,
			fn __call__(name) {
				defer fn() { prefix = prefix + "!"; }();
				return prefix + " " + name;
			}
			fn greet(name) {
				return prefix + ":" + name;
			}
		}
		let g = Greeter("Hi");
		let async_fn = async fn(x) { return x * 3; };
		[g, g.greet, async_fn];
	`
	bcExec := compileProgramForAudit(t, srcExec)
	mExec := New(bcExec)
	if err := mExec.Run(); err != nil {
		t.Fatalf("setup failed: %v", err)
	}
	execArr := mExec.LastPoppedStackElem().(*object.Array)
	callRes, err := mExec.ExecuteCallable(execArr.Elements[0], &object.String{Value: "World"})
	if err != nil || callRes.Inspect() != "Hi World" {
		t.Fatalf("ExecuteCallable(__call__) failed: res=%v err=%v", callRes, err)
	}
	// Verify defer modified prefix on instance before sync-out!
	greetRes, err := mExec.ExecuteCallable(execArr.Elements[1], &object.String{Value: "User"})
	if err != nil || greetRes.Inspect() != "Hi!:User" {
		t.Fatalf("expected defer mutation 'Hi!' persisted on struct instance, got res=%v err=%v", greetRes, err)
	}
	// Verify async fn via ExecuteCallable
	futRes, err := mExec.ExecuteCallable(execArr.Elements[2], &object.Integer{Value: 7})
	if err != nil {
		t.Fatalf("ExecuteCallable(async fn) error: %v", err)
	}
	fut, ok := futRes.(*object.Future)
	if !ok {
		t.Fatalf("expected Future, got %T", futRes)
	}
	awaited, err := fut.Await()
	if err != nil || awaited.Inspect() != "21" {
		t.Fatalf("expected awaited 21, got %v err=%v", awaited, err)
	}
	// Verify Builtin fatal vs non-fatal
	fatalB := &object.Builtin{Fn: func(a ...object.Object) object.Object { return &object.Error{Message: "fatal", Fatal: true} }}
	nonFatalB := &object.Builtin{Fn: func(a ...object.Object) object.Object { return &object.Error{Message: "soft", Fatal: false} }}
	if _, err := mExec.ExecuteCallable(fatalB); err == nil {
		t.Fatalf("expected Go error from fatal Builtin in ExecuteCallable")
	}
	if resSoft, err := mExec.ExecuteCallable(nonFatalB); err != nil || resSoft.Type() != object.ERROR_OBJ {
		t.Fatalf("expected non-fatal Error object value, got res=%v err=%v", resSoft, err)
	}

	// 3. Nested struct self-method sync (QueryBuilder.where_gt -> where pattern + defer ordering)
	srcStruct := `
		struct Builder {
			conditions,
			tag,
			fn add_cond(c) {
				conditions = conditions + [c];
			}
			fn add_gt(field, val) {
				add_cond([field, ">", val]);
				// Also test calling via instance dot and reading conditions after!
				return len(conditions);
			}
			fn set_via_dot_and_defer(self_ref) {
				defer fn() { tag = tag + "_deferred"; }();
				self_ref.add_cond(["z", "=", 9]);
				return len(conditions);
			}
		}
		let b = Builder([], "init");
		let c1 = b.add_gt("age", 18);
		let c2 = b.add_gt("score", 50);
		let c3 = b.set_via_dot_and_defer(b);
		[c1, c2, c3, len(b.conditions), b.tag];
	`
	structRes, err := runAuditScript(t, srcStruct)
	if err != nil {
		t.Fatalf("struct self-method sync failed: %v", err)
	}
	if structRes.Inspect() != "[1, 2, 3, 3, init_deferred]" {
		t.Fatalf("expected [1, 2, 3, 3, init_deferred], got %s", structRes.Inspect())
	}

	// 4. Actual std/db/query QueryBuilder.where_gt -> where regression (Baseline 12_day11)
	qbSrc := `
		import "std/db/query" as query;
		let q = query.from_table("users");
		q.select(["id", "name", "email"]);
		q.where_gt("age", 18);
		q.where_eq("status", "active");
		q.order_by("id", "ASC");
		q.limit(10);
		q.offset(20);
		q.to_sql();
	`
	qbRes, err := runAuditScript(t, qbSrc)
	if err != nil {
		t.Fatalf("QueryBuilder test failed: %v", err)
	}
	sqlStr := qbRes.Inspect()
	if !strings.Contains(sqlStr, "SELECT id, name, email FROM users") ||
		!strings.Contains(sqlStr, "WHERE age > 18 AND status = 'active'") ||
		!strings.Contains(sqlStr, "ORDER BY id ASC") {
		t.Fatalf("unexpected QueryBuilder SQL: %q", sqlStr)
	}
}

func TestM3_VM04_ShiftsBytesFStringIndexingSpreadAndLimits(t *testing.T) {
	// 1. Shifts & OOM protection
	if _, err := runAuditScript(t, `1 << 100000000;`); err == nil {
		t.Fatalf("expected error for oversized left shift")
	}
	if _, err := runAuditScript(t, `big_int("1") << 100000000;`); err == nil {
		t.Fatalf("expected error for oversized BigInt left shift")
	}
	if _, err := runAuditScript(t, `1 >> -1;`); err == nil {
		t.Fatalf("expected error for negative right shift")
	}
	shiftRes, err := runAuditScript(t, `[1 >> 64, (-1) >> 64, 1 << 64];`)
	if err != nil {
		t.Fatalf("shift >= 64 failed: %v", err)
	}
	if shiftRes.Inspect() != "[0, -1, 18446744073709551616]" {
		t.Fatalf("unexpected shift results: %s", shiftRes.Inspect())
	}

	// 2. f"{bytes}" returns STRING, bytes + str returns BYTES
	fstrRes, err := runAuditScript(t, `
		let b = bytes([65, 66]);
		let s = f"{b}";
		let s2 = "" + b;
		let b2 = b + "C";
		[type(s), type(s2), type(b2), len(b2)];
	`)
	if err != nil {
		t.Fatalf("fstring bytes test failed: %v", err)
	}
	if fstrRes.Inspect() != "[STRING, STRING, BYTES, 3]" {
		t.Fatalf("expected [STRING, STRING, BYTES, 3], got %s", fstrRes.Inspect())
	}

	// 3. ObjectsEqual numeric BigFloat consistency
	eqRes, err := runAuditScript(t, `
		[
			big_float("5") == 5,
			5 == big_float("5"),
			big_float("5.5") == 5.5,
			[big_float("5")] == [5],
			big_int("10") == big_float("10")
		];
	`)
	if err != nil {
		t.Fatalf("BigFloat equality test failed: %v", err)
	}
	if eqRes.Inspect() != "[true, true, true, true, true]" {
		t.Fatalf("expected all true, got %s", eqRes.Inspect())
	}

	// 4. Negative indexing across Array, String (Unicode), Bytes, Tuple
	idxRes, err := runAuditScript(t, `
		let arr = [10, 20, 30];
		let s = "A✦Z";
		let b = bytes([7, 8, 9]);
		let t = (100, 200, 300);
		[arr[-1], arr[-3], arr[-4], s[-1], s[-2], s[-4], b[-1], b[-4], t[-1], t[-4]];
	`)
	if err != nil {
		t.Fatalf("negative indexing test failed: %v", err)
	}
	if idxRes.Inspect() != "[30, 10, null, Z, ✦, null, 9, null, 300, null]" {
		t.Fatalf("unexpected negative index result: %s", idxRes.Inspect())
	}

	// 5. Bytes offset + N integer overflow check
	ovRes, err := runAuditScript(t, `
		let b = bytes(16);
		[type(b.read_u16(9223372036854775807)), type(b.read_u64(9223372036854775805))];
	`)
	if err != nil {
		t.Fatalf("bytes overflow check failed: %v", err)
	}
	if ovRes.Inspect() != "[ERROR, ERROR]" {
		t.Fatalf("expected [ERROR, ERROR], got %s", ovRes.Inspect())
	}

	// 6. OpCallSpread
	spreadRes, err := runAuditScript(t, `
		fn sum4(a, b, c, d) { return a + b + c + d; }
		let mid = [2, 3];
		sum4(1, ...mid, 4);
	`)
	if err != nil || spreadRes.Inspect() != "10" {
		t.Fatalf("OpCallSpread failed: res=%v err=%v", spreadRes, err)
	}

	// 7. Mutex unlock on unlocked mutex returns ERROR without panic
	mtxRes, err := runAuditScript(t, `
		let m = mutex();
		let e = m.unlock();
		m.lock();
		let ok = m.unlock();
		[type(e), ok == null];
	`)
	if err != nil || mtxRes.Inspect() != "[ERROR, true]" {
		t.Fatalf("mutex unlock test failed: res=%v err=%v", mtxRes, err)
	}

	// 8. MaxSteps exact boundary & Timeout check & Contract cleanup on exception
	bcSteps := compileProgramForAudit(t, `1 + 2;`)
	m1 := New(bcSteps)
	m1.SetMaxSteps(1) // Should fail only if > 1 step
	if err := m1.Run(); err == nil {
		t.Fatalf("expected step limit error for >1 steps")
	}
	mExact := New(compileProgramForAudit(t, `true;`))
	mExact.SetMaxSteps(2) // 2 instructions: OpTrue, OpPop -> StepCount == 2, should PASS!
	if err := mExact.Run(); err != nil {
		t.Fatalf("expected SetMaxSteps(2) to allow 2 steps, got %v", err)
	}

	// Contract cleanup when exception unwinds past OpEnterPackage
	cLeak := &object.PackageContract{PackageName: "leaked", Subprocess: false}
	bcLeak := compileProgramForAudit(t, `
		try {
			throw "boom";
		} catch e {
			e;
		}
	`)
	vmLeak := New(bcLeak)
	vmLeak.activeContracts = []*object.PackageContract{cLeak}
	// Simulate an inner frame pushing a contract via OpEnterPackage would restore to handler.ContractDepth;
	// verify handleException trims activeContracts to handler.ContractDepth:
	vmLeak.frames[0].PushHandlerWithContractDepth(len(bcLeak.Instructions)-1, 0, 0)
	vmLeak.activeContracts = append(vmLeak.activeContracts, cLeak)
	_ = vmLeak.handleException(&object.Error{Message: "test"})
	if len(vmLeak.activeContracts) != 0 {
		t.Fatalf("expected activeContracts trimmed to 0 on exception catch, got %d", len(vmLeak.activeContracts))
	}

	// RunProfiled counts caught exception opcode
	mProf := New(compileProgramForAudit(t, `
		try {
			let x = 10 / 0;
		} catch e {
			"ok";
		}
	`))
	rep, err := mProf.RunProfiled()
	if err != nil {
		t.Fatalf("RunProfiled failed: %v", err)
	}
	foundDiv := false
	for _, st := range rep.Stats {
		if st.Name == "OpDiv" && st.Count == 1 {
			foundDiv = true
		}
	}
	if !foundDiv {
		t.Fatalf("expected OpDiv recorded in profiler even when caught by try/catch")
	}
}

func TestVM_StructDeferSelfMethodSyncAndTryPropagate(t *testing.T) {
	// [VM-02]/[VM-03] Regression: when a struct method mutates a field and defers a sibling
	// method call on self (via return or OpTryPropagate '?'), the modified fields must be
	// flushed to Instance BEFORE runDefers executes so the deferred method sees fresh state
	// and does not overwrite the shared Cell with stale Instance values.
	srcReturn := `
		struct Box {
			x,
			y,
			fn set_y(v) {
				y = x + v;
			}
			fn run_with_defer() {
				defer set_y(100);
				x = 42;
				return x;
			}
		}
		let b = Box(0, 0);
		let rx = b.run_with_defer();
		[rx, b.x, b.y];
	`
	resRet, err := runAuditScript(t, srcReturn)
	if err != nil {
		t.Fatalf("struct defer self-method return failed: %v", err)
	}
	if resRet.Inspect() != "[42, 42, 142]" {
		t.Fatalf("expected [42, 42, 142], got %s", resRet.Inspect())
	}

	srcProp := `
		struct Runner {
			step,
			fn mark(s) {
				step = step + ":" + s;
			}
			fn go(flag) {
				defer mark("done");
				step = "started";
				let v = (flag ? Ok(10) : Err("fail"))?;
				return Ok(v);
			}
		}
		let r = Runner("init");
		let out = r.go(false);
		[out.is_err(), r.step];
	`
	resProp, err := runAuditScript(t, srcProp)
	if err != nil {
		t.Fatalf("struct defer self-method ? failed: %v", err)
	}
	if resProp.Inspect() != "[true, started:done]" {
		t.Fatalf("expected [true, started:done], got %s", resProp.Inspect())
	}
}

func TestM3_Gate2_OpSpawnSpreadFrameContractAndTupleSpread(t *testing.T) {
	// 1. OpSpawnSpread with closure & spread args
	resSpawnSpread, err := runAuditScript(t, `
		let ch = chan(1);
		fn send_sum(a, b, c) {
			ch <- (a + b + c);
		}
		let pair = [20, 30];
		spawn send_sum(10, ...pair);
		<-ch;
	`)
	if err != nil {
		t.Fatalf("OpSpawnSpread failed: %v", err)
	}
	if resSpawnSpread.Inspect() != "60" {
		t.Fatalf("expected 60 from OpSpawnSpread, got %s", resSpawnSpread.Inspect())
	}

	// 2. frame.contract inheritance across spawn, async fn, and HttpServer.listen
	// (when activeContracts is empty, e.g., calling an exported function of a restricted package)
	restrictedContract := &object.PackageContract{
		PackageName:     "restricted_frame_pkg",
		Network:         false,
		FilesystemRead:  true,
		FilesystemWrite: false,
		Subprocess:      false,
	}

	// Verify spawn <closure> and spawn <FnVM builtin> inside a frame with Contract inherit frame.contract
	probeCh := make(chan error, 4)
	probeBuiltin := &object.Builtin{
		Fn: func(args ...object.Object) object.Object {
			return Null
		},
		FnVM: func(vmCtx any, args ...object.Object) object.Object {
			v, _ := vmCtx.(*VM)
			probeCh <- v.CheckPermission(PermRun)
			return Null
		},
	}

	// Create a closure whose CompiledFunction carries Contract, and inside it spawn a closure AND a builtin
	bcFrame := compileProgramForAudit(t, `
		fn(b_target, extra) {
			let ch = chan(1);
			spawn fn() {
				try {
					ch <- exec("echo nope");
				} catch e {
					ch <- e.message;
				}
			}();
			let args = [1];
			spawn b_target(...args);
			let async_task = async fn() {
				return exec("echo nope_async");
			};
			let fut = async_task();
			let r1 = <-ch;
			let r2 = null;
			try {
				r2 = await fut;
			} catch e {
				r2 = e.message;
			}
			return [r1, r2];
		}
	`)
	vmFrame := New(bcFrame)
	if err := vmFrame.Run(); err != nil {
		t.Fatalf("compile wrapper failed: %v", err)
	}
	outerCl := vmFrame.LastPoppedStackElem().(*object.Closure)
	// Attach package contract ONLY to outerCl.Fn.Contract (not vmFrame.activeContracts!)
	outerCl.Fn.Contract = restrictedContract

	outObj, err := vmFrame.ExecuteCallable(outerCl, probeBuiltin, &object.Integer{Value: 0})
	if err != nil {
		t.Fatalf("outerCl ExecuteCallable failed: %v", err)
	}
	outStr := outObj.Inspect()
	if !strings.Contains(outStr, "SecurityError") || !strings.Contains(outStr, "restricted_frame_pkg") {
		t.Fatalf("expected SecurityError from frame.contract in spawn/async, got %s", outStr)
	}
	select {
	case bErr := <-probeCh:
		if bErr == nil || !strings.Contains(bErr.Error(), "restricted_frame_pkg") {
			t.Fatalf("expected SecurityError from frame.contract in OpSpawnSpread builtin, got %v", bErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for OpSpawnSpread builtin probe")
	}

	// Verify HttpServer.listen inherits frame.contract (denying PermNet before listening)
	bcHTTP := compileProgramForAudit(t, `
		fn() {
			let srv = http_server();
			return srv.listen("127.0.0.1:0");
		}
	`)
	vmHTTP := New(bcHTTP)
	if err := vmHTTP.Run(); err != nil {
		t.Fatalf("http wrapper setup failed: %v", err)
	}
	httpCl := vmHTTP.LastPoppedStackElem().(*object.Closure)
	httpCl.Fn.Contract = restrictedContract
	if _, err := vmHTTP.ExecuteCallable(httpCl); err == nil || !strings.Contains(err.Error(), "restricted_frame_pkg") {
		t.Fatalf("expected SecurityError from frame.contract in HttpServer.listen, got %v", err)
	}

	// Verify HttpServer.listen route handler inherits frame.contract (denying exec inside handler!)
	bcHTTPHandler := compileProgramForAudit(t, `
		fn() {
			let srv = http_server();
			srv.get("/check", fn(req, res) {
				let r = exec("echo blocked");
				res.send("allowed");
			});
			srv.listen("127.0.0.1:19877");
			return srv;
		}
	`)
	vmHTTP2 := New(bcHTTPHandler)
	if err := vmHTTP2.Run(); err != nil {
		t.Fatalf("http2 wrapper setup failed: %v", err)
	}
	httpCl2 := vmHTTP2.LastPoppedStackElem().(*object.Closure)
	httpCl2.Fn.Contract = &object.PackageContract{
		PackageName:     "net_ok_subproc_no",
		Network:         true,
		FilesystemRead:  true,
		FilesystemWrite: false,
		Subprocess:      false,
	}
	srvObj, err := vmHTTP2.ExecuteCallable(httpCl2)
	if err != nil {
		t.Fatalf("http2 listen failed: %v", err)
	}
	srv2 := srvObj.(*object.HttpServer)
	defer srv2.Close()

	resp, err := http.Get("http://127.0.0.1:19877/check")
	if err != nil {
		t.Fatalf("GET /check failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 500 || !strings.Contains(string(body), "SecurityError") {
		t.Fatalf("expected 500 SecurityError from route handler inheriting frame.contract, got status=%d body=%q", resp.StatusCode, string(body))
	}

	// 3. Concurrent buildTuple array spread safety
	sharedArr := &object.Array{Elements: []object.Object{&object.Integer{Value: 1}, &object.Integer{Value: 2}, &object.Integer{Value: 3}}}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			sharedArr.Mu.Lock()
			if len(sharedArr.Elements) > 10 {
				sharedArr.Elements = sharedArr.Elements[:3]
			} else {
				sharedArr.Elements = append(sharedArr.Elements, &object.Integer{Value: int64(i)})
			}
			sharedArr.Mu.Unlock()
		}
	}()
	go func() {
		defer wg.Done()
		tmpVM := New(&compiler.Bytecode{})
		for i := 0; i < 200; i++ {
			tmpVM.stack[0] = &object.SpreadWrapper{Value: sharedArr}
			tup := tmpVM.buildTuple(0, 1).(*object.Tuple)
			if len(tup.Elements) < 3 {
				t.Errorf("unexpected short tuple length: %d", len(tup.Elements))
			}
		}
	}()
	wg.Wait()
}
