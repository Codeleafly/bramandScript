# BramandScript Ultra-Deep Audit & Fix Report (`bug.md`)

- **Repository**: `/data/data/com.termux/files/home/bramandScript`
- **Branch**: `feature/ultra-deep-audit-fixes` (branched off `main` at `17ef43d`; `main` untouched)
- **Toolchain & Dependencies**: Pure Go Standard Library + Pure Native BramandScript (`0` third-party packages; bytecode-first VM)
- **Compliance**: Strictly English documentation; strictly zero emojis (clean ASCII/Unicode symbols only per `AGENTS.md`)
- **Verification Snapshot**:
  - `go test ./...` -> PASS (`ast`, `code`, `compiler`, `diagnostics`, `formatter`, `lexer`, `object`, `parser`, `pkg`, `repl`, `stdlib/go_std`, `testrunner`, `token`, `vm`)
  - `GOOS=windows GOARCH=amd64 go build ./...` -> PASS
  - `go build -o bramand main.go` -> PASS
  - `./bramand test` -> **44/44 test files passed, 481/481 test cases passed** (all 3 pre-existing baseline failures resolved + new regression suites `tests/regression_core_audit_test.bmd` and `tests/regression_stdlib_audit_test.bmd`)

---

## Executive Summary

| Audit Section | Scope | CRITICAL | HIGH | MEDIUM | LOW | Total | Status |
|---|---|---|---|---|---|---|---|
| **Section A: User Independent Audit (`[SEC-01]`..`[PKG-04]`)** | Security, Concurrency, Compiler, Parser, VM, Stdlib, Pkg/CLI | 11 | 22 | 2 | 0 | **35** | `[FIXED]` |
| **Section B.1: Frontend** | `token/`, `lexer/`, `ast/`, `parser/`, `code/`, `formatter/`, `diagnostics/` | 0 | 13 | 11 | 4 | **28** | `[FIXED]` |
| **Section B.2: Object & Compiler** | `object/`, `compiler/` | 3 | 20 | 6 | 0 | **29** | `[FIXED]` |
| **Section B.3: VM Core, Ops & Security** | `vm/vm.go`, `frame.go`, `permissions.go`, `profiler.go`, `record.go`, `stdout.go`, `test_state.go`, `ops_*.go` | 2 | 11 | 8 | 0 | **21** | `[FIXED]` |
| **Section B.4: VM Builtins & Go Stdlib** | `compiler/builtins.go`, `vm/builtins*.go`, `stdlib/go_std/` | 2 | 18 | 6 | 0 | **26** | `[FIXED]` |
| **Section B.5: Pure `.bmd` Standard Library** | `stdlib/bmd_std/**/*.bmd` | 2 | 22 | 14 | 5 | **43** | `[FIXED]` |
| **Section B.6: Pkg, CLI, REPL & TestRunner** | `pkg/`, `main.go`, `repl/`, `testrunner/` | 1 | 6 | 6 | 0 | **13** | `[FIXED]` |
| **Total Verified Bugs** | **All Core Packages & Standard Library** | **21** | **112** | **53** | **9** | **195** | **100% `[FIXED]`** |

---

## Section A: User Independent Audit Bugs (`[SEC-01]` .. `[PKG-04]`)

### `[SEC-01]` Unchecked Network & AI Builtins Bypass `--allow-net` & `PackageContract`
- **Severity**: CRITICAL
- **Category**: Security / Capabilities
- **File Path**: `vm/builtins_net.go`, `vm/builtins_ai.go`
- **Pre-fix -> Post-fix Lines & Symbol**:
  - `vm/builtins_net.go`: `405-417, 572-719` -> `406-750` (`udp_connect`, `http_get`, `http_post`, `http_put`, `http_delete`, `http_request`, `ws_connect`)
  - `vm/builtins_ai.go`: `20-295` -> `20-340` (`ai_prompt`, `ai_stream`, `ai_structured`)
- **Verified Root Cause**: Outbound HTTP, WebSocket, UDP, and AI network builtins executed `executeHttpRequest`, `object.WsConnect`, and `net.DialUDP` without invoking `CheckPermission(PermNet)`. Furthermore, `ai_structured` called `promptBuiltin.Fn(...)` directly instead of forwarding the executing `*vm.VM` context.
- **Concrete Trigger / Reproduction**: Calling `http_get("https://example.com")`, `ws_connect("ws://127.0.0.1:8080")`, `udp_connect("127.0.0.1:53")`, or `ai_prompt("hi")` when `AllowNet = false` or inside a package constrained by `PackageContract{Network: false}`.
- **Fix Summary**: Migrated all 10 network and AI builtins to `newVMBuiltin` (`FnVM`), enforcing `vmCheckPermission(vmCtx, PermNet)` and returning `&object.Error{Message: err.Error(), Fatal: true}` on denial, while propagating `vmCtx` through `ai_structured` and `ai_stream` callbacks.
- **Status & Verification**: `[FIXED]` — `vm.TestAuditSEC01_NetworkAndAIPermissions` (`vm/builtins_audit_test.go`).

### `[SEC-02]` `eval()` Sandbox Escape Bypassing `PackageContract`, Permissions & Resource Limits
- **Severity**: CRITICAL
- **Category**: Security / Sandboxing
- **File Path**: `vm/builtins_eval.go`
- **Pre-fix -> Post-fix Lines & Symbol**: `13-115` -> `15-210` (`EvalSession`, `eval`, `create_session`, `session_vars`)
- **Verified Root Cause**: `eval()` spawned a fresh `childVM` with empty `activeContracts`, default permissive state, and zero `MaxSteps`/`Timeout` inheritance, while overwriting package-global `activeVM`. `EvalSession` also lacked a mutex for concurrent `eval(..., sess)` / `session_vars(sess)` calls.
- **Concrete Trigger / Reproduction**: Inside a restricted package (`PackageContract{Network: false, Exec: false}`) or step-limited VM, calling `eval("http_get('http://127.0.0.1/')")` escaped all security contracts and limits.
- **Fix Summary**: Converted `eval` and `create_session` to `newVMBuiltin`, propagating cloned `activeContracts`, frame contracts, `perms`/`permsExplicit`, remaining `MaxSteps`, `Timeout`, and `StartTime` onto `childVM` and `EvalSession`; charged `childVM.StepCount` back to `parentVM`; added `sync.Mutex` on `EvalSession`; removed global `SetActiveVM` mutations.
- **Status & Verification**: `[FIXED]` — `vm.TestAuditSEC02_EvalSandboxInheritanceAndConcurrency` (`vm/builtins_audit_test.go`).

### `[SEC-03]` `spawn <builtin>` Bypasses `PackageContract` & VM Permissions
- **Severity**: CRITICAL
- **Category**: Security / Concurrency
- **File Path**: `vm/vm.go`
- **Pre-fix -> Post-fix Lines & Symbol**: `1245-1281` -> `1709-1780` (`(*VM).runLoop` -> `case code.OpSpawn`)
- **Verified Root Cause**: When `OpSpawn` targeted an `*object.Builtin`, the spawned goroutine called `b.Fn(taskArgs...)` directly without constructing a child `*VM`, leaving `GetActiveVM() == nil` and completely bypassing `activeContracts`, `Permissions`, `FnVM`, `MaxSteps`, and `Timeout`.
- **Concrete Trigger / Reproduction**: Running `spawn exec("id")` or `spawn http_get("http://127.0.0.1")` inside a restricted `PackageContract` or `--allow-net=false` VM.
- **Fix Summary**: Updated `OpSpawn` for `*object.Builtin` to allocate a child `*VM` inheriting cloned `activeContracts`, cloned `perms`, `permsExplicit`, `globalsMu`, `MaxSteps`, `Timeout`, and `StartTime`, executing `childVM.callBuiltinDirect(b, taskArgs...)`. Also added `__call__` hash dispatch and `newChildVMSafe` error propagation on `*object.Closure`.
- **Status & Verification**: `[FIXED]` — `vm.TestM3_Sec03_SpawnBuiltinContractPropagation` (`vm/vm_audit_test.go`).

### `[SEC-04]` Single Global `activeVM` & Unsynchronized `Permissions` Cause Cross-Goroutine Races
- **Severity**: CRITICAL
- **Category**: Security / Thread-Safety
- **File Path**: `vm/vm.go`, `vm/permissions.go`, `vm/ops_calls.go`, `vm/ops_index.go`, `vm/ops_methods_net.go`, `vm/builtins*.go`
- **Pre-fix -> Post-fix Lines & Symbol**:
  - `vm/vm.go`: `374-389, 663-666` -> `206-213, 635-773, 923-933` (`(*VM).Run`, `(*VM).ExecuteCallable`, `(*VM).SetPermissions`)
  - `vm/permissions.go`: `27-93` -> `20-165` (`GetPermissions`, `SetPermissions`, `ResetPermissions`, `(*VM).CheckPermission`)
  - `vm/ops_calls.go`: `129-144` -> `184-215` (`(*VM).callBuiltin`)
  - `vm/ops_index.go`: `500-610` -> `463-620` (`executeResultMethod`, `executeOptionMethod`)
  - `vm/ops_methods_net.go`: `396-527` -> `36-620` (`executeNetMethod`)
- **Verified Root Cause**: `(*VM).Run()` mutated a single package-global `activeVM` pointer; `globalPermissions` was an unsynchronized pointer; `flag.Lookup("test.v") != nil` bypassed explicit `SetPermissions`; builtins, `Actor`, `HttpServer.listen`, and `Result`/`Option` callbacks relied on global `GetActiveVM()` / `CheckPermission` / `ExecuteCallable`.
- **Concrete Trigger / Reproduction**: Executing two VMs concurrently on Go goroutines with opposing `Permissions` or `PackageContract`s, or calling `SetPermissions` under `go test`.
- **Fix Summary**: Eliminated `SetActiveVM` from `(*VM).Run()`; added per-VM `perms`, `permsExplicit`, `globalsMu`, `(*VM).CheckPermission`, and `(*VM).ExecuteCallable`; guarded `globalPermissions` with `permsMu` and tracked `permissionsExplicitlyConfigured`; migrated `callBuiltin` to `FnVM` (`object.BuiltinWithVMFunction`) across all VM ops and builtins.
- **Status & Verification**: `[FIXED]` — `vm.TestM3_Sec03_Sec04_PerVMContextAndIsolation`, `vm.TestM3_Sec04_HttpServerAndMonadFnVM` (`vm/vm_audit_test.go`).

### `[CONC-01]` Classic Loop-Variable Shared-Cell Capture Race
- **Severity**: CRITICAL
- **Category**: Concurrency / Compiler & VM Semantics
- **File Path**: `code/code.go`, `compiler/symbol_table.go`, `compiler/compile_statements.go`, `compiler/compiler.go`, `vm/vm.go`
- **Pre-fix -> Post-fix Lines & Symbol**:
  - `code/code.go`: `112, 185` (`OpDefLocal`)
  - `compiler/symbol_table.go`: `111-132` -> `135-160` (`DefineLocal`)
  - `compiler/compile_statements.go`: `65-108, 312-438` -> `790-970` (`ForInStatement`, `LetStatement`, `ConstStatement`)
  - `vm/vm.go`: `236-267, 965-1015, 1354-1393` -> `250-309, 1344-1415, 1909-1955` (`OpDefLocal`, `OpGetLocal`, `OpSetLocal`, `OpGetFree`, `OpSetFree`)
- **Verified Root Cause**: Loop variables and loop-body declarations reused a single slot (`OpSetLocal` mutated the existing `*object.Cell` in-place inside functions, and top-level loops used `GlobalScope` without cells), causing every captured closure to observe the final iteration's value. `*object.Cell` also lacked mutex synchronization.
- **Concrete Trigger / Reproduction**: `let fns = []; for x in [1, 2, 3] { push(fns, fn() { return x; }); }` (at top-level or inside a function), or `while i < 3 { let v = i; push(fns, fn() { return v; }); i += 1; }`.
- **Fix Summary**: Added `OpDefLocal` in `code/code.go` and `NumLocals` on `compiler.Bytecode`; allocated loop variables and loop-body `let`/`const` declarations in `LocalScope` (`OpDefLocal` detaches the stack slot from any prior iteration's `*object.Cell`, while reassignments use `OpSetLocal`); guarded `Cell.Value` reads/writes with `cell.Mu`.
- **Status & Verification**: `[FIXED]` — `compiler.TestLoopVarLocalScopeAndOpDefLocal` (`compiler/compiler_audit_test.go`), `vm.TestM3_Conc01_LoopVarCellCapture` (`vm/vm_audit_test.go`), `tests/regression_core_audit_test.bmd`.

### `[CONC-02]` Unlocked Concurrent Reads/Writes & Deadlocks on `Array`, `Hash`, `Bytes`, `HttpServer` & Stdlib State
- **Severity**: HIGH
- **Category**: Concurrency / Memory Safety
- **File Path**: `vm/vm.go`, `vm/ops_binary.go`, `vm/ops_index.go`, `vm/ops_methods_net.go`, `vm/builtins_*.go`, `object/net.go`, `stdlib/bmd_std/ws/server.bmd`, `stdlib/bmd_std/ws/connection.bmd`, `stdlib/bmd_std/dns/resolver.bmd`, `stdlib/bmd_std/net/middleware.bmd`, `stdlib/bmd_std/net/ws_room.bmd`
- **Pre-fix -> Post-fix Lines & Symbol**:
  - `vm/vm.go`: `2012-2250` (`objectsEqualDepth`); `vm/ops_binary.go`: `553-590` (`executeArrayConcatenation`); `vm/ops_index.go`: `1-50, 400-440`; `vm/ops_methods_net.go`: `36-640` (`executeNetMethod`, `httpRwLocks`)
  - `vm/builtins_crypto.go`, `builtins_io.go`, `builtins_math.go`, `builtins_stats.go`, `builtins_ai.go`, `builtins_sql.go`, `builtins_net.go`, `builtins_encoding.go`, `builtins_collections.go`, `builtins_fuzz.go`
  - `stdlib/bmd_std/net/middleware.bmd`: `5-139`; `ws_room.bmd`: `5-154`; `ws/server.bmd`: `7-228`; `dns/resolver.bmd`: `12-180`
- **Verified Root Cause**: Multiple VM ops, builtins, network wrappers, and pure `.bmd` modules accessed `Array.Elements`, `Hash.Pairs`, `Bytes.Value`, `HttpResponseWriter`, `RoomHub`, `MiddlewarePipeline`, `ws.clients`, and `dns.CACHE` without synchronization, and `objectsEqualDepth` locked `l.Mu.RLock(); r.Mu.RLock()` on `*object.Bytes` in ABBA deadlock order.
- **Concrete Trigger / Reproduction**: Concurrent `spawn` tasks mutating shared arrays/hashes/bytes during concatenation, `==` comparison (`a == b` vs `b == a`), `http_request`, `ai_prompt`, `sql_query`, `csv_stringify`, `ws` broadcast, `rate_limit`, or `dns.resolve`.
- **Fix Summary**: Replaced simultaneous two-object locks in `objectsEqualDepth` and `executeArrayConcatenation` with `l == r` pointer shortcuts plus snapshot-and-unlock; guarded all `Array`/`Hash`/`Bytes` reads and writes across VM ops and builtins; added `httpRwLocks` per `HttpResponseWriter`; added `mutex()` guards in `.bmd` stdlib modules. (See detailed breakdowns in Sections B.2–B.5.)
- **Status & Verification**: `[FIXED]` — `vm.TestM3_Conc02_BytesAndArrayConcurrencyAndLockOrder`, `vm.TestAuditSTD10_VM01_VM04_Builtins`, `tests/37_pure_bmd_ws_test.bmd`, `tests/regression_stdlib_audit_test.bmd`.

### `[CONC-03]` `Actor` Mailbox Overflow Breaks FIFO Ordering, Leaks Goroutines & Races on `StopChan`/`TcpConn`
- **Severity**: CRITICAL
- **Category**: Concurrency / Actor & Networking
- **File Path**: `object/actor.go`, `object/net.go`
- **Pre-fix -> Post-fix Lines & Symbol**:
  - `object/actor.go`: `55-270` -> `139-380` (`Actor.Send`, `Actor.Ask`, `Actor.loop`, `Actor.Restart`, `Actor.Stop`)
  - `object/net.go`: `40-438` -> `86-450` (`TcpConn`, `TlsConn`, `UdpSocket`)
- **Verified Root Cause**: `Actor.Send` spawned an unbounded goroutine whenever the 256-slot channel was full, breaking FIFO delivery, leaking goroutines, and reading `a.StopChan` unlocked; `Restart` could start duplicate `loop()` goroutines; `loop` overwrote `"failed"` with `"stopped"`. `TcpConn`/`TlsConn` lacked separate `readMu`/`writeMu`/`mu` locks across concurrent `Read`/`Write`/`Close`.
- **Concrete Trigger / Reproduction**: Bursting >256 messages to an actor, panicking in an actor handler while calling `Restart()`, or concurrently reading and writing on a `TcpConn`/`TlsConn`.
- **Fix Summary**: Replaced overflow goroutines with a `queueMu`-guarded bounded FIFO slice (`overflow`, max 65536) drained strictly in-order by `loop()`; guarded `StopChan`/`Status` under `Mu` with `loopRunning`/`loopDone`/`stopClosed` synchronization; separated `readMu`/`writeMu`/`mu` on `TcpConn`, `TlsConn`, and `UdpSocket`.
- **Status & Verification**: `[FIXED]` — `object.TestActorMailboxFIFOOrderAndRestartSafety`, `object.TestNetConcurrencyWsFragmentationAndIPv6` (`object/object_audit_test.go`).

### `[COMP-01]` `match` Pattern Matching Fails on Nested Patterns, Missing Hash Keys & Type Checks
- **Severity**: HIGH
- **Category**: Compiler / Pattern Matching
- **File Path**: `compiler/compiler.go`
- **Pre-fix -> Post-fix Lines & Symbol**: `781-998, 1472-1496` -> `1342-1660` (`compileMatchExpression`, `compileMatchPattern`, `compileSeqMatchPattern`)
- **Verified Root Cause**: `MatchExpression` only matched one level of tuple/array/hash patterns without recursion or rest spreads (`...rest`); hash matching indexed `subj[key]` without checking key existence first (so missing keys matched `_` or `null`); sequence checks used eager `OpAnd` so `len(subj)` ran on integers/non-sequences and threw runtime errors.
- **Concrete Trigger / Reproduction**: `match {"a": 1} { case {"missing": _} => 1, _ => 2 }`, `match [1, [2, 3]] { case [1, [a, ...rest]] => a }`, or `match 42 { case [a, b] => 1, _ => 2 }`.
- **Fix Summary**: Implemented recursive `compileMatchPattern` and `compileSeqMatchPattern` supporting arbitrarily nested array/tuple/hash patterns and spreads; emitted `contains(subj, key)` (via `OpGetBuiltin`) before indexing hash pattern entries; replaced eager `OpAnd` with short-circuit `OpJumpNotTruthy`.
- **Status & Verification**: `[FIXED]` — `compiler.TestMatchNestedPatternsHashKeysAndShortCircuit` (`compiler/compiler_audit_test.go`), `tests/regression_core_audit_test.bmd`.

### `[COMP-02]` Spread Operator `...arr` Broken in Function, Method & `spawn` Calls
- **Severity**: HIGH
- **Category**: Compiler & VM / Call Dispatch
- **File Path**: `code/code.go`, `compiler/compiler.go`, `compiler/disasm.go`, `vm/ops_calls.go`, `vm/vm.go`
- **Pre-fix -> Post-fix Lines & Symbol**:
  - `code/code.go`: `113-114, 187-188` (`OpCallSpread`, `OpSpawnSpread`)
  - `compiler/compiler.go`: `1171-1239` -> `284-340, 883-920` (`compileCallArgsAndEmit`, `SpawnExpression`)
  - `compiler/disasm.go`: `94-98` (`FormatInstructions`)
  - `vm/ops_calls.go`: `43-68, 204-265` (`executeCallSpread`, `executeSpawn`)
  - `vm/vm.go`: `1779-1820` (`OpSpawn`, `OpSpawnSpread`)
- **Verified Root Cause**: Function/method calls and `spawn f(...arr)` expressions containing `*ast.SpreadExpression` arguments pushed `*object.SpreadWrapper` onto the stack as a single unexpanded argument and emitted fixed-arity `OpCall` / `OpSpawn` instead of expanding elements.
- **Concrete Trigger / Reproduction**: Calling `f(1, ...[2, 3], 4)`, `obj?.m(...args)`, or `spawn f(1, ...[2, 3])`.
- **Fix Summary**: Added `OpCallSpread` and `OpSpawnSpread` in `code/code.go` (and `disasm.go` formatting); updated `compileCallArgsAndEmit` and `SpawnExpression` to pack spread arguments into `OpArray` and emit `OpCallSpread`/`OpSpawnSpread`; implemented `executeCallSpread` and `executeSpawn` in `vm/ops_calls.go` to unpack spread arrays onto the call stack and dispatch closures, builtins, or `__call__` hashes.
- **Status & Verification**: `[FIXED]` — `compiler.TestSpreadCallCompilation`, `compiler.TestCompilerAudit_SpawnWithSpreadArgs` (`compiler/compiler_audit_test.go`), `vm.TestM3_VM04_ShiftsBytesFStringIndexingSpreadAndLimits`, `vm.TestM3_Gate2_OpSpawnSpreadFrameContractAndTupleSpread` (`vm/vm_audit_test.go`), `tests/regression_core_audit_test.bmd`.

### `[COMP-03]` `import` Scope Leaks, Bare `const` Overwrites, Stdlib Shadowing & Contract Leaks
- **Severity**: HIGH
- **Category**: Compiler / Module System
- **File Path**: `compiler/compile_statements.go`, `stdlib/bmd_std/process/index.bmd`
- **Pre-fix -> Post-fix Lines & Symbol**: `compiler/compile_statements.go:549-844, 1107-1215` -> `508-640, 1102-1370` (`resolveModulePath`, `compileImportStatement`)
- **Verified Root Cause**: Uncached module bodies compiled inline into the caller's scope (leaking module locals/`OpEnterPackage` contracts and leaving `singletonSym` uninitialized if first `import` sat in a dead `if false` branch); bare `import` was allowed inside functions/blocks and overwrote caller `const` symbols; `std/...` could be shadowed by local files or stale `~/.bramand/stdlib`; `embed:/` normalization was inconsistent.
- **Concrete Trigger / Reproduction**: `if false { import "m" as a; } import "m" as b;`, `fn f() { import "m"; }`, `const X = 1; import "./m.bmd";`, or `import "std/math" as m` when local `math.bmd` exists.
- **Fix Summary**: Rejected bare `import "mod"` inside functions/blocks; compiled each uncached module into an isolated zero-arg `<init:path>` `CompiledFunction` guarded by lazy `if singleton == null { initFn(); }` at every import site; enforced `checkNotConstRedecl` on bare top-level imports; normalized `embed:/` -> `embed:` and prioritized embedded stdlib over local/home fallbacks unless `./` or `../` is explicit; aliased `"spawn"` -> `spawn_process` in `std/process` export hash.
- **Status & Verification**: `[FIXED]` — `compiler.TestImportRestrictionsConstAndStdlibPriority` (`compiler/compiler_audit_test.go`), `tests/regression_core_audit_test.bmd`.

### `[COMP-04]` `const` Redeclaration Bypass, `catch` Rethrow Skipping `finally` & `??=` Scope Bugs
- **Severity**: CRITICAL
- **Category**: Compiler / Control Flow & Bindings
- **File Path**: `compiler/compile_statements.go`, `compiler/compiler.go`
- **Pre-fix -> Post-fix Lines & Symbol**:
  - `compiler/compiler.go`: `268-283` (`checkNotConstRedecl`)
  - `compiler/compile_statements.go`: `33-150, 439-587, 945-1040, 1360-1461` -> `21-480, 973-1095, 1411-1620` (`compileStatement`, `ConstStatement`, `compileStructStatement`, `compileTryCatchStatement`, `compileDestructuring`)
- **Verified Root Cause**: `fn`, `struct`, `enum`, destructuring (`let [...]`, `let {...}`, `let (...)`), and `import ... as ...` could overwrite existing `const` bindings; `checkNotConstRedecl` skipped protection when `existing.File == c.currentFile`, allowing bare-imported `const` symbols to be overwritten; `??=` skipped writability checks on `BuiltinScope`/`FunctionScope`; throwing inside a `catch` block bypassed `finally`; compiler-synthesized helpers (`type`/`len`/`slice`) used `Resolve` and could be shadowed.
- **Concrete Trigger / Reproduction**: `const X = 1; fn X() {}`, `let [X] = [2]`, `import "./consts.bmd"; const X = 2;` (or `let [X] = [2];`), `len ??= 1`, or `try { throw "a"; } catch (e) { throw "b"; } finally { cleaned = true; }`.
- **Fix Summary**: Enforced `checkNotConstRedecl` unconditionally (removing `existing.File == c.currentFile` carve-out so bare-imported `const` bindings are equally protected) across all declaration/destructuring/import forms; rejected `BuiltinScope`/`FunctionScope` targets on `??=`; wrapped `CatchBlock` with its own `OpPushHandler` when `FinallyBlock != nil` so `finally` always runs before rethrowing; routed compiler-synthesized helpers through `emitBuiltin` (`OpGetBuiltin`).
- **Status & Verification**: `[FIXED]` — `compiler.TestConstRedeclarationTryFinallyAndNullCoalesce`, `compiler.TestCompilerAudit_BareImportedConstProtection` (`compiler/compiler_audit_test.go`), `tests/regression_core_audit_test.bmd`.

### `[COMP-05]` `for k, v in hash` Runs in `O(N^2 log N)` & Corrupts on In-Loop Mutation
- **Severity**: HIGH
- **Category**: Compiler / Performance & Iteration Semantics
- **File Path**: `compiler/compile_statements.go`, `vm/builtins_collections.go`
- **Pre-fix -> Post-fix Lines & Symbol**: `compiler/compile_statements.go:312-438` -> `790-970` (`compileForInStatement`)
- **Verified Root Cause**: `ForInStatement` lowered loops to per-iteration calls to `__iter_key(col, idx)` and `__iter_val(col, idx)`, which called `getSortedHashKeys(h)` (`O(N log N)`) on every single iteration (`O(N^2 log N)` total) and shifted key indices whenever keys were added or deleted during iteration; string iteration also re-converted `[]rune` on every step (`O(N^2)`).
- **Concrete Trigger / Reproduction**: Iterating a 10,000-entry hash or mutating hash keys inside `for k, v in h { delete(h, k); }`.
- **Fix Summary**: Lowered `Hash` iteration to `keys(col)` called once at loop entry (`O(N log N)` total snapshot, immune to in-loop key insertion/deletion, with `O(1)` value lookup via `OpIndex`); lowered `String` iteration to `split(col, "")` once (`O(N)`); guarded `__iter_*` / `keys` with `Mu.RLock()`.
- **Status & Verification**: `[FIXED]` — `compiler.TestForInHashAndStringOptimization` (`compiler/compiler_audit_test.go`), `tests/regression_core_audit_test.bmd`.

### `[COMP-06]` Missing `c.currentLine` Updates, Unsafe `FoldConstants` & Broken Peephole Optimizer
- **Severity**: CRITICAL
- **Category**: Compiler / Diagnostics & Optimization
- **File Path**: `compiler/compiler.go`, `compiler/optimizer.go`, `compiler/disasm.go`
- **Pre-fix -> Post-fix Lines & Symbol**:
  - `compiler/compiler.go`: `222-240` (`setLine`)
  - `compiler/optimizer.go`: `167-400` -> `174-455` (`FoldConstants`, `OptimizeBytecodeWithSourceMap`)
  - `compiler/disasm.go`: `13-67` -> `13-110` (`FormatBytecode`, `FormatInstructions`)
- **Verified Root Cause**: Multiple AST cases failed to call `setLine`, yielding inaccurate stack-trace line numbers; `FoldConstants` mutated AST nodes in-place and folded `NaN`/`Inf` float expressions; `OptimizeBytecodeWithSourceMap` deleted `OpDup+OpPop` even when `OpPop` was a jump target and cast `uint64` jump offsets to signed `int` without checking `< 0`; `disasm.go` lacked nil and truncation guards.
- **Concrete Trigger / Reproduction**: Branch jumping directly to `OpPop` after `OpDup`, `(-1.0) ** 0.5` with `Optimize = true`, reusing AST after `FoldConstants`, or disassembling truncated bytecode.
- **Fix Summary**: Added `setLine` across all AST expression/statement nodes; made `FoldConstants` non-mutating and skipped `NaN`/`Inf`/oversized-power folds; collected `jumpTargets` before peephole `OpDup+OpPop` elimination and validated `uint64` jump targets; hardened `disasm.go`.
- **Status & Verification**: `[FIXED]` — `compiler.TestOptimizerImmutabilityNaNSkipAndJumpTargetSafety`, `compiler.TestDisasmSafetyAndAnnotations` (`compiler/compiler_audit_test.go`).

### `[PARS-01]` `if (a + 1) * 2 == 10 {` & `while (x) && y {` Syntax Errors
- **Severity**: HIGH
- **Category**: Parser / Grammar
- **File Path**: `parser/parser.go`, `parser/statements.go`
- **Pre-fix -> Post-fix Lines & Symbol**: `parser/parser.go:526-546` -> `576-620` (`parseIfExpression`); `parser/statements.go:68-89` -> `113-145` (`parseWhileStatement`)
- **Verified Root Cause**: Both `parseIfExpression` and `parseWhileStatement` inspected `p.peekTokenIs(token.LPAREN)` and consumed `(` as a full condition wrapper, leaving trailing infix operators (`* 2 == 10`, `&& y`) unconsumed before `{` and failing with syntax errors.
- **Concrete Trigger / Reproduction**: `if (a + 1) * 2 == 10 { return 1; }` or `while (x) && y { break; }`.
- **Fix Summary**: Removed the `hasParen` wrapper assumption in both functions and parsed conditions directly via `p.parseExpression(LOWEST)`.
- **Status & Verification**: `[FIXED]` — `parser.TestParserAuditFixes/PARS01_ParenConditionsWithTrailingOps` (`parser/parser_test.go`).

### `[PARS-02]` `hasMatchingColonAhead()` Breaks on `cond ? foo()? : bar` & `cond ? a()? - 1 : 99`
- **Severity**: HIGH
- **Category**: Parser & Formatter / Operator Disambiguation
- **File Path**: `parser/parser.go`, `formatter/formatter.go`
- **Pre-fix -> Post-fix Lines & Symbol**:
  - `parser/parser.go`: `1058-1091` -> `404-445, 1263-1340` (`peekPrecedence`, `scanMatchingColonAhead`, `hasMatchingColonAhead`, `isTernaryQuestionAhead`)
  - `formatter/formatter.go`: `206-264` -> `563-645, 780-835, 1066-1145` (`hasTernaryColonAheadMulti`, `normalizeSingleOpSpacing`)
- **Verified Root Cause**: Both the parser and formatter counted every `?` at brace depth 0 as opening a ternary, so postfix `?` (`foo()?`) cancelled out the enclosing ternary's `:`; additionally, a postfix `?` followed by binary `-` (e.g. `cond ? a()? - 1 : 99`) tricked lookahead because `-` is also a valid prefix operator, causing `a()? - 1` to misparse and misformat `-` as unary.
- **Concrete Trigger / Reproduction**: `let r = cond ? foo()? : bar;`, `let r2 = cond ? a()? - 1 : 99;`, or `let r3 = cond ?\nfoo()?\n: bar;`.
- **Fix Summary**: Distinguished postfix `?` from ternary `?` in `scanMatchingColonAhead` and `hasTernaryColonAheadMulti` (excluding postfix `?` whose immediately following token is an infix/postfix continuation or binary `-` after a complete expression), persisted `delimStack`/`ternaryStack` across lines in `formatter.Format`, handled `-` after `?` cleanly in `normalizeSingleOpSpacing`, and adjusted `?` precedence in `peekPrecedence()`.
- **Status & Verification**: `[FIXED]` — `parser.TestParserAuditFixes/PARS02_PostfixTryInsideTernaryAndPrecedence`, `parser.TestParserAudit_TernaryWithPostfixTryFollowedByMinus` (`parser/parser_test.go`), `formatter.TestFormatAuditEdgeCases/PostfixTryInsideTernaryAndOptionalCall`.

### `[PARS-03]` Optional Chaining (`a?.b.c`) Doesn't Short-Circuit Full Postfix Chain
- **Severity**: HIGH
- **Category**: Compiler / Optional Chaining
- **File Path**: `compiler/compiler.go`
- **Pre-fix -> Post-fix Lines & Symbol**: `651-802, 1171-1225` -> `1126-1260` (`tryCompileOptionalChain`)
- **Verified Root Cause**: `OptionalDotExpression`, `OptionalIndexExpression`, and `OptionalCallExpression` only short-circuited a single postfix step, so subsequent `.c`, `[0]`, or `()` operations executed on `null` and crashed at runtime.
- **Concrete Trigger / Reproduction**: `let a = null; a?.b.c;`, `a?.[0].x;`, or `a?.().x;`.
- **Fix Summary**: Added `tryCompileOptionalChain` to unwrap the entire contiguous postfix spine (`Dot`, `OptionalDot`, `Index`, `OptionalIndex`, `Call`, `OptionalCall`, `Slice`) and patch every optional `OpJumpNull` to skip the full chain and evaluate to `Null`.
- **Status & Verification**: `[FIXED]` — `compiler.TestOptionalChainingFullChainCompilation` (`compiler/compiler_audit_test.go`), `tests/regression_core_audit_test.bmd`.

### `[PARS-04]` Keyword Variable Names, Unchecked Params, Destructuring & Lexer/REPL Edge Cases
- **Severity**: HIGH
- **Category**: Frontend & REPL / Lexical & Syntactic Validation
- **File Path**: `parser/statements.go`, `parser/parser.go`, `lexer/lexer.go`, `repl/depth.bmd`, `stdlib/bmd_std/process/index.bmd`
- **Pre-fix -> Post-fix Lines & Symbol**:
  - `parser/statements.go`: `129-169` -> `149-225` (`parseLetStatement`, `parseConstStatement`)
  - `parser/parser.go`: `659-896` -> `703-1045` (`parseArrayPattern`, `parseTuplePattern`, `parseHashPattern`, `parseFunctionParameters`, `parseExpressionList`)
  - `lexer/lexer.go`: `334-557` -> `344-615` (`readNumber`, `readString`, `readFormatString`)
  - `repl/depth.bmd`: `4-30` -> `4-72` (`count_delimiter_depth`)
- **Verified Root Cause**: `let`/`const`/params/destructuring accepted reserved keywords; trailing commas and invalid pattern tokens were silently skipped; empty `0x`/`0b`/`0o` emitted `INT`; escaped newlines in strings lost `line`/`col`; `repl/depth.bmd` ignored `\` escapes and comments; `std/process/index.bmd` used `let spawn = spawn_process;`.
- **Concrete Trigger / Reproduction**: `let if = 1;`, `fn f(a,) {}`, `let [123] = x;`, `0x`, `"a\\\nb"`, or `let s = "hello \" { world";` in REPL.
- **Fix Summary**: Restricted variable/param/destructuring names (with contextual soft-keyword allowance for `yield` params used by engine tests); rejected trailing commas and malformed pattern tokens; fixed lexer radix/newline/nested-quote bugs; fixed `repl/depth.bmd` escapes/comments; removed `let spawn` in `std/process` in favor of export alias.
- **Status & Verification**: `[FIXED]` — `parser.TestParserAuditFixes/PARS04_*`, `lexer.TestLexerAuditEdgeCases`, `repl.TestReplDepthEscapedQuotesAndComments`.

### `[VM-01]` `NaN` Panics Entire Go Runtime on `BigFloat` Comparison & Sorting
- **Severity**: HIGH
- **Category**: VM / Numeric Safety
- **File Path**: `vm/ops_binary.go`, `vm/ops_methods_math.go`, `vm/vm.go`, `vm/builtins_collections.go`, `vm/builtins_math.go`, `vm/builtins_stats.go`
- **Pre-fix -> Post-fix Lines & Symbol**:
  - `vm/ops_binary.go`: `340-445, 630-650` -> `377-465, 716-750` (`toBigFloat`, `executeBinaryBigFloatOperation`, `executeBigFloatComparison`)
  - `vm/builtins_collections.go`: `631-657` -> `619-694` (`sort`, `safeBigFloatCmp`, `isNumericNaN`)
- **Verified Root Cause**: `big.Float.SetFloat64(NaN)`, indeterminate `Inf` ops (`Inf - Inf`, `Inf * 0`, `Inf / Inf`), and `Cmp` panicked with `big.ErrNaN`; `sort` fell back to `.Inspect()` on `NaN`, violating strict weak ordering; `big_float` accepted `NaN`/`Inf` and invalid precision `<= 0` or `> 1<<20`.
- **Concrete Trigger / Reproduction**: `big_float("1.0") == float("NaN")`, `sort([0.0/0.0, 3.0, 1, 0.0/0.0, 2.0])`, or `big_float("Inf")`.
- **Fix Summary**: Rejected `NaN`/`Inf` creation and unbounded precision in `big_float`/`toBigFloat`; implemented IEEE 754 `NaN` comparison and `recover()` guards around `big.Float` arithmetic/comparison; implemented `NaN`-last strict weak ordering in `sort`.
- **Status & Verification**: `[FIXED]` — `vm.TestM3_VM01_BigFloatNaNInfAndFloatToIntSafety` (`vm/vm_audit_test.go`), `vm.TestAuditSTD10_VM01_VM04_Builtins` (`vm/builtins_audit_test.go`).

### `[VM-02]` `OpTryPropagate` (`?`) Drops Return Value & `defer` at `framesIndex == 1`
- **Severity**: HIGH
- **Category**: VM / Error Propagation
- **File Path**: `vm/vm.go`
- **Pre-fix -> Post-fix Lines & Symbol**: `1142-1203` -> `495-506, 1730-1778` (`(*VM).runLoop` -> `case code.OpTryPropagate`, `runDefers`)
- **Verified Root Cause**: When `?` propagated an `Err(...)`, `None()`, or `*object.Error` at `framesIndex == 1` (top-level `<main>` or inside `ExecuteCallable`), `OpTryPropagate` pushed onto `stack[sp]` without resetting `sp = 0` (so `LastPoppedStackElem()` read the wrong slot) and skipped `runDefers(frame)` and `syncInstanceOut(frame)`. Additionally, struct self-method calls inside `defer` blocks needed pre-call flushing and post-call `freeEntry` refresh.
- **Concrete Trigger / Reproduction**: Invoking a top-level callable via `ExecuteCallable` that registers `defer` (including a deferred struct self-method mutation) and executes `Err("fail")?`.
- **Fix Summary**: Unified `OpTryPropagate` unwinding through `vm.executeReturnValue(v)` for all frames (`framesIndex >= 1`), ensuring `runDefers` (flushing dirty fields before each deferred call via `flushInstanceBeforeNestedCall` and refreshing `freeEntry` via `refreshCallerInstance`), `syncInstanceOut`, contract depth cleanup, and accurate stack slot return.
- **Status & Verification**: `[FIXED]` — `vm.TestM3_VM02_VM03_TryPropagateExecuteCallableAndStructSync`, `vm.TestVM_StructDeferSelfMethodSyncAndTryPropagate` (`vm/vm_audit_test.go`).

### `[VM-03]` `ExecuteCallable` Gaps, `newChildVM` Cell Unwrapping & Struct Self-Method Sync
- **Severity**: CRITICAL
- **Category**: VM / Callables & OOP State Synchronization
- **File Path**: `vm/vm.go`, `vm/ops_calls.go`
- **Pre-fix -> Post-fix Lines & Symbol**: `vm/vm.go:332-344, 437-591, 1205-1244` -> `390-506, 609-905`; `vm/ops_calls.go:69-160` (`ExecuteCallable`, `newChildVMSafe`, `syncInstanceIn`, `flushInstanceBeforeNestedCall`, `runDefers`, `syncInstanceOut`, `refreshCallerInstance`)
- **Verified Root Cause**: `ExecuteCallable` lacked `__call__` hash dispatch, `IsAsync` futures, `Instance` sync, `Fatal` builtin error handling, and `frames[0]` defer cleanup; `newChildVM` unwrapped `*object.Cell` and shared mutable `cl.Free`; sibling struct method calls (e.g. `QueryBuilder.where_gt` -> `where`, causing Baseline `tests/12_day11_db_storage_test.bmd` failure) and deferred struct self-method calls overwrote mutated instance fields with stale `cl.Free` values on return.
- **Concrete Trigger / Reproduction**: `QueryBuilder.where_gt("age", 25)` calling `where(...)`, `defer self.helper()` modifying struct fields before return/propagation, `ExecuteCallable` on `__call__` / `async fn`, or `spawn` on a struct method.
- **Fix Summary**: Completed `(*VM).ExecuteCallable`; fixed `newChildVMSafe` to copy `cl.Free` and preserve `*object.Cell` locking; added entry `freeEntry` snapshots on `Frame`, sibling `IsMethod` binding in `syncInstanceIn`, `flushInstanceBeforeNestedCall` + `refreshCallerInstance` around both nested calls and `runDefers`, and dirty-only write-back in `syncInstanceOut` (after `runDefers`).
- **Status & Verification**: `[FIXED]` — `vm.TestM3_VM02_VM03_TryPropagateExecuteCallableAndStructSync`, `vm.TestVM_StructDeferSelfMethodSyncAndTryPropagate` (`vm/vm_audit_test.go`), `tests/12_day11_db_storage_test.bmd` (6/6 pass).

### `[VM-04]` `OpShiftLeft` OOM DoS, `f"{bytes}"` Type Bug, `ObjectsEqual`, Conversions & Negative Indexing
- **Severity**: HIGH
- **Category**: VM / Security Limits, Conversions & Indexing
- **File Path**: `vm/ops_binary.go`, `vm/vm.go`, `vm/ops_index.go`, `vm/builtins_types.go`, `vm/builtins_math.go`
- **Pre-fix -> Post-fix Lines & Symbol**:
  - `vm/ops_binary.go`: `28-37, 258-410` -> `15-75, 230-420` (`executeBinaryOperation`, `executeBinaryIntegerOperation`, `executeBinaryBigIntOperation`, `toBigInt`)
  - `vm/vm.go`: `1428-1476` -> `2012-2250` (`objectsEqualDepth`)
  - `vm/ops_index.go`: `101-112, 278-304` -> `106-145, 280-330` (`executeStringIndex`, `executeArrayIndex`, `executeBytesIndex`)
  - `vm/builtins_types.go`: `14-194, 206-304` (`toFloat`, `bramandObjectToNative`, `int`, `float`)
- **Verified Root Cause**: `1 << 100000000` triggered unbounded BigInt OOM; `BYTES_OBJ` preceded `STRING_OBJ` in `+`, making `f"{bytes}"` return `BYTES` instead of `STRING`; `objectsEqualDepth` lacked `BigFloat` cross-type numeric consistency; `int`/`float`/`toFloat` failed on `BigInt`/`BigFloat` and accepted `NaN`/`Inf` in `int()`; `bramandObjectToNative` omitted `Tuple`/`Bytes`/cycle check; negative indexing was inconsistent and `executeStringIndex` allocated `[]rune` on every index.
- **Concrete Trigger / Reproduction**: `1 << 100000000`, `type(f"{bytes([1, 2])}")`, `big_float("5") == 5`, `int(float("NaN"))`, `"A✦Z"[-2]`, `bytes([10, 20])[-1]`.
- **Fix Summary**: Capped shift counts (`0..1_000_000`) and handled `int64` `>> >= 64`; prioritized `leftType == STRING_OBJ` in `+`; unified `objectsEqualDepth` numeric equality; added `BigInt`/`BigFloat`/`NaN`/`Inf`/`Tuple`/`Bytes`/cycle guards in `builtins_types.go`; implemented consistent negative indexing and zero-alloc UTF-8 rune indexing in `vm/ops_index.go`.
- **Status & Verification**: `[FIXED]` — `vm.TestM3_VM04_ShiftsBytesFStringIndexingSpreadAndLimits` (`vm/vm_audit_test.go`), `vm.TestAuditSTD10_VM01_VM04_Builtins` (`vm/builtins_audit_test.go`).

### `[STD-01]` `type(...) == "FUNCTION"` Never Matches User Closures or Builtins
- **Severity**: HIGH
- **Category**: Stdlib / Runtime Type Checks
- **File Path**: `stdlib/bmd_std/net/middleware.bmd`, `io/index.bmd`, `circuitbreaker/index.bmd`, `dataframe/index.bmd`, `https/server.bmd`
- **Pre-fix -> Post-fix Lines & Symbol**: `middleware.bmd:146` (`auth_bearer`), `io/index.bmd:196` -> `190` (`pipe`), `circuitbreaker/index.bmd:79` -> `83` (`run_fallback`), `dataframe/index.bmd:318` -> `366` (`add_column`), `https/server.bmd:85` -> `80` (`create_server`)
- **Verified Root Cause**: User-defined functions evaluate to runtime type `"CLOSURE"` and native builtins evaluate to `"BUILTIN"`, so checks testing only `type(fn) == "FUNCTION"` rejected all user functions and native builtins.
- **Concrete Trigger / Reproduction**: Passing `fn(tok, ctx) { return tok == "ok"; }` to `middleware.auth_bearer` or a callback to `io.pipe(r, w, cb)`.
- **Fix Summary**: Updated all callable type checks across `stdlib/bmd_std` to accept `"CLOSURE" || "FUNCTION" || "BUILTIN"` (and `"STRUCT"` alongside `"HASH"` in `https/server.bmd`).
- **Status & Verification**: `[FIXED]` — `tests/regression_stdlib_audit_test.bmd` (`auth_bearer`, `io.pipe`, `circuitbreaker`, `dataframe`).

### `[STD-02]` HTTP/HTTPS UTF-8 `Content-Length` Hang, Missing Chunked Encoding & IPv6 URL Bugs
- **Severity**: CRITICAL
- **Category**: Stdlib / HTTP & HTTPS Networking
- **File Path**: `stdlib/bmd_std/http/server.bmd`, `http/parser.bmd`, `http/client.bmd`, `https/client.bmd`
- **Pre-fix -> Post-fix Lines & Symbol**: `http/server.bmd:15-204` (`handle_client_connection`), `http/parser.bmd:75-444` (`find_header_split`, `decode_chunked_with_status`, `parse_request`, `parse_response`), `http/client.bmd:13-342` (`parse_url`, `request`), `https/client.bmd:13-343` (`parse_url`, `request`)
- **Verified Root Cause**: `http/server.bmd`, `http/parser.bmd`, and `https/client.bmd` compared `Content-Length` against UTF-8 rune count (`len(str)`) instead of wire byte count (`len(bytes(str))`), causing 10-second hangs on multi-byte UTF-8 payloads; `Transfer-Encoding: chunked` was unimplemented; `parse_url` broke on IPv6 `[::1]:port` literals; header reads lacked size bounds and error paths risked socket leaks.
- **Concrete Trigger / Reproduction**: HTTP POST with UTF-8 `"Namaste ✦"` (`Content-Length: 11`, 9 runes), chunked HTTP/1.1 response, or `http_client.parse_url("http://[::1]:8080/api")`.
- **Fix Summary**: Switched `Content-Length` measurement/slicing to `bytes(...)`; implemented RFC 7230 `decode_chunked_with_status`; fixed IPv6 `[host]:port` parsing; enforced header (64 KB) and body (32 MB) limits; added `defer tcp_close(conn)`.
- **Status & Verification**: `[FIXED]` — `tests/regression_stdlib_audit_test.bmd` (UTF-8 HTTP roundtrip, chunked decoding, IPv6 URLs), `tests/36_pure_bmd_http_test.bmd`, `tests/38_pure_bmd_dns_https_test.bmd`.

### `[STD-03]` WebSocket Fragmentation Missing, `ws/server.bmd` Races & Dropped Early Messages
- **Severity**: CRITICAL
- **Category**: Stdlib & Object / WebSocket Engine
- **File Path**: `stdlib/bmd_std/ws/connection.bmd`, `ws/server.bmd`, `ws/frame.bmd`, `ws/client.bmd`, `ws/handshake.bmd`, `object/net.go`
- **Pre-fix -> Post-fix Lines & Symbol**: `ws/connection.bmd:9-215` (`WebSocket`), `ws/server.bmd:7-228` (`create_server`), `ws/frame.bmd:34-227` (`encode_frame`, `decode_frame`), `ws/client.bmd:16-216` (`parse_ws_url`, `connect`), `ws/handshake.bmd:52-235`, `object/net.go:547-940` (`WsConn`, `WsConnect`)
- **Verified Root Cause**: `ws/client.bmd` started the reader before `ws.on("message", ...)` registered, dropping early echo replies (Baseline `tests/37_pure_bmd_ws_test.bmd` failure); `ws/connection.bmd` lacked continuation frame (`FIN == 0` / `OP_CONT`) reassembly, binary `payload_bytes` preservation, and mutexes; `ws/server.bmd` had unsynchronized `clients` and corrupted leftover binary frame bytes via rune `slice()`; `object/net.go` `WsConn`/`WsConnect` lacked fragmentation, IPv6 `SplitHostPort`, `Sec-WebSocket-Accept` check, and header cap.
- **Concrete Trigger / Reproduction**: `tests/37_pure_bmd_ws_test.bmd` (`ws.connect(url, fn(c){ c.send("Aryabhata"); })`), fragmented WS messages, binary WS payloads (`[0xFF, 0x00]`), or `ws://[::1]:port/`.
- **Fix Summary**: Added `mu`/`write_mu` and `pending_messages` buffering in `ws/connection.bmd`; implemented RFC 6455 fragmentation in both `ws/connection.bmd` and `object/net.go`; guarded `clients` with `clients_mu` and sliced leftover bytes on `bytes(raw_req)`; validated `Sec-WebSocket-Accept`, 64-bit MSB, control frames, and SNI.
- **Status & Verification**: `[FIXED]` — `tests/37_pure_bmd_ws_test.bmd` (16/16 pass), `tests/regression_stdlib_audit_test.bmd`, `object.TestNetConcurrencyWsFragmentationAndIPv6`.

### `[STD-04]` DNS Resolver Missing TX-ID Check, `NS`/`PTR`/`MX`/Multi-TXT & Cache Locking
- **Severity**: HIGH
- **Category**: Stdlib / DNS
- **File Path**: `stdlib/bmd_std/dns/packet.bmd`, `stdlib/bmd_std/dns/resolver.bmd`
- **Pre-fix -> Post-fix Lines & Symbol**: `dns/packet.bmd:134-565` (`encode_qname`, `decode_qname`, `decode_response`, `encode_response`); `dns/resolver.bmd:12-180` (`CACHE`, `set_cache`, `resolve_records`)
- **Verified Root Cause**: `resolve_records` ignored DNS transaction IDs (`decoded["id"] != query_id`), accessed global `CACHE` without a mutex, and `set_cache` omitted `"full_records"` (breaking `resolve_records` cache hits); `dns/packet.bmd` allowed labels > 63 bytes and compression pointer loops, and lacked `NS`/`PTR`/`MX`/multi-chunk `TXT` decoding.
- **Concrete Trigger / Reproduction**: Spoofed UDP DNS reply with mismatched TX-ID, `0xC0 0x00` pointer loop packet, `dns.set_cache(...)` followed by `dns.resolve_records(...)`, or decoding `MX`/`NS`/`PTR`/multi-chunk `TXT`.
- **Fix Summary**: Added `cache_mu = mutex()`, `"full_records"` population in `set_cache`, TX-ID + `qr == 1` validation in `resolve_records`, strict label/pointer-loop validation in `dns/packet.bmd`, and full `NS`/`PTR`/`MX`/multi-chunk `TXT` codec support.
- **Status & Verification**: `[FIXED]` — `tests/regression_stdlib_audit_test.bmd`, `tests/38_pure_bmd_dns_https_test.bmd` (12/12 pass).

### `[STD-05]` `std/math` Missing `Tensor.div`, `Decimal` Rounding/Precision, `root_brent` & `sparse` Bugs
- **Severity**: HIGH
- **Category**: Stdlib / Scientific Math
- **File Path**: `stdlib/bmd_std/math/tensor.bmd`, `decimal.bmd`, `opt.bmd`, `sparse.bmd`, `calculus.bmd`, `decomp.bmd`
- **Pre-fix -> Post-fix Lines & Symbol**: `tensor.bmd:112-167, 484-515` (`Tensor.div`, `add`/`sub`/`mul`), `decimal.bmd:64-182` (`div`, `round`), `opt.bmd:162-274` (`root_brent`), `sparse.bmd:118-215` (`csr_from_dense`, `csr_add`), `calculus.bmd:4-180`, `decomp.bmd:84-471`
- **Verified Root Cause**: `Tensor` lacked `.div()` and shape checks; `Decimal` omitted `ROUND_HALF_EVEN`, lost precision on `div` with `shift < 0`, and misrounded `-0.5`; `opt.root_brent` lacked `abs()` bounds, `|fc| < |fb|` swap, used signed `p/q` (`d = p / q` instead of `abs_p / q` when `p < 0`), and omitted machine-epsilon `tol1`; `sparse.csr_from_dense` dropped `<= 1e-12` non-zeros and `csr_add` materialized full dense arrays; `calculus`/`decomp` lacked `h == 0`/singular/empty guards.
- **Concrete Trigger / Reproduction**: `tensor.broadcast_div(a, b)`, `decimal("2.5").round(0, ROUND_HALF_EVEN)`, `decimal("-0.5").round(0, ROUND_HALF_UP)`, `opt.root_brent` on `[1, 4]` for `x^3 - 2x - 5` or asymmetric `p < 0` brackets, `csr_from_dense([[1e-13]])`, `decomp.solve_linear_system` on singular matrix.
- **Fix Summary**: Implemented `Tensor.div` + shape guards; rewrote `Decimal.div`/`round` with exact integer remainders and `ROUND_HALF_EVEN`; corrected textbook Brent (`zbrent`) criteria (`d = abs_p / q`, machine-epsilon `tol1`); made `csr_from_dense` exact and `csr_add` O(nnz) sparse; added singular/empty/zero-step guards in `calculus` and `decomp`.
- **Status & Verification**: `[FIXED]` — `tests/regression_stdlib_audit_test.bmd`, `tests/17_week3_math_engine_test.bmd` (14/14 pass).

### `[STD-06]` `std/ml/autograd.bmd` Crashes on Width-1 Hidden Layer & `pow_val` Backward
- **Severity**: HIGH
- **Category**: Stdlib / Machine Learning
- **File Path**: `stdlib/bmd_std/ml/autograd.bmd`
- **Pre-fix -> Post-fix Lines & Symbol**: `5-296` -> `8-325` (`get_next_val_id`, `pow_val`, `Neuron`, `Layer.call`, `MLP.call`)
- **Verified Root Cause**: `Layer.call` unwrapped single-neuron output `[v]` into a scalar `Value` node, causing the subsequent layer's `Neuron.call` to index/take `len()` of a scalar `HASH` on architectures with a width-1 hidden layer (`[1, 2]`). Meanwhile, `new_mlp(2, [3, 1])` tests expect final 1-output MLPs to return a scalar `Value`. `pow_val` `_backward` also failed on `0.0` base with negative exponent, and `val_id_counter` lacked a mutex.
- **Concrete Trigger / Reproduction**: `ml.new_mlp(2, [1, 2]).call([0.5, -0.3])` or `ml.val(0.0).pow_val(0.0).backward()`.
- **Fix Summary**: Kept `Layer.call` always returning `ARRAY` (`outs`); moved `if len(curr) == 1 { return curr[0]; }` strictly to the final return of `MLP.call` (preserving `[3, 1]` scalar output tests); added defensive array wrapping in `Neuron.call`, 0-base guard in `pow_val`, and `mutex()` on `val_id_counter` / `ml_rng_seed`.
- **Status & Verification**: `[FIXED]` — `tests/regression_stdlib_audit_test.bmd` (`[1, 2]` & `[1, 1]`), `tests/13_day12_tensor_ml_test.bmd` (12/12 pass), `tests/16_deep_qa_security_audit_test.bmd` (24/24 pass).

### `[STD-07]` `std/tui/input.bmd` `secret()` Burns 100% CPU, Ignores Spaces & Ctrl+C
- **Severity**: HIGH
- **Category**: Stdlib & VM / Terminal UI
- **File Path**: `stdlib/bmd_std/tui/input.bmd`, `vm/builtins_term.go`
- **Pre-fix -> Post-fix Lines & Symbol**: `tui/input.bmd:9-98` -> `9-105` (`ask`, `confirm`, `secret`, `choose`); `vm/builtins_term.go:33-130` (`StartTermReader`)
- **Verified Root Cause**: `secret()` called `terminal.read_key()` (0ms non-blocking poll) in a tight `while true` loop burning 100% CPU, missed `"space"` and `"ctrl_c"` key names emitted by `vm/builtins_term.go`, and lacked `defer terminal.raw_mode(false)`; `StartTermReader` spun in a 10ms infinite loop on `io.EOF`.
- **Concrete Trigger / Reproduction**: Calling `input.secret("Password")` and idling, typing spaces, pressing Ctrl+C, or running with stdin at EOF.
- **Fix Summary**: Added `defer terminal.raw_mode(false);`, changed to `terminal.read_key(50)`, handled `"space"` and `"ctrl_c"`/`"ctrl_d"`, guarded `null` EOF across `ask`/`confirm`/`choose`, and exited `StartTermReader` cleanly on `io.EOF` / non-transient errors.
- **Status & Verification**: `[FIXED]` — `vm.TestAuditSTD07_TermReaderExitsOnEOF` (`vm/builtins_audit_test.go`), `tests/10_tui_cli_stdlib_test.bmd` (29/29 pass).

### `[STD-08]` `std/datetime` Format Corrupts Words Containing `a`/`A`/`Z` & 4-Digit Year Padding
- **Severity**: MEDIUM
- **Category**: Stdlib & VM / Datetime
- **File Path**: `vm/builtins_datetime.go`, `stdlib/bmd_std/datetime/index.bmd`, `vm/datetime_test.go`
- **Pre-fix -> Post-fix Lines & Symbol**: `vm/builtins_datetime.go:12-31` -> `40-150` (`convertToLayout`); `stdlib/bmd_std/datetime/index.bmd:58-143` (`duration`, `from_ms`, `new`, `pad4`)
- **Verified Root Cause**: `convertToLayout` used `strings.NewReplacer`, corrupting English words containing `a`, `A`, or `Z` (e.g. `"at"` -> `"pmt"`, `"Zone"` -> `"Z07:00one"`); `std/datetime` `duration`/`from_ms` used integer division truncating fractional seconds/days, and `new()` didn't 4-digit pad years `< 1000`.
- **Concrete Trigger / Reproduction**: `datetime_format(ms, "YYYY-MM-DD at HH:mm A")`, `datetime.duration(1500)`, or `datetime.new(476, 9, 4)`.
- **Fix Summary**: Replaced `strings.NewReplacer` with a longest-token layout scanner respecting `'...'` escaped literals and alphabetic word boundaries; fixed float divisors and added `pad4(year)` in `datetime/index.bmd`; updated `vm/datetime_test.go` type assertion for float durations.
- **Status & Verification**: `[FIXED]` — `vm.TestAuditSTD08_DatetimeLayoutScannerAndYearPadding`, `vm.TestDatetimeStdModule`, `tests/regression_stdlib_audit_test.bmd`.

### `[STD-09]` ANSI SQL Engine (`vm/builtins_sql.go`) Panic, JOIN, Literal/Col & NULL Bugs
- **Severity**: HIGH
- **Category**: VM Builtins / Embedded SQL Engine
- **File Path**: `vm/builtins_sql.go`
- **Pre-fix -> Post-fix Lines & Symbol**: `51-1019` -> `60-1175` (`ParseSQL`, `unquoteSQLString`, `ExecuteSQL`, `compareSQLValues`, `evalSQLExpr`, `ConvertBramandTables`)
- **Verified Root Cause**: `unquoteSQLString("'")` panicked on `s[1:len(s)-1]`; negative `LIMIT`/`OFFSET` caused slice panics and standalone `OFFSET` without `LIMIT` was mishandled (plus `OFFSET` failed to terminate `WHERE`/`GROUP BY`/`HAVING`/`ORDER BY` loops); `JOIN ON` ignored `join.Comparison` and only checked equality; `evalSQLExpr` resolved quoted string literals (`'role'`) as column names; `NULL` compared equal to `NULL` and finite numbers falsely compared equal to `'NaN'` strings in `compareSQLValues`; `ConvertBramandTables` read `Hash.Pairs` and `Array.Elements` unlocked.
- **Concrete Trigger / Reproduction**: `sql_query` with unclosed quote, `LIMIT -1`, `SELECT * FROM t WHERE x > 1 OFFSET 1`, `JOIN ... ON a.v > b.v`, `WHERE name = 'role'`, `WHERE col = NULL`, `WHERE num = 'NaN'`, or concurrent table sharing.
- **Fix Summary**: Guarded `len(s) >= 2` in `unquoteSQLString`; rejected negative `LIMIT`/`OFFSET`, handled standalone `OFFSET`, and broke on `OFFSET` across `WHERE`/`GROUP BY`/`HAVING`/`ORDER BY` loops; evaluated `join.Comparison` via `evalSQLComparison`; added `SQLExpr.RightIsQuoted`; enforced SQL three-valued `NULL` comparison semantics and rejected finite vs `'NaN'` equality in `compareSQLValues`; locked `Hash`/`Array` in `ConvertBramandTables`.
- **Status & Verification**: `[FIXED]` — `vm.TestAuditSTD09_SQLEdgeCases`, `vm.TestAuditSTD09_SQLOffsetClauseAndNaNComparison` (`vm/builtins_audit_test.go`), `tests/30_week5_sql_dataframe_test.bmd` (8/8 pass).

### `[STD-10]` `MsgPack`, `struct_unpack`, `Bench`, `Fuzz`, `TaskGroup`, `DocDB` & `Hash` Dunder Bugs
- **Severity**: HIGH
- **Category**: Object, VM Builtins & Stdlib / Reliability & Codecs
- **File Path**: `object/object.go`, `object/tuple.go`, `vm/builtins_binary.go`, `vm/builtins_bench.go`, `vm/builtins_fuzz.go`, `vm/builtins_taskgroup.go`, `stdlib/bmd_std/db/doc.bmd`
- **Pre-fix -> Post-fix Lines & Symbol**: `object/object.go:283-392` -> `346-480` (`Hash.Inspect`, `Hash.HashKey`, `hashKeyDepth`); `object/tuple.go:37-65` (`Tuple.HashKey`, `hashKeyDepth`); `vm/builtins_binary.go:243-1630`; `vm/builtins_bench.go:89-160`; `vm/builtins_fuzz.go:67-195`; `vm/builtins_taskgroup.go:17-180`; `stdlib/bmd_std/db/doc.bmd:75-415`
- **Verified Root Cause**: `Hash.Inspect` lacked ancestor cycle tracking and `Hash.HashKey` only handled `*Integer` `__hash__` and lacked cross-container cycle tracking through `*object.Tuple`; `struct_unpack` ignored `binary.Read` errors; `encodeMsgPack` truncated >255B fallback strings and `decodeMsgPack` lacked `0xca`/`0xdd`/`0xdf`/bounds guards; `bench` ignored custom timer calls; `fuzz` read options/corpus unlocked; `task_group.spawn` shared variadic `args` backing slice across goroutines; `db/doc.bmd` crashed on `update(null)` and collided `id_counter` after `remove()` + reload.
- **Concrete Trigger / Reproduction**: Cyclic hash `h["self"] = h`, indirect `__hash__` cycle `h["__hash__"] = (h,)` via `*Tuple`, >255B MsgPack encode, short `struct_unpack`, `db.update(f, null)`, `remove` + `load` + `insert` in `doc.bmd`.
- **Fix Summary**: Added cycle-tracking `visited` map and depth-16 `hashKeyDepth` across `Hash.HashKey` and `Tuple.HashKey` alongside safe `__str__`/`__hash__` dunders; hardened `struct_unpack` and `MsgPack`; synchronized `benchmarkTimerState` and `fuzz` options; copied `task_group` `callArgs`; fixed `doc.bmd` null guard, `compute_next_id_counter`, `.bak` persistence, and mutexes. (Additional `[STD-10]` items are detailed in Sections B.4 and B.5.)
- **Status & Verification**: `[FIXED]` — `object.TestHashInspectHashKeyDundersAndCycles`, `vm.TestAuditSTD10_VM01_VM04_Builtins`, `tests/regression_stdlib_audit_test.bmd`.

### `[PKG-01]` `bmd get` Misses Transitive Dependencies on Fresh Install
- **Severity**: HIGH
- **Category**: Package Manager / Dependency Resolution
- **File Path**: `pkg/dependency.go`
- **Pre-fix -> Post-fix Lines & Symbol**: `43-234` -> `41-310` (`Get`, `validateDepNameAndVer`)
- **Verified Root Cause**: `Get()` scanned transitive `bmdpkg.json` files only before downloading missing direct dependencies, so freshly installed packages' transitive dependencies were never discovered or installed. Relative dependencies also lacked `fromDir` tracking and traversal guards.
- **Concrete Trigger / Reproduction**: Running `bmd get` in a clean environment for `app -> pkg_a -> pkg_b -> pkg_c`.
- **Fix Summary**: Implemented an iterative wave/fixed-point discovery loop in `Get` inspecting `bmdpkg.json` of every newly installed or cached package, with `inspectedDirs`/`visitedEdges` cycle termination, diamond conflict re-evaluation, `fromDir` propagation, and `..` traversal rejection.
- **Status & Verification**: `[FIXED]` — `pkg.TestPkg01_FreshTransitiveDependenciesAndCycleDetection` (`pkg/pkg_audit_test.go`).

### `[PKG-02]` `bmd cache prune` Fails on GitHub Users/Repos With Underscores
- **Severity**: MEDIUM
- **Category**: Package Manager / Cache Management
- **File Path**: `pkg/cache.go`
- **Pre-fix -> Post-fix Lines & Symbol**: `119-153` -> `88-165` (`CachePrune`)
- **Verified Root Cause**: `CachePrune` stripped `github.com_` and split the filename on `_` (`parts[0]`, `parts[1]`, `parts[2]`), corrupting any GitHub owner, repository, or version containing `_` (such as `my_org_name/my_awesome_repo@1.2.3_rc1`).
- **Concrete Trigger / Reproduction**: Installing `github.com/my_org_name/my_awesome_repo@1.2.3_rc1` and running `bmd cache prune`.
- **Fix Summary**: Built a canonical stem-to-package index from actual `registry/` subdirectories and `integrity.db` records, matching tarball stems against that canonical index rather than splitting on `_`.
- **Status & Verification**: `[FIXED]` — `pkg.TestPkg02_CachePruneWithUnderscores` (`pkg/pkg_audit_test.go`).

### `[PKG-03]` `FileLock` Stale-Lock TOCTOU Race & Windows Build Breakage
- **Severity**: HIGH
- **Category**: Package Manager / Cross-Platform Locking
- **File Path**: `pkg/lock.go`, `pkg/lock_unix.go`, `pkg/lock_windows.go`
- **Pre-fix -> Post-fix Lines & Symbol**: `pkg/lock.go:11, 44-229` -> `pkg/lock.go:53-240`, `pkg/lock_unix.go:11`, `pkg/lock_windows.go:12` (`AcquireFileLock`, `tryRecoverStaleLock`, `Release`, `isProcessAlive`)
- **Verified Root Cause**: `AcquireFileLock` checked `isLockStale` and called `os.Remove` without mutual exclusion, allowing Worker B to delete Worker A's newly acquired lock; double `Release()` drained `pl.ch` twice; `pkg/lock.go` imported Unix `syscall.Signal(0)` unconditionally, breaking `GOOS=windows` builds.
- **Concrete Trigger / Reproduction**: Concurrent workers recovering a stale lock file, double-calling `Release()`, or running `GOOS=windows GOARCH=amd64 go build ./...`.
- **Fix Summary**: Coordinated stale-lock recovery through an exclusive `O_CREATE|O_EXCL` `.recover` lock file; added idempotent `released` + `os.SameFile` ownership check in `Release()`; split `isProcessAlive` into `lock_unix.go` (`!windows`) and `lock_windows.go` (`windows`).
- **Status & Verification**: `[FIXED]` — `pkg.TestPkg03_FileLockStaleRaceAndDoubleRelease` (`pkg/pkg_audit_test.go`), `GOOS=windows GOARCH=amd64 go build ./...`.

### `[PKG-04]` `bramand build` Breaks Nested Relative Imports & Skips Root Manifest Deps
- **Severity**: HIGH
- **Category**: CLI & Bundler / Standalone Builds
- **File Path**: `main.go`, `pkg/bundle.go`, `pkg/archive.go`, `pkg/redundancy.go`, `pkg/manifest.go`, `pkg/resolver.go`, `pkg/installer.go`
- **Pre-fix -> Post-fix Lines & Symbol**: `main.go:235-389` -> `40-440` (`checkEmbeddedStandalone`, `handleBuildCommand`, `collectBundleDependencies`); `pkg/bundle.go:100-394` -> `88-405` (`BuildBundle`, `ResolveBundleModule`, `ReadActiveBundleFile`)
- **Verified Root Cause**: `handleBuildCommand` ignored dependencies declared in root `bmdpkg.json` and cast `oldPayloadLen` (`uint64`) to `int` without bounds checking; `BuildBundle` flattened package keys to `importPath` instead of `VirtualPath` (`normImport/relEntry`), breaking nested relative imports (`./helper.bmd`, `../common/util.bmd`) inside external packages with subdirectory entrypoints.
- **Concrete Trigger / Reproduction**: Building a standalone executable for an app whose root `bmdpkg.json` depends on a package with `src/entry.bmd` importing `./helper.bmd`.
- **Fix Summary**: Added `collectBundleDependencies` for direct + transitive root manifest deps; preserved `VirtualPath` in `BuildBundle` and `ResolveBundleModule`; validated `uint64` payload lengths before `int` casts; hardened archive extraction, bundle traversal checks, and `VerifyZeroRedundancy`.
- **Status & Verification**: `[FIXED]` — `pkg.TestPkg04_BundleNestedRelativeImportsInExternalPackage` (`pkg/pkg_audit_test.go`), `pkg.TestStandaloneBinaryBuildAndRun` (`pkg/bundle_test.go`).

---

## Section B: Granular Audit Bugs Across Core Packages & Standard Library

### B.1 Frontend (`token/`, `lexer/`, `ast/`, `parser/`, `code/`, `formatter/`, `diagnostics/`)

1. **`[FE-01]` O(N) Linear Scan in `token.IsKeyword`**
   - **Severity**: LOW | **File**: `token/token.go` (`159-166` -> `167-180`) | **Symbol**: `IsKeyword`, `keywordTypes`
   - **Root Cause**: `IsKeyword` iterated over the full `keywords` map on every invocation during parser dot/identifier/optional-chain checks.
   - **Trigger**: Calling `token.IsKeyword(tok)` in parser lookahead loops.
   - **Fix Summary**: Added precomputed `keywordTypes map[TokenType]bool` initialized at startup for O(1) lookup.
   - **Status**: `[FIXED]` — `token.TestIsKeywordAndLookupIdent` (`token/token_test.go`).

2. **`[FE-02]` Empty Radix Prefixes `0x`/`0b`/`0o` Emit Valid `token.INT`**
   - **Severity**: HIGH | **File**: `lexer/lexer.go` (`334-358` -> `344-370`) | **Symbol**: `Lexer.readNumber`, `Lexer.NextToken`
   - **Root Cause**: `readNumber()` consumed `0x`, `0b`, or `0o` and returned `token.INT` even when zero valid digits followed the prefix.
   - **Trigger**: Lexing `let a = 0x;`, `0X`, `0b`, `0B`, `0o`, `0O`.
   - **Fix Summary**: Counted consumed digits in radix loops and returned `ok = false` when `digits == 0`, causing `NextToken` to emit `token.ILLEGAL`.
   - **Status**: `[FIXED]` — `lexer.TestLexerAuditEdgeCases/EmptyRadixPrefixesEmitIllegal`.

3. **`[FE-03]` `readString` Drops Line/Col Tracking on Escaped Newline & Loops on Trailing `\`**
   - **Severity**: MEDIUM | **File**: `lexer/lexer.go` (`416-493` -> `429-505`) | **Symbol**: `Lexer.readString`
   - **Root Cause**: Inside `readString()`, `\` before `\n` or EOF (`0`) consumed the char without updating `l.line`/`l.col` on `\n` or returning `false` on EOF.
   - **Trigger**: `"hello\\\nworld"` followed by subsequent tokens, or unterminated `"abc\`.
   - **Fix Summary**: Added immediate `l.ch == 0` EOF termination and `l.line++; l.col = 0` on `\n` after `\`.
   - **Status**: `[FIXED]` — `lexer.TestLexerAuditEdgeCases/BackslashNewlineLineColTrackingInStrings`.

4. **`[FE-04]` `readFormatString` Misses Line/Col Update on Backslash-Newline**
   - **Severity**: MEDIUM | **File**: `lexer/lexer.go` (`521-530` -> `537-560`) | **Symbol**: `Lexer.readFormatString`
   - **Root Cause**: `readFormatString` called `l.readChar()` after `\` without incrementing `l.line` or resetting `l.col = 0` when `l.ch == '\n'`.
   - **Trigger**: Multi-line format or backtick string with `\` immediately before `\n`.
   - **Fix Summary**: Added `if l.ch == '\n' { l.line++; l.col = 0 }` tracking after escape `\` in `readFormatString`.
   - **Status**: `[FIXED]` — `lexer.TestLexerAuditEdgeCases/BackslashNewlineLineColTrackingInStrings`.

5. **`[FE-05]` `readFormatString` Breaks on Single Quotes & Nested Backtick / `f"..."` Strings**
   - **Severity**: HIGH | **File**: `lexer/lexer.go` (`541-557` -> `561-615`) | **Symbol**: `Lexer.readFormatString`
   - **Root Cause**: Inside `{...}`, `readFormatString` treated unsupported `'` as a string delimiter (swallowing `}`) and failed to recurse into nested `` `...` `` or `f"..."` literals.
   - **Trigger**: `` f"outer {`inner ${"q"}`} end" `` or `f"ok {'}'}"`.
   - **Fix Summary**: Removed `'` string mode inside `{...}` and added recursive `readFormatString` scanning for nested `f"..."`/`F"..."` and `` `...` `` interpolations.
   - **Status**: `[FIXED]` — `lexer.TestLexerAuditEdgeCases/NestedFormatAndBacktickStrings`.

6. **`[FE-06]` Unterminated `/*` Block Comments Report EOF Line/Col Instead of Opening Position**
   - **Severity**: MEDIUM | **File**: `lexer/lexer.go` (`55-66, 297-317` -> `57-75, 287-325`) | **Symbol**: `Lexer.skipWhitespaceAndComments`, `Lexer.NextToken`
   - **Root Cause**: Unterminated `/*` block comments reported `l.line` and `l.col` at EOF (often `Col: 0`) rather than the opening `/*` coordinates.
   - **Trigger**: `"let x = 1;\n  /* unclosed\n  line 3\n"`.
   - **Fix Summary**: Recorded `unterminatedCommentLine` and `unterminatedCommentCol` when `/*` starts and emitted them with `token.ILLEGAL`.
   - **Status**: `[FIXED]` — `lexer.TestLexerAuditEdgeCases/UnterminatedBlockCommentLineCol`.

7. **`[FE-07]` Postfix `?` Always Uses Low `CONDITIONAL` Precedence**
   - **Severity**: HIGH | **File**: `parser/parser.go` (`37-40, 391-396` -> `37-42, 425-440`) | **Symbol**: `Parser.peekPrecedence`, `Parser.isTernaryQuestionAhead`
   - **Root Cause**: `token.QUESTION` unconditionally returned `CONDITIONAL` precedence (4), causing `1 + foo()?` to parse as `(1 + foo())?` and `!bar()?` as `(!bar())?`.
   - **Trigger**: `let s = 1 + foo()?;` or `let n = !bar()?;`.
   - **Fix Summary**: Returned `CONDITIONAL` for `token.QUESTION` only when `isTernaryQuestionAhead()` is true and `INDEX` (postfix) precedence otherwise.
   - **Status**: `[FIXED]` — `parser.TestParserAuditFixes/PARS02_PostfixTryInsideTernaryAndPrecedence`.

8. **`[FE-08]` `parseExpression` Dereferences `nil` Prefix/Infix Results on Syntax Errors**
   - **Severity**: HIGH | **File**: `parser/parser.go` (`355-378` -> `360-420`) | **Symbol**: `Parser.parseExpression`
   - **Root Cause**: `parseExpression()` did not check `nil` returns from `prefix()` or `infix(leftExp)`, forwarding `nil` AST nodes into subsequent infix handlers.
   - **Trigger**: Malformed expressions like `let x = +;`, `(1 + ) + 2`, or `if { }`.
   - **Fix Summary**: Added `nil` checks after `prefix()` and `infix(leftExp)` in `parseExpression` and across prefix/infix handlers.
   - **Status**: `[FIXED]` — `parser.TestParserAuditFixes/PARS04_RejectKeywordVarsBadParamsDestructuringAndTrailingCommas`.

9. **`[FE-09]` `parseFunctionParameters` Accepts Keywords/Numbers & Trailing Commas**
   - **Severity**: HIGH | **File**: `parser/parser.go` (`828-858` -> `881-965`) | **Symbol**: `Parser.parseFunctionParameters`
   - **Root Cause**: `parseFunctionParameters` blindly consumed the next token as a parameter identifier without validating `token.IDENT` (or destructuring patterns) and consumed `)` on trailing commas.
   - **Trigger**: `fn f(if) {}`, `fn f(123) {}`, `fn f(a,) {}`.
   - **Fix Summary**: Required `token.IDENT` (with contextual soft-keyword `yield` for engine generator tests) or pattern start, rejected trailing commas before `)` without consuming `)`, and returned `ok bool`.
   - **Status**: `[FIXED]` — `parser.TestParserAuditFixes/PARS04_RejectKeywordVarsBadParamsDestructuringAndTrailingCommas`.

10. **`[FE-10]` `parseExpressionList` Consumes Closing Delimiter on Trailing Comma**
    - **Severity**: MEDIUM | **File**: `parser/parser.go` (`874-896` -> `989-1045`) | **Symbol**: `Parser.parseExpressionList`
    - **Root Cause**: After `,`, `parseExpressionList` called `parseExpression(LOWEST)` when `peekToken` was `)` or `]`, emitting confusing errors and misaligning parser tokens.
    - **Trigger**: `foo(1,)` or `[1, 2,]`.
    - **Fix Summary**: Checked `p.peekTokenIs(end)` after `,`, emitted a syntax error without consuming `end`, and returned `nil`.
    - **Status**: `[FIXED]` — `parser.TestParserAuditFixes/PARS04_RejectKeywordVarsBadParamsDestructuringAndTrailingCommas`.

11. **`[FE-11]` Destructuring Pattern Parsers Silently Skip Invalid Tokens & Unclosed Delimiters**
    - **Severity**: MEDIUM | **File**: `parser/parser.go` (`659-776` -> `703-880`) | **Symbol**: `parseArrayPattern`, `parseTuplePattern`, `parseHashPattern`
    - **Root Cause**: Invalid pattern tokens (numbers, keywords), missing commas, and EOF before closing bracket/brace were silently skipped without syntax errors.
    - **Trigger**: `let [123] = arr;`, `let [a b] = arr;`, `let [if] = arr;`, `let [a, b`, `let {123} = obj;`.
    - **Fix Summary**: Emitted explicit syntax errors on non-IDENT/non-ellipsis tokens, missing commas, and unclosed patterns at EOF.
    - **Status**: `[FIXED]` — `parser.TestParserAuditFixes/PARS04_RejectKeywordVarsBadParamsDestructuringAndTrailingCommas`.

12. **`[FE-12]` `parseIfExpression` Captures Wrong `else if` Token & Ignores Nil Expressions**
    - **Severity**: MEDIUM | **File**: `parser/parser.go` (`554-570` -> `576-625`) | **Symbol**: `Parser.parseIfExpression`
    - **Root Cause**: `else if` read `p.curToken` after `parseIfExpression()` (pointing to `}`) instead of the `if` token and did not guard `Condition == nil` or `elseIf == nil`.
    - **Trigger**: `if a { 1 } else if b { 2 }` and malformed `else if` blocks.
    - **Fix Summary**: Saved `elseIfToken := p.curToken` before recursion and guarded `Condition == nil` and `elseIf == nil`.
    - **Status**: `[FIXED]` — `parser.TestParserAuditFixes/PARS01_ParenConditionsWithTrailingOps`.

13. **`[FE-13]` `parseMatchExpression` Appends `nil` Subject, Case Values & Guards**
    - **Severity**: MEDIUM | **File**: `parser/parser.go` (`242-320` -> `242-345`) | **Symbol**: `Parser.parseMatchExpression`
    - **Root Cause**: Malformed `Subject`, `case` patterns, or `if` guard expressions produced `nil` elements inside `MatchExpression` AST slices.
    - **Trigger**: `match { }`, `match x { case => { 1 } }`, `match x { case 1 if => { 1 } }`.
    - **Fix Summary**: Added nil guards for `Subject`, clause values, and `Guard`, aborting cleanly with syntax errors.
    - **Status**: `[FIXED]` — `parser.TestParserAuditFixes/PARS04_RejectKeywordVarsBadParamsDestructuringAndTrailingCommas`.

14. **`[FE-14]` `parseInterpolatedStringLiteral` Ignores Trailing Tokens, Line Offsets & Nested Backticks**
    - **Severity**: HIGH | **File**: `parser/parser.go` (`1151-1316` -> `1386-1565`) | **Symbol**: `Parser.parseInterpolatedStringLiteral`
    - **Root Cause**: Sub-parser inside `{...}` discarded trailing tokens (e.g., `f"bad {1 2}"`), reported line 1/col 1 instead of enclosing line/col, treated `'` as a quote, and miscounted braces on nested `` `...` `` / `f"..."`.
    - **Trigger**: `f"bad {1 2}"`, multi-line `f"line1\nline2 {1 2}"`, `` f"a {`b ${x}`}" ``.
    - **Fix Summary**: Added recursive quote/brace scanner across `"..."`/`f"..."`/`` `...` ``, line/col offset translation, and trailing-token `!subParser.peekTokenIs(token.EOF)` validation.
    - **Status**: `[FIXED]` — `parser.TestParserAuditFixes/InterpolatedNestedBackticksAndLineOffset`.

15. **`[FE-15]` `parseStructStatement` Accepts Anonymous Methods & Ignores Failed Method Parses**
    - **Severity**: MEDIUM | **File**: `parser/statements.go` (`357-366` -> `384-435`) | **Symbol**: `Parser.parseStructStatement`
    - **Root Cause**: `struct S { fn() {} }` appended an anonymous method (`fnLit.Name == ""`) into `stmt.Methods`, and failed `parseFunctionLiteral()` returns were silently dropped.
    - **Trigger**: `struct S { fn() {} }`.
    - **Fix Summary**: Rejected empty `fnLit.Name` with a syntax error and returned `nil` if `parseFunctionLiteral()` fails.
    - **Status**: `[FIXED]` — `parser.TestParserAuditFixes/PARS04_RejectKeywordVarsBadParamsDestructuringAndTrailingCommas`.

16. **`[FE-16]` Typed-Nil Return in `parseStatement` & Missing Nil Expression Guards in Statements**
    - **Severity**: HIGH | **File**: `parser/statements.go` (`9-533` -> `9-560`) | **Symbol**: `parseStatement`, `parseReassignStatement`, `parseReturnStatement`, `parseExpressionStatement`, `parseForInStatement`, `parseEnumStatement`, `parseThrowStatement`, `parseDeferStatement`
    - **Root Cause**: `parseStatement()` returned typed-nil concrete pointers (e.g. `(*ast.LetStatement)(nil)`) as non-nil `ast.Statement` interface values, panicking `Program.String()`, and statement parsers omitted nil expression guards.
    - **Trigger**: `let if = 1;` followed by `program.String()`.
    - **Fix Summary**: Returned untyped `nil` when concrete statement parsers return `nil` and added nil expression checks across all statement parsers.
    - **Status**: `[FIXED]` — `parser.TestParserAuditFixes/PARS04_RejectKeywordVarsBadParamsDestructuringAndTrailingCommas`.

17. **`[FE-17]` `ast` `String()` Methods Panic on `nil` Receivers & `nil` Child Nodes**
    - **Severity**: HIGH | **File**: `ast/ast.go` (`37-1350`) | **Symbol**: `(*Program).String`, `(*LetStatement).String`, `(*InfixExpression).String`, and all AST `String()` methods
    - **Root Cause**: `ast` `String()` methods dereferenced nil receivers or nil child pointers (`Left`, `Right`, `Value`, `Name`, `Condition`).
    - **Trigger**: Calling `.String()` on partially constructed or nil AST nodes.
    - **Fix Summary**: Added nil-receiver and nil-child guards across every `String()` implementation in `ast/ast.go`.
    - **Status**: `[FIXED]` — `ast.TestASTStringNilSafety` (`ast/ast_test.go`).

18. **`[FE-18]` `StructStatement.String()` Omits `Embeds` & `FunctionLiteral.String()` Omits `async`**
    - **Severity**: LOW | **File**: `ast/ast.go` (`333-360, 649-675`) | **Symbol**: `StructStatement.String`, `FunctionLiteral.String`
    - **Root Cause**: `StructStatement.String()` skipped embedded struct names (`embed Base;`) and `FunctionLiteral.String()` omitted the `async` prefix when `fl.IsAsync == true`.
    - **Trigger**: Formatting/printing AST for `struct Child { embed Base; }` or `async fn f() {}`.
    - **Fix Summary**: Emitted `embed <name>;` lines in `StructStatement.String()` and `async ` prefix in `FunctionLiteral.String()`.
    - **Status**: `[FIXED]` — `ast.TestASTStringCompleteness` (`ast/ast_test.go`).

19. **`[FE-19]` `MatchExpression`, `InterpolatedStringLiteral` & `IfExpression` `String()` Inaccuracies**
    - **Severity**: LOW | **File**: `ast/ast.go` (`618-635, 928-965, 1320-1340`) | **Symbol**: `IfExpression.String`, `MatchExpression.String`, `InterpolatedStringLiteral.String`
    - **Root Cause**: `IfExpression.String()` lacked a space after `if`; `MatchExpression.String()` hardcoded `"case ... => "` losing clause values/guards; `InterpolatedStringLiteral.String()` omitted `{...}` around embedded expressions.
    - **Trigger**: Calling `.String()` on `if`/`match`/`f"..."` AST nodes.
    - **Fix Summary**: Fixed `if ` spacing, rendered `MatchExpression` clause values/guards/default, and wrapped interpolated expressions in `{...}`.
    - **Status**: `[FIXED]` — `ast.TestASTStringCompleteness` (`ast/ast_test.go`).

20. **`[FE-20]` `code.Make` Operand Overflow & `code.ReadOperands` Nil/Truncation/Overflow Panics**
    - **Severity**: HIGH | **File**: `code/code.go` (`106-245` -> `112-275`) | **Symbol**: `OpDefLocal`, `OpCallSpread`, `Make`, `ReadOperands`
    - **Root Cause**: `Make` panicked on excess operands and silently truncated negative/overflowing operand widths; `ReadOperands` panicked on `nil` `Definition`, fabricated zeroes on truncated bytecode, and risked `uint64`->`int` overflow.
    - **Trigger**: `Make(OpAdd, 1, 2)`, `Make(OpCall, 256)`, `Make(OpCall, -1)`, `ReadOperands(nil, ...)`, or truncated `OpClosure`.
    - **Fix Summary**: Enforced operand count and width bounds in `Make` and added nil/truncation/overflow guards in `ReadOperands`, alongside defining `OpDefLocal` and `OpCallSpread`.
    - **Status**: `[FIXED]` — `code.TestOpDefLocalAndOpCallSpread`, `code.TestMakeAndReadOperandsBoundsSafety` (`code/code_test.go`).

21. **`[FE-21]` `formatter.Format` Corrupts Multi-Line String & `f"..."` / Backtick Interiors**
    - **Severity**: HIGH | **File**: `formatter/formatter.go` (`22-165` -> `249-360`) | **Symbol**: `Format`, `countNetOpen`
    - **Root Cause**: Line-by-line formatting trimmed whitespace, changed indentation, collapsed blank lines, and inserted operator spacing inside multi-line string literals.
    - **Trigger**: Multi-line `"line 1\n  keep indent\n\n  let a=1+2"` or multi-line `f"hi\n{1+2}\nend"`.
    - **Fix Summary**: Tracked `multilineStrState` across lines in `Format` to preserve multi-line string interiors verbatim while formatting surrounding code cleanly.
    - **Status**: `[FIXED]` — `formatter.TestFormatAuditEdgeCases/MultilineStringsAndFStringsPreserved` (`formatter/formatter_test.go`).

22. **`[FE-22]` `formatter` Quote Toggling Breaks on Nested Quotes in `f"..."` & Backticks**
    - **Severity**: HIGH | **File**: `formatter/formatter.go` (`177-737` -> `42-190`) | **Symbol**: `scanStringTokenStart`, `scanStringTokenEnd`, `formatCodeTokensWithContext`
    - **Root Cause**: Naive quote-toggling flipped `inStr` state whenever nested `"..."` appeared inside `{...}` in `f"..."` or `` `...` ``.
    - **Trigger**: `let x=f"outer {name??"anon"} {`inner ${"q"}`}";`.
    - **Fix Summary**: Replaced quote toggling with recursive `scanStringTokenEnd` across all formatter passes.
    - **Status**: `[FIXED]` — `formatter.TestFormatAuditEdgeCases/NestedFStringsAndBackticks`.

23. **`[FE-23]` `formatter` Spaces Operators Inside Mid-Line `/* ... */` Block Comments**
    - **Severity**: HIGH | **File**: `formatter/formatter.go` (`44-60, 177-737` -> `260-350, 825-980`) | **Symbol**: `Format`, `formatLineWithContext`
    - **Root Cause**: Mid-line `/* ... */` block comments had `*` and `/` treated as arithmetic operators (`/* a * b */` or `/ *`) and mid-line multi-line comment transitions were untracked.
    - **Trigger**: `let x=/* a*b */1+2;` or `/* c */let z=3-1;`.
    - **Fix Summary**: Preserved `/* ... */` spans atomically across tokenization and operator passes, tracking mid-line comment start/end across lines.
    - **Status**: `[FIXED]` — `formatter.TestFormatAuditEdgeCases/MidlineBlockCommentsAndScientificNotation`.

24. **`[FE-24]` `formatter` Unary vs Binary `-` & Scientific Notation (`1e-5`, `1e+2`) Spacing**
    - **Severity**: MEDIUM | **File**: `formatter/formatter.go` (`392, 528-590` -> `986-1135`) | **Symbol**: `normalizeSingleOpSpacing`, `isUnaryMinus`, `isScientificExponentSign`
    - **Root Cause**: Binary `-` was omitted from `singleOps` (leaving `a-b`), scientific exponents (`1e+5`, `1e-5`) were split as `1e + 5`, and `next == '-'` skipped spacing on `let a=-5`.
    - **Trigger**: `let a=-5; let b=a-1; let y=1e-5+2.5e+2;`.
    - **Fix Summary**: Added `-` to `singleOps` with context-aware `isUnaryMinus`, preserved scientific notation via `isScientificExponentSign`, and restricted `next == '-'` compound skip to `<-`.
    - **Status**: `[FIXED]` — `formatter.TestFormatAuditEdgeCases/UnaryVsBinaryMinus`.

25. **`[FE-25]` `formatter` Missing `try`/`catch`/`finally` Brace Spacing & `obj.match(` Regression**
    - **Severity**: MEDIUM | **File**: `formatter/formatter.go` (`409-468, 698-715` -> `836-920, 1164-1190`) | **Symbol**: `normalizeKeywordSpacing`, `cleanParenBracketSpacing`
    - **Root Cause**: `try{`, `}catch(e){`, and `}finally{` were missing keyword brace/paren spacing, while keyword-named methods like `obj.match(` received a spurious space before `(`.
    - **Trigger**: `try{foo();}catch(e){obj.match(e);}finally{bar();}`.
    - **Fix Summary**: Added `try`/`catch`/`finally` keyword/brace spacing normalization and checked `!precededByDot` in `cleanParenBracketSpacing`.
    - **Status**: `[FIXED]` — `formatter.TestFormatAuditEdgeCases/TryCatchFinallyAndMethodKeywordSpacing`.

26. **`[FE-26]` `formatter` Multi-Line Ternary & Postfix `?` Colon Lookahead**
    - **Severity**: HIGH | **File**: `formatter/formatter.go` (`206-264, 326-375` -> `553-630, 768-825`) | **Symbol**: `hasTernaryColonAheadMulti`, `formatCodeTokensWithContext`
    - **Root Cause**: Line-scoped `ternaryStack` and naive `?` counting broke on `cond ? foo()? : bar` and multi-line ternaries.
    - **Trigger**: `let x = cond ?\n1 :\n2;` or `let a=cond?foo()?:bar;`.
    - **Fix Summary**: Persisted `delimStack` and `ternaryStack` across lines in `Format`, implemented `hasTernaryColonAheadMulti`, and ignored postfix `?`.
    - **Status**: `[FIXED]` — `formatter.TestFormatAuditEdgeCases/MultilineTernary`, `PostfixTryInsideTernaryAndOptionalCall`.

27. **`[FE-27]` `diagnostics.Format` Mutates `d.Source` & Misaligns Tab/Unicode Carets**
    - **Severity**: MEDIUM | **File**: `diagnostics/diagnostics.go` (`35-171` -> `36-180`) | **Symbol**: `Diagnostic.Format`, `getWordLength`
    - **Root Cause**: `Format()` mutated `d.Source` when reading from disk, indexed `sanitizedLine` by byte instead of rune, ignored 4-space tab expansion for caret positioning, and failed to expand tabs on context lines.
    - **Trigger**: Diagnostic on `"\tlet संदेश = bad_var"` at `Line: 1, Col: 14`, or `Diagnostic{Source: ""}` pointing to disk file.
    - **Fix Summary**: Read file into local `source` without mutating `d.Source`, computed visual caret column over `[]rune` expanding `\t` to 4 spaces, expanded context line tabs, and made `getWordLength` rune-aware.
    - **Status**: `[FIXED]` — `diagnostics.TestDiagnosticAuditEdgeCases/TabAndUnicodeCaretAlignment`, `FormatDoesNotMutateSource` (`diagnostics/diagnostics_test.go`).

28. **`[FE-28]` `diagnostics.extractQuoted` Fails on Punctuation, Multi-Word Quotes & Lone `'`**
    - **Severity**: LOW | **File**: `diagnostics/diagnostics.go` (`200-208` -> `195-235`) | **Symbol**: `extractQuoted`
    - **Root Cause**: `strings.Fields` + `HasPrefix`/`HasSuffix` failed on trailing punctuation (`'foo'.`), multi-word quotes, contractions (`it's`), and lone `'`.
    - **Trigger**: `extractQuoted("it's an undefined variable 'bar'!")` or `extractQuoted("lone ' quote")`.
    - **Fix Summary**: Scanned explicit `'...'` spans while skipping contractions preceded by identifier runes and rejecting empty/unclosed quotes.
    - **Status**: `[FIXED]` — `diagnostics.TestDiagnosticAuditEdgeCases/ExtractQuotedGuards`.

---

### B.2 Object Model & Compiler (`object/`, `compiler/`)

29. **`[OBJ-01]` `ReturnValue.Inspect` Dereferences Nil Receiver or Nil `Value`**
    - **Severity**: HIGH | **File**: `object/object.go` (`163-164` -> `164-170`) | **Symbol**: `ReturnValue.Inspect`
    - **Root Cause**: `ReturnValue.Inspect()` called `rv.Value.Inspect()` unconditionally without nil guards on `rv` or `rv.Value`.
    - **Trigger**: Inspecting `&ReturnValue{}` or `(*ReturnValue)(nil)`.
    - **Fix Summary**: Added nil guard returning `"null"` when `rv == nil || rv.Value == nil`.
    - **Status**: `[FIXED]` — `object.TestObjectBuiltinFnVMCellAndReturnValue` (`object/object_audit_test.go`).

30. **`[OBJ-02]` `Cell.Inspect` Holds `RLock` Across Recursive `Inspect` & Lacks Nil Guard**
    - **Severity**: HIGH | **File**: `object/object.go` (`250-263` -> `261-275`) | **Symbol**: `Cell.Inspect`
    - **Root Cause**: `Cell.Inspect()` held `c.Mu.RLock()` while recursively calling `c.Value.Inspect()`, risking lock-order deadlocks on nested values, and panicked on nil `*Cell`.
    - **Trigger**: Concurrent `Inspect()` on a `Cell` referencing cyclic/nested containers or nil `*Cell`.
    - **Fix Summary**: Snapshotted `c.Value` under `c.Mu.RLock()` and unlocked before calling `val.Inspect()`, plus nil-receiver guard.
    - **Status**: `[FIXED]` — `object.TestObjectBuiltinFnVMCellAndReturnValue`.

31. **`[OBJ-03]` `Array.Inspect` & `Hash.Inspect` Lock Across Recursion & Lack Cycle Tracking**
    - **Severity**: HIGH | **File**: `object/object.go` (`283-392` -> `290-415`) | **Symbol**: `Array.Inspect`, `Array.inspectVisited`, `Hash.Inspect`, `Hash.inspectVisited`
    - **Root Cause**: `Array`/`Hash` held `RLock` across recursive element inspection and only bounded depth (`>= 16`) without tracking ancestor pointers, causing deep/redundant expansion on self-cycles (`a[0] = a`, `h["self"] = h`).
    - **Trigger**: `let a = []; push(a, a); str(a);` or `let h = {}; h["self"] = h; str(h);`.
    - **Fix Summary**: Snapshotted elements/pairs under `RLock` and unlocked before recursion; tracked ancestor pointers in `visited map[any]bool` (`[...]` / `{...}`) without breaking sibling DAG references.
    - **Status**: `[FIXED]` — `object.TestHashInspectHashKeyDundersAndCycles`.

32. **`[OBJ-04]` `Hash.HashKey` Fails on Non-Integer `__hash__`, Nil Receiver & Indirect `*Tuple` Cycles**
    - **Severity**: HIGH | **File**: `object/object.go`, `object/tuple.go` (`object.go:370-420` -> `416-480`; `tuple.go:37-65`) | **Symbol**: `Hash.HashKey`, `Tuple.HashKey`, `hashKeyDepth`
    - **Root Cause**: `Hash.HashKey` only supported `*Integer` for `__hash__` dunder, panicked on nil `*Hash`, and lacked cross-container cycle tracking through `*object.Tuple` (e.g. `h["__hash__"] = (h,)`).
    - **Trigger**: Setting `h["__hash__"] = "custom_key"`, `h["__hash__"] = h`, `h["__hash__"] = (h,)`, or calling `HashKey()` on nil `*Hash`.
    - **Fix Summary**: Added nil-receiver guard, precomputed `__str__`/`__hash__` keys, handled scalar `Hashable` `__hash__` values safely, and implemented `hashKeyDepth` with visited tracking (depth 16) across both `Hash.HashKey` and `Tuple.HashKey`.
    - **Status**: `[FIXED]` — `object.TestHashInspectHashKeyDundersAndCycles`.

33. **`[OBJ-05]` `object.Hash` Lacks Opaque `Internal` Field for GC-Safe Native Handles**
    - **Severity**: MEDIUM | **File**: `object/object.go` (`321-325` -> `346-352`) | **Symbol**: `Hash`
    - **Root Cause**: `object.Hash` had no internal Go handle slot, forcing `vm/builtins_stream.go` to retain every created stream forever in a leaky global `sync.Map`.
    - **Trigger**: Creating and discarding many reactive streams (`stream(...)`).
    - **Fix Summary**: Added `Internal any` field onto `object.Hash` so native handles travel with the hash and are garbage-collected naturally.
    - **Status**: `[FIXED]` — `object.TestObjectBuiltinFnVMCellAndReturnValue`.

34. **`[OBJ-06]` `object.Mutex` Causes Unrecoverable Go Runtime Fatal Throw on Double Unlock**
    - **Severity**: HIGH | **File**: `object/object.go` (`509-526` -> `561-608`) | **Symbol**: `Mutex`, `Lock`, `Unlock`, `TryLock`, `TryUnlock`
    - **Root Cause**: `object.Mutex` embedded raw `sync.Mutex`; unlocking an unlocked mutex from user `.bmd` code triggered an unrecoverable Go runtime crash (`fatal error: sync: unlock of unlocked mutex`).
    - **Trigger**: Calling `mtx.unlock()` twice or before `mtx.lock()`.
    - **Fix Summary**: Replaced raw `sync.Mutex` with a lazy-initialized buffered-1 semaphore channel (`Lock`, `Unlock`, `TryLock`, `TryUnlock`) returning a catchable error instead of crashing.
    - **Status**: `[FIXED]` — `object.TestMutexAndWaitGroupPanicSafety`.

35. **`[OBJ-07]` `object.WaitGroup` Panics on Negative Delta or Over-`Done()`**
    - **Severity**: HIGH | **File**: `object/object.go` (`529-549` -> `609-645`) | **Symbol**: `WaitGroup.Add`, `WaitGroup.Done`
    - **Root Cause**: `WaitGroup.Add(delta)` passed negative values straight to `sync.WaitGroup.Add`, panicking with `sync: negative WaitGroup counter`.
    - **Trigger**: Calling `wg.add(-1)` or `wg.done()` when counter is 0.
    - **Fix Summary**: Tracked `count int` under `mu sync.Mutex`, routed `Done()` via `Add(-1)`, and rejected/ignored negative counter transitions cleanly.
    - **Status**: `[FIXED]` — `object.TestMutexAndWaitGroupPanicSafety`.

36. **`[OBJ-08]` `object.Builtin` Lacks VM-Context Dispatch Signature (`FnVM`)**
    - **Severity**: CRITICAL | **File**: `object/object.go` (`266-270` -> `274-286`) | **Symbol**: `Builtin`, `BuiltinWithVMFunction`
    - **Root Cause**: `Builtin` only had `Fn func(args ...Object) Object`, forcing every VM-aware builtin to look up a racy package-global `activeVM`.
    - **Trigger**: Concurrent VMs invoking `http_get`, `eval`, `exec`, `task_group`, `stream`, `actor`, etc.
    - **Fix Summary**: Added `BuiltinWithVMFunction = func(vmCtx any, args ...Object) Object` and `FnVM` field on `object.Builtin` while preserving `Fn` for Go compatibility.
    - **Status**: `[FIXED]` — `object.TestObjectBuiltinFnVMCellAndReturnValue`.

37. **`[OBJ-09]` `Actor.Send` Spawns Goroutines on Overflow Breaking FIFO & Leaking Memory**
    - **Severity**: CRITICAL | **File**: `object/actor.go` (`190-240` -> `302-342`) | **Symbol**: `Actor.Send`, `Actor.enqueue`
    - **Root Cause**: When the 256-message channel filled up, `Send` spawned a goroutine per message (`go func() { a.Mailbox <- msg }()`), destroying FIFO order, leaking blocked goroutines, and reading `StopChan` unlocked.
    - **Trigger**: Bursting >256 messages to a busy actor.
    - **Fix Summary**: Replaced overflow goroutine spawning with a `queueMu`-guarded bounded FIFO `overflow` slice (max 65536) drained strictly in order by `loop()`.
    - **Status**: `[FIXED]` — `object.TestActorMailboxFIFOOrderAndRestartSafety`.

38. **`[OBJ-10]` `Actor.Restart`/`Stop` Can Launch Duplicate `loop()` Goroutines & Race on `StopChan`**
    - **Severity**: HIGH | **File**: `object/actor.go` (`241-275` -> `343-390`) | **Symbol**: `Actor.Restart`, `Actor.Stop`, `Actor.loop`
    - **Root Cause**: `Restart()` launched a new `go a.loop()` without waiting for the previous loop goroutine to exit; `StopChan` was closed/read without synchronization.
    - **Trigger**: Rapidly calling `actor.stop()` and `actor.restart()` concurrently with `Send`/`Ask`.
    - **Fix Summary**: Added `loopRunning`, `loopDone`, and `stopClosed` state under `a.Mu` so `Restart` waits for prior loop exit before launching a new one.
    - **Status**: `[FIXED]` — `object.TestActorMailboxFIFOOrderAndRestartSafety`.

39. **`[OBJ-11]` `Actor.loop` Overwrites `"failed"` Status & Leaves `StopChan` Open on Handler Panic/Error**
    - **Severity**: HIGH | **File**: `object/actor.go` (`80-165` -> `139-290`) | **Symbol**: `Actor.loop`, `Actor.handleMessage`
    - **Root Cause**: Unhandled handler errors/panics set `Status = "failed"` without closing `StopChan`, and `loop` exit unconditionally overwrote `Status = "stopped"`.
    - **Trigger**: Actor handler throwing an error or panicking while callers wait on `Ask`/`StopChan`.
    - **Fix Summary**: Closed `StopChan` safely on failure (`closeStopChan`) and preserved `"failed"` status when exiting on error/panic.
    - **Status**: `[FIXED]` — `object.TestActorMailboxFIFOOrderAndRestartSafety`.

40. **`[OBJ-12]` `TcpConn`, `TlsConn`, `UdpSocket` & `TcpServer` Race on Concurrent Read/Write/Close**
    - **Severity**: HIGH | **File**: `object/net.go` (`40-438` -> `86-450`) | **Symbol**: `TcpServer`, `TcpConn`, `TlsConn`, `UdpSocket`
    - **Root Cause**: `bufio.Reader`, `net.Conn`, `PacketConn`, and `Listener` were accessed without `readMu`/`writeMu`/`mu` separation or `closed` state tracking.
    - **Trigger**: Concurrent reader, writer, and closer goroutines on TCP/TLS/UDP sockets.
    - **Fix Summary**: Added `readMu`, `writeMu`, `mu`, and `closed` on `TcpConn`, `TlsConn`, and `UdpSocket`, and `mu` on `TcpServer`/`WsServer`, snapshotting connections under `mu` before serialized I/O.
    - **Status**: `[FIXED]` — `object.TestNetConcurrencyWsFragmentationAndIPv6`.

41. **`[OBJ-13]` `WsConn` Lacks `readMu`/`writeMu` Synchronization & RFC 6455 Fragmentation**
    - **Severity**: HIGH | **File**: `object/net.go` (`452-660` -> `547-850`) | **Symbol**: `WsConn`, `WsConn.Recv`, `WsConn.sendFrame`, `WsConn.Close`, `WsConn.Inspect`
    - **Root Cause**: `WsConn` raced across `IsOpen`/`Inspect`/`Recv`/`sendFrame`/`Close`, ignored continuation frames (`FIN == 0` / opcode `0x0`), and lacked `maxWsFramePayload` and 64-bit MSB validation.
    - **Trigger**: Concurrent WS reads/writes or receiving a fragmented RFC 6455 message in `ws_connect`.
    - **Fix Summary**: Added `readMu`/`writeMu`/locked `Inspect()`, implemented `fragBuf` continuation assembly with interleaved control frames, and enforced frame size/MSB limits.
    - **Status**: `[FIXED]` — `object.TestNetConcurrencyWsFragmentationAndIPv6`.

42. **`[OBJ-14]` `WsConnect` Breaks IPv6 URLs, Skips `Sec-WebSocket-Accept` & Reads Unbounded Headers**
    - **Severity**: HIGH | **File**: `object/net.go` (`662-778` -> `863-970`) | **Symbol**: `WsConnect`
    - **Root Cause**: `WsConnect` used `strings.Contains(host, ":")` and `strings.Split` (breaking `[::1]:8080`), never verified `Sec-WebSocket-Accept` against the handshake nonce, and read handshake headers without a byte limit.
    - **Trigger**: `ws_connect("ws://[::1]:8080/ws")` or rogue server returning invalid `Sec-WebSocket-Accept` or >64KB headers.
    - **Fix Summary**: Used `u.Hostname()`, `u.Port()`, and `net.JoinHostPort`; enforced `maxWsHandshakeBytes` (64 KB); verified `Sec-WebSocket-Accept` SHA-1 digest.
    - **Status**: `[FIXED]` — `object.TestNetConcurrencyWsFragmentationAndIPv6`.

43. **`[OBJ-15]` `Process.Wait` Races on Concurrent Calls & Unsynchronized Stdout/Stderr Buffers**
    - **Severity**: HIGH | **File**: `object/process.go` (`13-145` -> `13-170`) | **Symbol**: `Process`, `Process.Wait`
    - **Root Cause**: Concurrent `proc_wait` calls invoked `Cmd.Wait()` multiple times and raced on `Exited`/`ExitCode`; stdio reads raced without `stdoutMu`/`stderrMu` or buffer locks.
    - **Trigger**: Two goroutines calling `proc_wait(p)` or reading `stdout`/`stderr` concurrently.
    - **Fix Summary**: Added `waitOnce sync.Once`, `WaitErr`, `StdoutBuf`, `StderrBuf`, `stdoutMu`, and `stderrMu` on `Process`, synchronizing state under `Mu`.
    - **Status**: `[FIXED]` — `object.TestProcessWaitConcurrencyAndMathBounds`.

44. **`[OBJ-16]` `NewMatrix` Panics on Negative Dimensions & `BigFloat` Panics on `ErrNaN`/Nil**
    - **Severity**: MEDIUM | **File**: `object/math.go` (`78-107, 244-250` -> `78-160, 283-293`) | **Symbol**: `NewMatrix`, `BigFloat.Add/Sub/Mul/Div`
    - **Root Cause**: `NewMatrix(-1, 5)` panicked in `make([][]float64, rows)`; `BigFloat` arithmetic panicked on `Inf - Inf` (`big.ErrNaN`) or nil pointers.
    - **Trigger**: `NewMatrix(-1, 5)` or `Inf - Inf` in `BigFloat`.
    - **Fix Summary**: Clamped negative rows/cols in `NewMatrix` to `0x0`; guarded nil operands and indeterminate `Inf`/`ErrNaN` panics in `BigFloat` methods.
    - **Status**: `[FIXED]` — `object.TestProcessWaitConcurrencyAndMathBounds`.

45. **`[OBJ-17]` `Actor.handleMessage` Closes `StopChan` Before Sending `&Error` to `msg.ReplyTo` (`Ask` Race)**
    - **Severity**: HIGH | **File**: `object/actor.go` (`180-265`) | **Symbol**: `Actor.handleMessage`, `closeStopChanLocked`
    - **Root Cause**: On unhandled handler errors or panics during `Ask`, `Actor.handleMessage` invoked `closeStopChanLocked()` before delivering `&Error` to `msg.ReplyTo`, causing `Ask`'s `select` on `StopChan` vs `replyCh` to observe `StopChan` closed first and lose the error reply.
    - **Trigger**: Concurrent `actor.ask(...)` hitting an error or panic in the actor handler.
    - **Fix Summary**: Delivered `&Error` to buffered `msg.ReplyTo` before calling `closeStopChanLocked()` on both error and panic recovery paths.
    - **Status**: `[FIXED]` — `object.TestActorMailboxFIFOOrderAndRestartSafety` (`object/object_audit_test.go`).

45. **`[COMP-07]` Compiler-Synthesized Builtin Calls Can Be Shadowed by User Variables**
    - **Severity**: HIGH | **File**: `compiler/compiler.go`, `compiler/compile_statements.go` (`242-280`, `1126-1660`) | **Symbol**: `resolveBuiltinSymbol`, `emitBuiltin`
    - **Root Cause**: Compiler-generated calls (`type`, `len`, `slice`, `keys`, `split`, `contains`, `actor_spawn`) resolved through `c.symbolTable.Resolve`, so `let type = 1;` broke `match`, slicing, `for..in`, and destructuring.
    - **Trigger**: `let type = 1; match [1] { case [a] => a }` or `let slice = 1; [1, 2, 3][0:2]`.
    - **Fix Summary**: Added `resolveBuiltinSymbol`/`emitBuiltin` emitting `code.OpGetBuiltin` directly from root builtins for all synthesized helper calls.
    - **Status**: `[FIXED]` — `compiler.TestMatchNestedPatternsHashKeysAndShortCircuit`, `TestForInHashAndStringOptimization`.

46. **`[COMP-08]` Compiler Leaks `symbolTable`/`loops`/`tryStack`/`scopes` on Compile Error & Struct Isolation**
    - **Severity**: HIGH | **File**: `compiler/compiler.go`, `compiler/compile_statements.go` (`1342-1660`, `54-1415`) | **Symbol**: `compileMatchExpression`, `compileFunctionLiteral`, `compileForInStatement`, `compileStructStatement`, `compileTryCatchStatement`, `WhileStatement`, `BlockStatement`
    - **Root Cause**: Returning an error mid-compilation left popped scopes, loops, or try handlers corrupted on the `Compiler`, and `StructStatement` did not isolate enclosing `loops`/`tryStack`.
    - **Trigger**: Compiling invalid syntax inside `match`/`fn`/`struct`/`for`/`while`/`try` or `break` inside a struct method nested inside a loop.
    - **Fix Summary**: Added `defer` restoration of `symbolTable`, `loops`, `tryStack`, and `scopes` on all scope-entering nodes and isolated `c.loops`/`c.tryStack` inside `StructStatement`.
    - **Status**: `[FIXED]` — `compiler.TestConstRedeclarationTryFinallyAndNullCoalesce`.

47. **`[COMP-09]` `??=` Null-Coalescing Assignment Skips Writability Check on `BuiltinScope` & `FunctionScope`**
    - **Severity**: MEDIUM | **File**: `compiler/compile_statements.go` (`124-150` -> `190-275`) | **Symbol**: `compileStatement` (`*ast.ReassignStatement`)
    - **Root Cause**: `??=` bypassed the `SymbolScope` check at the top of `ReassignStatement`, silently emitting invalid/no-op code when targeting a builtin or self-referencing function symbol.
    - **Trigger**: `len ??= 1;` or `fn f() { f ??= 1; }`.
    - **Fix Summary**: Moved `BuiltinScope`/`FunctionScope` writability rejection before operator dispatch so `=`, `+=`, and `??=` validate uniformly.
    - **Status**: `[FIXED]` — `compiler.TestConstRedeclarationTryFinallyAndNullCoalesce`.

48. **`[COMP-10]` `for ch in str` Re-Allocates `[]rune` on Every Step (`O(N^2)`)**
    - **Severity**: MEDIUM | **File**: `compiler/compile_statements.go` (`312-438` -> `790-970`) | **Symbol**: `compileForInStatement`
    - **Root Cause**: String iteration called `__iter_item(str, idx)` per character, converting the entire string to `[]rune` on every iteration (`O(N^2)`).
    - **Trigger**: Iterating a multi-kilobyte string in `for ch in bigStr { ... }`.
    - **Fix Summary**: Lowered `String` iteration to a single `split(col, "")` call at loop entry (`O(N)` total).
    - **Status**: `[FIXED]` — `compiler.TestForInHashAndStringOptimization`.

49. **`[COMP-11]` Uncached `import` Inside Dead Branches / Functions Leaks Scope & Skips Initialization**
    - **Severity**: HIGH | **File**: `compiler/compile_statements.go` (`588-844` -> `1102-1370`) | **Symbol**: `compileImportStatement`
    - **Root Cause**: Uncached modules compiled inline into the caller's current scope; if the first `import` sat in an unexecuted `if false` branch, a second `import` reused `singletonSym` which remained `null`, and bare `import` inside blocks/functions polluted local scopes.
    - **Trigger**: `if false { import "m" as a; } import "m" as b;` or `fn f() { import "m"; }`.
    - **Fix Summary**: Disallowed bare `import "mod"` inside blocks/functions; compiled each uncached module into a dedicated zero-arg `<init:path>` `CompiledFunction` invoked via `if singleton == null { initFn(); }` at every import site.
    - **Status**: `[FIXED]` — `compiler.TestImportRestrictionsConstAndStdlibPriority`.

50. **`[COMP-12]` Bare `import` Overwrites Caller `const`, Shadows `std/` & Mismatch `embed:/` Keys**
    - **Severity**: HIGH | **File**: `compiler/compile_statements.go` (`549-844` -> `508-640, 1320-1370`) | **Symbol**: `resolveModulePath`, `compileImportStatement`
    - **Root Cause**: Bare top-level `import "mod"` overwrote existing `const` symbols in `symbolTable.store`; bare stdlib imports could be shadowed by local files or stale `~/.bramand/stdlib`; `embed:/` and `embed:` normalization diverged.
    - **Trigger**: `const X = 1; import "./m.bmd";` where `m.bmd` exports `X`, or `import "math" as m` beside local `math.bmd`.
    - **Fix Summary**: Checked `checkNotConstRedecl` and preserved `IsConst` on bare imports; normalized `embed:/` -> `embed:`; prioritized embedded stdlib unless explicit `./`/`../` is used.
    - **Status**: `[FIXED]` — `compiler.TestImportRestrictionsConstAndStdlibPriority`.

51. **`[COMP-13]` `const` Redeclaration Allowed via `fn`, `struct`, `enum`, Destructuring, `import as` & Bare-Imported `const`**
    - **Severity**: HIGH | **File**: `compiler/compiler.go`, `compiler/compile_statements.go` (`compiler.go:268-283`; `compile_statements.go:30-190, 973-1095, 1533-1620`) | **Symbol**: `checkNotConstRedecl`, `compileStatement`, `ConstStatement`, `compileStructStatement`, `compileDestructuring`
    - **Root Cause**: `fn`, `struct`, `enum`, destructuring patterns, and `import ... as ...` could overwrite `const` bindings, and `checkNotConstRedecl` skipped protection when `existing.File == c.currentFile`, permitting bare-imported `const` symbols to be overwritten.
    - **Trigger**: `const X = 1; fn X() {}`, `let [X] = [2];`, `import "./consts.bmd"; const X = 2;`, or `const X = 1; import "m" as X;`.
    - **Fix Summary**: Enforced `checkNotConstRedecl` unconditionally (removing `existing.File == c.currentFile` check) across every declaration, destructuring binding, and aliased import, plus guarded nil `RestPattern.Target`.
    - **Status**: `[FIXED]` — `compiler.TestConstRedeclarationTryFinallyAndNullCoalesce`, `compiler.TestCompilerAudit_BareImportedConstProtection`.

52. **`[COMP-14]` `disasm.go` Panics on Nil Bytecode/Constants & Truncated Operands**
    - **Severity**: MEDIUM | **File**: `compiler/disasm.go` (`13-67` -> `13-110`) | **Symbol**: `FormatBytecode`, `FormatInstructions`
    - **Root Cause**: `FormatBytecode` dereferenced `nil` `bc` or `nil` constants; `FormatInstructions` ignored truncated operands (`len(operands) != len(def.OperandWidths)`) and lacked `OpClosure`/`OpGetBuiltin`/`OpDefLocal`/`OpCallSpread`/`OpSpawnSpread` annotations.
    - **Trigger**: Disassembling `nil` bytecode, `nil` constant pool entries, or truncated instructions.
    - **Fix Summary**: Added nil guards on `bc` and constants, explicit truncated-operand error text, and `; fn:` / `; builtin:` annotations including `OpDefLocal`, `OpCallSpread`, and `OpSpawnSpread`.
    - **Status**: `[FIXED]` — `compiler.TestDisasmSafetyAndAnnotations`.

53. **`[COMP-15]` `FoldConstants` Mutates Input AST In-Place & Folds `NaN`/`Inf`/Huge Powers**
    - **Severity**: HIGH | **File**: `compiler/optimizer.go` (`167-300` -> `174-335`) | **Symbol**: `FoldConstants`
    - **Root Cause**: `FoldConstants` mutated input AST nodes (`n.Left = ...`) in-place and constant-folded float expressions producing `NaN`/`Inf` (like `(-1.0) ** 0.5`) or oversized integer powers.
    - **Trigger**: Reusing AST across compilations or compiling `(-1.0) ** 0.5` with optimization enabled.
    - **Fix Summary**: Allocated fresh AST nodes instead of mutating in-place and skipped folding `NaN`/`Inf` float operations and oversized `**` powers.
    - **Status**: `[FIXED]` — `compiler.TestOptimizerImmutabilityNaNSkipAndJumpTargetSafety`.

54. **`[COMP-16]` `OptimizeBytecodeWithSourceMap` Corrupts Jump Targets & Panics on High-Bit Offsets**
    - **Severity**: CRITICAL | **File**: `compiler/optimizer.go` (`309-400` -> `349-455`) | **Symbol**: `OptimizeBytecodeWithSourceMap`
    - **Root Cause**: Peephole removal deleted `OpDup + OpPop` even when a jump targeted `OpPop` directly; Pass 2 cast `uint64` jump targets to signed `int` without checking `< 0`, panicking on `offsetMap[oldTarget]`.
    - **Trigger**: Branch targeting `OpPop` after `OpDup`, or malformed bytecode with high-bit jump target.
    - **Fix Summary**: Pre-collected all `jumpTargets` and disabled `OpDup+OpPop` removal when `OpPop` is a jump target; validated raw `uint64` jump bounds (`<= uint64(len(ins))`).
    - **Status**: `[FIXED]` — `compiler.TestOptimizerImmutabilityNaNSkipAndJumpTargetSafety`.

55. **`[COMP-17]` `match` Eager `OpAnd` Evaluates `len()` on Non-Sequence Values**
    - **Severity**: HIGH | **File**: `compiler/compiler.go` (`782-797, 851-866` -> `1540-1630`) | **Symbol**: `compileSeqMatchPattern`
    - **Root Cause**: `type(subj) == "ARRAY"` and `len(subj) == N` were joined by non-short-circuit `OpAnd`, calling `len(42)` on integer subjects and crashing at runtime.
    - **Trigger**: `match 42 { case [a, b] => 1, _ => 2 }`.
    - **Fix Summary**: Replaced eager `OpAnd` with conditional `OpJumpNotTruthy` short-circuiting before evaluating `len(subj)`.
    - **Status**: `[FIXED]` — `compiler.TestMatchNestedPatternsHashKeysAndShortCircuit`.

56. **`[COMP-18]` Missing `setLine` Calls Across Expressions & Blocks Skew Stack Traces**
    - **Severity**: MEDIUM | **File**: `compiler/compiler.go`, `compiler/compile_statements.go` (`222-240`, `54`) | **Symbol**: `Compiler.setLine`
    - **Root Cause**: `InfixExpression`, `PrefixExpression`, `IfExpression`, `ArrayLiteral`, `TupleLiteral`, `SpreadExpression`, `HashLiteral`, `IndexExpression`, `SliceExpression`, `FunctionLiteral`, and `BlockStatement` omitted `c.currentLine` updates.
    - **Trigger**: Multi-line expression throwing a runtime error reporting the wrong source line.
    - **Fix Summary**: Added `setLine(tok)` (`if tok.Line > 0`) across all AST expression and statement cases.
    - **Status**: `[FIXED]` — `compiler.TestOptionalChainingFullChainCompilation`.

---

### B.3 VM Core, Execution Loop, Ops & Security Context (`vm/`)

57. **`[VM-05]` `handleException` Leaks `activeContracts` & Skips `frames[0].defers` on Unhandled Throws**
    - **Severity**: HIGH | **File**: `vm/vm.go`, `vm/frame.go` (`305-330, 897-904` -> `507-554`; `vm/frame.go:8-25`) | **Symbol**: `handleException`, `Frame`, `ExceptionHandler`, `PushHandlerWithContractDepth`
    - **Root Cause**: `handleException` never trimmed `vm.activeContracts` when unwinding frames or jumping to a `catch` block inside a package initialization scope, and never ran `frames[0].defers` on unhandled `<main>` throws.
    - **Trigger**: Throwing an exception inside `OpEnterPackage`..`OpLeavePackage` or an uncaught `throw` in `<main>` with top-level `defer`.
    - **Fix Summary**: Recorded `contractDepth` on `Frame` and `ExceptionHandler`, trimmed `vm.activeContracts` on unwind/catch/exit, and executed `frames[0].defers` + `syncInstanceOut` on unhandled `<main>` exceptions.
    - **Status**: `[FIXED]` — `vm.TestM3_VM04_ShiftsBytesFStringIndexingSpreadAndLimits` (`vm/vm_audit_test.go`).

58. **`[VM-06]` `MaxSteps` Off-By-One & `Timeout` Checked Only Every 1024 Instructions**
    - **Severity**: MEDIUM | **File**: `vm/vm.go` (`600-602, 697-715` -> `555-625, 955-975`) | **Symbol**: `runLoop`, `newChildVMSafe`
    - **Root Cause**: `StepCount >= MaxSteps` tripped one step early; `Timeout` was only checked when `StepCount & 1023 == 0`; `newChildVM`/`OpSpawn` dropped `MaxSteps`/`Timeout` inheritance.
    - **Trigger**: `SetMaxSteps(2)` on a 2-instruction program, or slow blocking operations under `SetTimeout`.
    - **Fix Summary**: Changed step limit comparison to `vm.StepCount > vm.MaxSteps`, checked `Timeout` on every VM instruction, and propagated limits into `newChildVMSafe` and `OpSpawn`.
    - **Status**: `[FIXED]` — `vm.TestM3_VM04_ShiftsBytesFStringIndexingSpreadAndLimits`.

59. **`[VM-07]` Unchecked Bytecode Operand, Constant, Jump & Builtin Bounds in `runLoop`**
    - **Severity**: HIGH | **File**: `vm/vm.go` (`726-1400` -> `980-1980`) | **Symbol**: `(*VM).runLoop`
    - **Root Cause**: Reading instruction operands (`ins[ip+1:]`), constants, jump targets, and builtin indices lacked bounds validation, risking Go slice panics on malformed or truncated bytecode.
    - **Trigger**: Executing truncated or out-of-range bytecode instructions.
    - **Fix Summary**: Added `ip+N < len(ins)`, constant/builtin index bounds, and `uPos <= uint64(len(ins))` jump target checks across `runLoop`.
    - **Status**: `[FIXED]` — `vm.TestM3_VM04_ShiftsBytesFStringIndexingSpreadAndLimits`.

60. **`[VM-08]` Ignored `vm.push` Errors in `OpAnd`/`OpOr`/`callBuiltin` & Go `nil` Slot Push in `OpGetLocal`/`OpGetFree`**
    - **Severity**: HIGH | **File**: `vm/vm.go`, `vm/ops_calls.go` (`1104-1122, 1379-1401, 1909-1933`; `ops_calls.go:184-215`) | **Symbol**: `OpAnd`, `OpOr`, `OpGetLocal`, `OpGetFree`, `callBuiltin`
    - **Root Cause**: `OpAnd`, `OpOr`, and `callBuiltin` discarded `vm.push(...)` stack-overflow errors; uninitialized local/free slots pushed Go `nil` onto the VM stack, panicking downstream type switches.
    - **Trigger**: Stack exhaustion inside `OpAnd`/`OpOr`/`callBuiltin` or reading an uninitialized local/free slot.
    - **Fix Summary**: Checked and propagated `vm.push` errors and coerced `nil` local/free slot reads to `Null`.
    - **Status**: `[FIXED]` — `vm.TestM3_VM04_ShiftsBytesFStringIndexingSpreadAndLimits`.

61. **`[VM-09]` `LastPoppedStackElem` Bounds Panic, `Frame.Instructions()` Nil Panic & `NewWithGlobalsStore` Nil/Isolation Bug**
    - **Severity**: MEDIUM | **File**: `vm/vm.go`, `vm/frame.go` (`240-265, 857-863` -> `300-309, 857-863`; `frame.go:43-50`) | **Symbol**: `NewWithGlobalsStore`, `LastPoppedStackElem`, `Frame.Instructions`
    - **Root Cause**: `LastPoppedStackElem()` indexed `vm.stack[vm.sp]` without bounds checking; `Frame.Instructions()` panicked on nil receiver/closure/fn; `NewWithGlobalsStore(bc, nil)` left `globalsStore.data == nil`.
    - **Trigger**: Calling `LastPoppedStackElem()` after stack overflow, `Frame.Instructions()` on nil frame, or `NewWithGlobalsStore(bc, nil)`.
    - **Fix Summary**: Added stack bounds guard in `LastPoppedStackElem()`, nil guards in `Frame.Instructions()`, and safe initialization of `s` + isolated `ModuleTable` in `NewWithGlobalsStore`.
    - **Status**: `[FIXED]` — `vm.TestM3_VM04_ShiftsBytesFStringIndexingSpreadAndLimits`.

62. **`[VM-10]` `objectsEqualDepth` `*object.Bytes` ABBA Lock-Order Deadlock & Unlocked `Array == Vector`**
    - **Severity**: HIGH | **File**: `vm/vm.go` (`1449-1525` -> `2012-2250`) | **Symbol**: `objectsEqualDepth`
    - **Root Cause**: `objectsEqualDepth` acquired `l.Mu.RLock()` then `r.Mu.RLock()` simultaneously on `*object.Bytes` (ABBA deadlock when Goroutine 1 evaluates `a == b` and Goroutine 2 evaluates `b == a`) and read `Array.Elements` unlocked when comparing against `Vector`.
    - **Trigger**: Concurrent `a == b` vs `b == a` on two `*object.Bytes` instances.
    - **Fix Summary**: Added `l == r` pointer shortcut and snapshot-and-unlock comparison for `*object.Bytes`, `*object.Array`, and `*object.Hash`.
    - **Status**: `[FIXED]` — `vm.TestM3_Conc02_BytesAndArrayConcurrencyAndLockOrder`.

63. **`[VM-11]` `Bytes` `read_u*` / `write_u*` `offset+N` Signed `int64` Overflow Panic**
    - **Severity**: HIGH | **File**: `vm/ops_index.go` (`685-850` -> `688-875`) | **Symbol**: `executeBytesMethod`
    - **Root Cause**: Bounds check `offset.Value + 2 > int64(len(b.Value))` overflowed to negative `int64` near `math.MaxInt64`, bypassing the guard and panicking on slice indexing.
    - **Trigger**: `bytes(16).read_u16(9223372036854775807)`.
    - **Fix Summary**: Rewrote overflow-safe bounds checks as `int64(len(b.Value)) < N || offset.Value > int64(len(b.Value))-N`.
    - **Status**: `[FIXED]` — `vm.TestM3_VM04_ShiftsBytesFStringIndexingSpreadAndLimits`.

64. **`[VM-12]` `Mutex.unlock()` Silently Succeeds on Unlocked Mutex**
    - **Severity**: HIGH | **File**: `vm/ops_methods_math.go` (`147-153` -> `150-165`) | **Symbol**: `executeMathAndConcurrencyMethod`
    - **Root Cause**: `Mutex.unlock` called `mtx.Unlock()` without reporting an error when the mutex was not locked.
    - **Trigger**: `let m = mutex(); m.unlock();`.
    - **Fix Summary**: Used `mtx.TryUnlock()` and returned an explicit `*object.Error` when unlocking an already-unlocked mutex.
    - **Status**: `[FIXED]` — `vm.TestM3_VM04_ShiftsBytesFStringIndexingSpreadAndLimits`.

65. **`[VM-13]` `HttpServer.listen` Missing Timeouts, Unbounded Request Body & Unsynchronized `HttpResponseWriter`**
    - **Severity**: HIGH | **File**: `vm/ops_methods_net.go` (`428-628` -> `36-640`) | **Symbol**: `executeNetMethod`, `httpRwLocks`
    - **Root Cause**: `http.Server` lacked `MaxHeaderBytes` and read/write/idle timeouts; `io.ReadAll(r.Body)` allowed unbounded OOM DoS; `HttpResponseWriter.Written` and headers lacked per-writer synchronization.
    - **Trigger**: Slowloris connection, multi-GB HTTP POST body, or concurrent writes to a response writer.
    - **Fix Summary**: Configured `MaxHeaderBytes` (1 MB) and HTTP timeouts; bounded `r.Body` with `io.LimitReader(..., 32<<20+1)` returning HTTP 413 on overflow; added request-scoped `httpRwLocks` cleaned up via `defer`.
    - **Status**: `[FIXED]` — `vm.TestM3_Sec04_HttpServerAndMonadFnVM`.

66. **`[VM-14]` `HttpResponseWriter.redirect` Sends Status Code Before `Location` Header**
    - **Severity**: MEDIUM | **File**: `vm/ops_methods_net.go` (`623-625` -> `620-640`) | **Symbol**: `executeNetMethod` (`HttpResponseWriter.redirect`)
    - **Root Cause**: `redirect(url, code)` invoked `SendStatus(code)` (which commits HTTP headers via `w.WriteHeader`) before setting the `Location` header, causing Go's `http.ResponseWriter` to drop `Location`.
    - **Trigger**: `res.redirect("/new", 301)` inside an `http_server` handler.
    - **Fix Summary**: Set `Location` header before writing status code and body.
    - **Status**: `[FIXED]` — `vm.TestM3_Sec04_HttpServerAndMonadFnVM`.

67. **`[VM-15]` `Profiler` Data Race Across `spawn` & Skipped Metrics on Caught Exceptions**
    - **Severity**: MEDIUM | **File**: `vm/profiler.go`, `vm/vm.go` (`19-98` -> `20-115`; `vm/vm.go:970-1980`) | **Symbol**: `Profiler`, `RecordOpcode`, `GenerateReport`
    - **Root Cause**: `Profiler` updated `OpcodeCounts`, `OpcodeDurations`, and `TotalInstructions` without a mutex, racing across `spawn` child VMs, and `runLoop` skipped `RecordOpcode` before `continue` on caught exceptions and early `return nil`.
    - **Trigger**: Profiling concurrent `spawn` tasks or `try/catch` blocks.
    - **Fix Summary**: Added `sync.Mutex` to `Profiler` and recorded opcode metrics prior to `continue` and `return nil`.
    - **Status**: `[FIXED]` — `vm.TestProfilerAndDisasm` (`vm/profiler_test.go`).

68. **`[VM-16]` `ExecutionRecorder.RecordStep` Negative `ip` & `ReplayDebugger` Unchecked `Sscanf`/Errors**
    - **Severity**: MEDIUM | **File**: `vm/record.go` (`87, 195-203, 284-292` -> `75-295`) | **Symbol**: `ExecutionRecorder.RecordStep`, `ReplayDebugger.Current`, `ReplayDebugger.RunInteractive`
    - **Root Cause**: `RecordStep` did not guard `ip < 0`; `Current()` did not guard `CurrentIndex < 0`; `RunInteractive` ignored `fmt.Sscanf` and `scanner.Err()` errors on `goto`.
    - **Trigger**: Recording at negative `ip` or entering `goto invalid` in replay debugger.
    - **Fix Summary**: Guarded `ip >= 0`, `CurrentIndex >= 0`, and `Sscanf`/`scanner.Err()` returns.
    - **Status**: `[FIXED]` — `vm.TestTimeTravelExecutionRecorderAndReplay` (`vm/record_test.go`).

69. **`[VM-17]` `StdoutWrite` / `EnsureStdoutNewline` Corrupt `lastStdoutByte` on Write Errors**
    - **Severity**: MEDIUM | **File**: `vm/stdout.go` (`36-55` -> `36-65`) | **Symbol**: `StdoutWrite`, `EnsureStdoutNewline`
    - **Root Cause**: Updated `lastStdoutByte` even when `stdoutWriter.Write` returned an error and did not guard `stdoutWriter == nil`.
    - **Trigger**: Writing to a failing or nil `stdoutWriter`.
    - **Fix Summary**: Checked `stdoutWriter != nil` and only updated `lastStdoutByte` when `err == nil && n > 0`.
    - **Status**: `[FIXED]` — `vm.TestM3_VM04_ShiftsBytesFStringIndexingSpreadAndLimits`.

70. **`[VM-18]` `test_state.go` Lacks `ResetAllTestState` & Unsynchronized `TestSuiteContext` Reads**
    - **Severity**: MEDIUM | **File**: `vm/test_state.go` (`47-55` -> `58-85`) | **Symbol**: `ResetAllTestState`, `(*TestSuiteContext).Snapshot`
    - **Root Cause**: `InTestRunner` state could leak across test invocations and `Cases`/`TotalFailed` were read directly without locking `ctx.mu`.
    - **Trigger**: Running nested/repeated test suites or inspecting `TestSuiteContext` concurrently.
    - **Fix Summary**: Added `ResetAllTestState()` and mutex-protected `(*TestSuiteContext).Snapshot()`.
    - **Status**: `[FIXED]` — `testrunner.TestRunnerVerboseFlagAndCwdPreservation` (`testrunner/runner_test.go`).

71. **`[VM-19]` `permissions.go` `flag.Lookup("test.v")` Bypasses Explicit `SetPermissions` & Unsynchronized Global Pointer**
    - **Severity**: CRITICAL | **File**: `vm/permissions.go` (`27-93` -> `20-165`) | **Symbol**: `GetPermissions`, `SetPermissions`, `ResetPermissions`, `(*VM).CheckPermission`
    - **Root Cause**: `globalPermissions` was an unsynchronized pointer, and `isTestMode()` (`flag.Lookup("test.v") != nil`) unconditionally allowed all operations even after explicit `SetPermissions` / restrictive `vm.perms`.
    - **Trigger**: Calling `SetPermissions(&Permissions{AllowNet: false})` inside `go test` or concurrently modifying permissions.
    - **Fix Summary**: Protected `globalPermissions` with `permsMu` + `permissionsExplicitlyConfigured` (reset cleanly in `ResetPermissions`), snapshotted `ClonePermissions()` into each `VM`, and ensured `isTestMode()` never overrides explicit `SetPermissions` or `PackageContract`.
    - **Status**: `[FIXED]` — `vm.TestM3_Sec03_Sec04_PerVMContextAndIsolation`.

72. **`[VM-20]` Struct Self-Method & `defer` Sync Overwrite (Baseline `tests/12_day11_db_storage_test.bmd` Failure)**
    - **Severity**: HIGH | **File**: `vm/vm.go` (`390-506, 813-905`) | **Symbol**: `syncInstanceIn`, `flushInstanceBeforeNestedCall`, `runDefers`, `syncInstanceOut`, `refreshCallerInstance`, `executeReturnValue`
    - **Root Cause**: When `QueryBuilder.where_gt` called `where(...)` on the same struct instance, `where` ran unbound (`Instance == nil`) or updated `Instance`, and when `where_gt` returned, `executeReturnValue` overwrote `Instance` with `where_gt`'s stale `cl.Free["conditions"] = []`. Struct self-method calls inside `defer` also failed to flush dirty fields beforehand or refresh `freeEntry` afterwards.
    - **Trigger**: `tests/12_day11_db_storage_test.bmd` (`QueryBuilder.where_gt`), or `defer self.helper()` mutating fields before return/`?`.
    - **Fix Summary**: Bound sibling `IsMethod` closures to `cl.Instance`, recorded `freeEntry` snapshots on `Frame`, applied `flushInstanceBeforeNestedCall` and `refreshCallerInstance` around both nested calls and `runDefers`, and synced only dirty fields after `runDefers`.
    - **Status**: `[FIXED]` — `tests/12_day11_db_storage_test.bmd` (6/6 pass), `vm.TestM3_VM02_VM03_TryPropagateExecuteCallableAndStructSync`, `vm.TestVM_StructDeferSelfMethodSyncAndTryPropagate`.

73. **`[VM-21]` Unlocked `Array.Elements` & `Bytes.Value` Reads in Concatenation, `buildArray`, `.length` & Socket Writes**
    - **Severity**: HIGH | **File**: `vm/ops_binary.go`, `vm/ops_index.go`, `vm/ops_methods_net.go`, `vm/vm.go` (`ops_binary.go:553-590`, `ops_index.go:23-24, 403-405`, `ops_methods_net.go:70-210`) | **Symbol**: `executeArrayConcatenation`, `buildArray`, `executeIndexExpression`, `executeNetMethod`
    - **Root Cause**: `executeArrayConcatenation`, `buildArray` (spread), `.length` property reads, and TCP/TLS/UDP/WS `write()` read `Array.Elements` / `Bytes.Value` without acquiring `Mu.RLock()`.
    - **Trigger**: Concurrent `spawn` tasks mutating arrays/bytes while concatenating, reading `.length`, or writing to sockets.
    - **Fix Summary**: Acquired `Mu.RLock()` snapshots in `executeArrayConcatenation`, `buildArray`, `.length`, and socket write paths.
    - **Status**: `[FIXED]` — `vm.TestM3_Conc02_BytesAndArrayConcurrencyAndLockOrder`.

74. **`[VM-22]` `executeStringIndex` `O(N)` `[]rune` Allocation & Missing Negative Indexing Across Sequence Types**
    - **Severity**: HIGH | **File**: `vm/ops_index.go` (`101-145, 278-330`) | **Symbol**: `executeStringIndex`, `executeArrayIndex`, `executeBytesIndex`, `executeTupleIndex`
    - **Root Cause**: `executeStringIndex` converted the entire string to `[]rune` on every single index lookup (`O(N)` per access, making string loops `O(N^2)`); negative indices worked inconsistently across `Array`, `String`, `Bytes`, and `Tuple`.
    - **Trigger**: Indexing `str[-1]` or looping `for i < len(s) { s[i]; }` on large UTF-8 strings.
    - **Fix Summary**: Implemented zero-allocation UTF-8 rune scanning in `executeStringIndex` and uniform `-len <= idx < 0` negative indexing across `Array`, `String`, `Bytes`, and `Tuple`.
    - **Status**: `[FIXED]` — `vm.TestM3_VM04_ShiftsBytesFStringIndexingSpreadAndLimits`.

75. **`[VM-23]` `toBigInt` Base-0 Octal Conversion & `int64` Right Shift `>= 64` Error**
    - **Severity**: MEDIUM | **File**: `vm/ops_binary.go` (`258-340`) | **Symbol**: `toBigInt`, `executeBinaryIntegerOperation`
    - **Root Cause**: `toBigInt` passed base `0` to `big.Int.SetString`, interpreting `"010"` as octal `8` instead of `10`; `int64` `>>` with shift `>= 64` errored instead of returning `0` / `-1`.
    - **Trigger**: `big_int("010") + 0` or `(-5) >> 100`.
    - **Fix Summary**: Defaulted `toBigInt` to base `10` unless prefixed with `0x`/`0b`/`0o` and handled `int64` `>> >= 64` cleanly (returning `0` for `>= 0` and `-1` for `< 0`).
    - **Status**: `[FIXED]` — `vm.TestM3_VM04_ShiftsBytesFStringIndexingSpreadAndLimits`.

76. **`[VM-24]` Frame-Scoped `frame.contract` Lost & Async VM Context Snapshot Race**
    - **Severity**: CRITICAL | **File**: `vm/vm.go`, `vm/ops_calls.go`, `vm/ops_methods_net.go`, `vm/builtins.go`, `vm/builtins_actor.go`, `vm/builtins_taskgroup.go`, `vm/builtins_stream.go` (`vm.go:557-625`; `ops_methods_net.go:432`; `builtins.go:39-70`; `actor.go:28`; `taskgroup.go:22, 37`; `stream.go:20`) | **Symbol**: `CollectVMContracts`, `SnapshotExecutionContext`, `snapshotExecutionVM`, `mergeExecutionSnapshots`, `newChildVMSafe`
    - **Root Cause**: Package contracts pushed on `Frame.contract` (via `OpEnterPackage`) were not collected alongside `vm.activeContracts` when spawning tasks, and async callbacks (`HttpServer`, `actor`, `task_group`, `stream`) captured mutable `*VM` pointers instead of synchronous snapshots before spawning goroutines.
    - **Trigger**: Calling `spawn`, `actor`, `task_group`, `stream`, or `http_server` inside a contracted package frame while the parent VM continues executing.
    - **Fix Summary**: Implemented `CollectVMContracts()` and synchronous `SnapshotExecutionContext()` (`snapshotExecutionVM` / `mergeExecutionSnapshots` / `newChildVMSafe`) before launching any background goroutine or callback handler.
    - **Status**: `[FIXED]` — `vm.TestM3_Gate2_OpSpawnSpreadFrameContractAndTupleSpread` (`vm/vm_audit_test.go`), `vm.TestAuditWaveD_OverflowDeadlockAndContractSnapshot` (`vm/builtins_audit_test.go`).

77. **`[VM-25]` `buildTuple` Reads Spread `*object.Array` Without `Mu.RLock()`**
    - **Severity**: HIGH | **File**: `vm/ops_index.go` (`44-66`) | **Symbol**: `buildTuple`
    - **Root Cause**: When constructing a tuple containing a spread expression (`(...arr,)`), `buildTuple` iterated `inner.Elements` directly without acquiring `inner.Mu.RLock()`.
    - **Trigger**: Concurrent goroutine mutating an array while another builds a spread tuple from it.
    - **Fix Summary**: Guarded `inner.Elements` read inside `buildTuple` under `inner.Mu.RLock()` / `RUnlock()`.
    - **Status**: `[FIXED]` — `vm.TestM3_Gate2_OpSpawnSpreadFrameContractAndTupleSpread` (`vm/vm_audit_test.go`).

---

### B.4 VM Builtins & Go Stdlib (`compiler/builtins.go`, `vm/builtins*.go`, `stdlib/go_std/*`)

76. **`[BULT-01]` Missing `assert_null` & `assert_not_null` Builtins (Baseline `22_day25` Compile Failure)**
    - **Severity**: HIGH | **File**: `compiler/builtins.go`, `vm/builtins_testing.go` (`compiler/builtins.go:220-230`; `vm/builtins_testing.go:110-145`) | **Symbol**: `Builtins`, `assert_null`, `assert_not_null`
    - **Root Cause**: `tests/22_day25_enterprise_hardening_test.bmd` called `assert_null` and `assert_not_null`, which were missing from both `compiler.Builtins` and `vm/builtins_testing.go`.
    - **Trigger**: Running `./bramand test` on `tests/22_day25_enterprise_hardening_test.bmd:60`.
    - **Fix Summary**: Registered `assert_null` and `assert_not_null` in `compiler/builtins.go` and implemented them in `vm/builtins_testing.go`.
    - **Status**: `[FIXED]` — `tests/22_day25_enterprise_hardening_test.bmd` (20/20 pass), `vm.TestAllCompilerBuiltinsRegisteredInVM`.

77. **`[BULT-02]` `vm/builtins.go` Lacks VM-Context Helpers & Races on `programArgs`**
    - **Severity**: HIGH | **File**: `vm/builtins.go` (`15-70`) | **Symbol**: `newVMBuiltin`, `vmCheckPermission`, `vmExecuteCallable`, `programArgsMu`
    - **Root Cause**: Builtins had no uniform adapter bridging `FnVM` and legacy `Fn`; `programArgs` was read/written without a mutex.
    - **Trigger**: Concurrent VM executions accessing `args()` or calling `FnVM`-enabled builtins.
    - **Fix Summary**: Added `newVMBuiltin`, `vmCheckPermission`, and `vmExecuteCallable`, and guarded `programArgs` with `programArgsMu sync.RWMutex`.
    - **Status**: `[FIXED]` — `vm.TestAuditSEC01_NetworkAndAIPermissions`.

78. **`[BULT-03]` `vm/builtins_io.go` Global Permission Calls, Raw `Bytes` File Writes & Unbounded `exec`**
    - **Severity**: HIGH | **File**: `vm/builtins_io.go` (`23-870`) | **Symbol**: `read_file`, `write_file`, `append_file`, `exec`, `fs_walk`, `fs_glob`, `fs_temp_file`, `fs_tree`, `fs_mkdir`, `fs_stat`, etc.
    - **Root Cause**: All 17 I/O permission checks used global `CheckPermission`; `write_file`/`append_file` formatted `*object.Bytes` via `.Inspect()` instead of writing raw bytes; `exec` read `args` array unlocked and accumulated unbounded stdout/stderr memory.
    - **Trigger**: `write_file(p, bytes([0xFF, 0x00]))`, concurrent `exec` with shared args array, or huge child stdout.
    - **Fix Summary**: Migrated all 17 I/O builtins to `newVMBuiltin` + `vmCheckPermission`; added raw `*object.Bytes` writes (under `RLock`); locked `args` array and capped `exec` output via `limitedBuffer` (16 MB).
    - **Status**: `[FIXED]` — `vm.TestAuditSTD10_VM01_VM04_Builtins`, `vm.TestAuditSEC02_EvalSandboxInheritanceAndConcurrency`.

79. **`[BULT-04]` `vm/builtins_os.go` Global Permission Calls Across Process & Env Builtins**
    - **Severity**: HIGH | **File**: `vm/builtins_os.go` (`35-480`) | **Symbol**: `proc_spawn`, `os_env_all`, `os_get_env`, `os_set_env`
    - **Root Cause**: OS process and environment builtins invoked package-global `CheckPermission` instead of per-VM `vmCheckPermission`.
    - **Trigger**: Concurrent VMs with differing `AllowExec`/`AllowEnv` or `PackageContract` calling `proc_spawn`/`os_get_env`.
    - **Fix Summary**: Migrated `proc_spawn`, `os_env_all`, `os_get_env`, and `os_set_env` to `newVMBuiltin` + `vmCheckPermission`.
    - **Status**: `[FIXED]` — `vm.TestM3_Sec03_SpawnBuiltinContractPropagation`, `vm.TestAuditSEC02_EvalSandboxInheritanceAndConcurrency`.

80. **`[BULT-05]` `vm/builtins_net.go` Client Leak, Unbounded Response Body & Unlocked Container Reads**
    - **Severity**: HIGH | **File**: `vm/builtins_net.go` (`32-845`) | **Symbol**: `executeHttpRequest`, `extractNetConn`, `tcp_write`, `udp_send_to`, `http_request`
    - **Root Cause**: `executeHttpRequest` allocated a fresh `&http.Client{}` (leaking idle TCP connections/transports) and read `io.ReadAll(resp.Body)` without a cap; `headers`/`Bytes.Value` were read unlocked.
    - **Trigger**: High-volume `http_get` loops, multi-GB HTTP responses, or concurrent `tcp_write`/`http_request` with shared containers.
    - **Fix Summary**: Used a shared `http.Transport` + bounded `io.LimitReader(resp.Body, 64<<20+1)` and guarded all `Hash`/`Array`/`Bytes` reads with `RLock()`.
    - **Status**: `[FIXED]` — `vm.TestAuditSEC01_NetworkAndAIPermissions`, `vm.TestAuditSTD10_VM01_VM04_Builtins`.

81. **`[BULT-06]` `vm/builtins_ai.go` Drops VM Context in `ai_structured`, Unbounded Reads & Unlocked Maps**
    - **Severity**: HIGH | **File**: `vm/builtins_ai.go` (`20-520`) | **Symbol**: `ai_prompt`, `ai_stream`, `ai_structured`, `vector_search`
    - **Root Cause**: `ai_structured` called `promptBuiltin.Fn` directly (losing `vmCtx`), `ai_stream` called global `ExecuteCallable`, HTTP responses had no size bound, and `Hash`/`Array` configs were read unlocked.
    - **Trigger**: Calling `ai_structured`/`ai_stream` inside a contracted VM or with concurrent option hashes.
    - **Fix Summary**: Migrated `ai_prompt`, `ai_stream`, and `ai_structured` to `newVMBuiltin`, propagated `vmCtx`, bounded response reads (64 MB), and locked `Hash`/`Array` reads.
    - **Status**: `[FIXED]` — `vm.TestAuditSEC01_NetworkAndAIPermissions`.

82. **`[BULT-07]` `vm/builtins_actor.go` `Actor.Runner` Loses Executing `*VM` (`GetActiveVM() == nil`)**
    - **Severity**: CRITICAL | **File**: `vm/builtins_actor.go` (`10-65`) | **Symbol**: `actor`, `actor_spawn`
    - **Root Cause**: `Actor.Runner` invoked global `ExecuteCallable(...)` inside actor loop goroutines where `GetActiveVM() == nil`, breaking actor message handlers after `activeVM` removal.
    - **Trigger**: `actor(fn(msg) { ... })` or `actor_spawn(...)` sending messages under concurrent VMs.
    - **Fix Summary**: Migrated `actor` and `actor_spawn` to `newVMBuiltin` capturing `vmCtx` inside `Actor.Runner` -> `vmExecuteCallable(vmCtx, h, callArgs...)`.
    - **Status**: `[FIXED]` — `vm.TestActorAskAndSend`, `vm.TestActorKeyword`, `vm.TestActorSupervisionTree`.

83. **`[BULT-08]` `builtins_testing`/`builtins_bench`/`builtins_fuzz` Global State, Timer & Lock Bugs**
    - **Severity**: HIGH | **File**: `vm/builtins_testing.go`, `vm/builtins_bench.go`, `vm/builtins_fuzz.go` (`testing:135-260`, `bench:12-162`, `fuzz:67-195`) | **Symbol**: `test`, `describe`, `benchmark`, `bench`, `RunBenchmark`, `fuzz`, `RunFuzz`
    - **Root Cause**: Callback runners used global `ExecuteCallable`; `bench` had an unsynchronized timer state and ignored custom `start_timer`/`stop_timer`/`reset_timer` durations; `fuzz` read `optHash` and `corpus` arrays unlocked.
    - **Trigger**: Running `bench` with `b.reset_timer()`, concurrent `fuzz`, or `test`/`describe` under isolated VMs.
    - **Fix Summary**: Migrated all to `newVMBuiltin` + `vmExecuteCallable`, synchronized `benchmarkTimerState` and honored custom timer elapsed durations, and locked `optHash`/`arrO` in `fuzz`.
    - **Status**: `[FIXED]` — `vm.TestAuditSTD10_VM01_VM04_Builtins`.

84. **`[BULT-09]` `vm/builtins_taskgroup.go` Shares Variadic `args` Slice Across Workers & Uses Global VM**
    - **Severity**: HIGH | **File**: `vm/builtins_taskgroup.go` (`17-180`) | **Symbol**: `newTaskGroup`, `task_group`
    - **Root Cause**: `task_group.spawn` passed the shared variadic `args` backing slice directly into concurrent worker goroutines and used global `ExecuteCallable`.
    - **Trigger**: `tg.spawn(fn, a, b)` with concurrent tasks or isolated VMs.
    - **Fix Summary**: Migrated `task_group` to `newVMBuiltin` capturing `vmCtx` and copied `callArgs` per spawned task.
    - **Status**: `[FIXED]` — `vm.TestStructuredTaskGroupWaitAll`.

85. **`[BULT-10]` `vm/builtins_stream.go` Global `streamRegistry` Memory Leak & Global VM Callbacks**
    - **Severity**: HIGH | **File**: `vm/builtins_stream.go` (`20-979`) | **Symbol**: `createStreamObject`, `extractStreamInstance`, `NativeStreamBuiltinWithVM`
    - **Root Cause**: Every created reactive stream was permanently inserted into global `sync.Map` `streamRegistry` and never removed, leaking memory forever; stream operators invoked global `ExecuteCallable`.
    - **Trigger**: Creating many short-lived `stream(...)` pipelines or running streams on isolated VMs.
    - **Fix Summary**: Removed global `streamRegistry`, stored `*streamInstance` in `Hash.Internal`, and bound `vmCtx` via `newVMBuiltin` for all stream callbacks.
    - **Status**: `[FIXED]` — `tests/29_week5_reactive_streams_test.bmd` (11/11 pass).

86. **`[BULT-11]` `vm/builtins_binary.go` `struct_unpack` Ignores `binary.Read` Errors & Partial `'s'` Reads**
    - **Severity**: HIGH | **File**: `vm/builtins_binary.go` (`243-369`) | **Symbol**: `struct_unpack`
    - **Root Cause**: `struct_unpack` ignored `binary.Read` errors (producing zeroes on truncated inputs) and used `reader.Read` (which allows partial reads) instead of `io.ReadFull` for `'s'` fields.
    - **Trigger**: `struct_unpack("ii", bytes([1, 2]))` on short buffer.
    - **Fix Summary**: Checked `binary.Read` errors and used `io.ReadFull`, returning explicit `*object.Error` on truncated/short buffers, plus `Bytes.Mu.RLock()`.
    - **Status**: `[FIXED]` — `vm.TestAuditSTD10_VM01_VM04_Builtins`, `vm.TestBufferBuiltins`.

87. **`[BULT-12]` `vm/builtins_binary.go` `MsgPack` >255B Truncation & Missing `0xca`/`0xdd`/`0xdf`/Bounds Guards**
    - **Severity**: HIGH | **File**: `vm/builtins_binary.go` (`370-402, 1357-1630`) | **Symbol**: `encodeMsgPackDepth`, `decodeMsgPackDepth`, `readMsgPackBytes`
    - **Root Cause**: `encodeMsgPack` truncated >255B fallback `.Inspect()` strings with `byte(len(b))` (`str8`); `decodeMsgPack` ignored read errors, lacked `0xca` (`float32`), `0xdd` (`array32`), `0xdf` (`map32`), recursion depth caps, and allocation caps.
    - **Trigger**: MsgPack encoding strings > 255 bytes or decoding crafted/truncated MsgPack payloads with huge lengths.
    - **Fix Summary**: Used `writeMsgPackString` (`str8`/`str16`/`str32`), added `0xca`/`0xdd`/`0xdf`, checked `io.ReadFull`/`binary.Read` errors, and added depth (`64`) and allocation caps (`64MB` / `1M` elements).
    - **Status**: `[FIXED]` — `vm.TestAuditSTD10_VM01_VM04_Builtins`.

88. **`[BULT-13]` `vm/builtins_compress.go` Decompression Bombs & `tar_unpack` Zip-Slip/Symlinks**
    - **Severity**: CRITICAL | **File**: `vm/builtins_compress.go` (`21-287`) | **Symbol**: `gzip_decompress`, `zlib_decompress`, `tar_unpack`, `isSafeTarEntryPath`
    - **Root Cause**: `gzip_decompress`, `zlib_decompress`, and `tar_unpack` called unbounded `io.ReadAll`, permitting multi-GB OOM bombs; `tar_unpack` accepted `..`/absolute Zip-Slip paths and ignored symlinks/hardlinks.
    - **Trigger**: Decompressing a gzip/zlib bomb or unpacking a tar containing `../../evil` or escaping symlinks.
    - **Fix Summary**: Enforced 64 MB decompression limits via `io.LimitReader`, rejected symlinks/hardlinks, added `isSafeTarEntryPath` (`filepath.Rel`), and capped entry counts.
    - **Status**: `[FIXED]` — `vm.TestAuditSTD10_VM01_VM04_Builtins`.

89. **`[BULT-14]` `vm/builtins_crypto.go` `aes_gcm` AAD/Nonce Bugs, `random_bytes` Cap & `json_stringify` Cycle Guard**
    - **Severity**: HIGH | **File**: `vm/builtins_crypto.go` (`44-73, 325-346, 420-548`) | **Symbol**: `json_stringify`, `random_bytes`, `aes_gcm_encrypt`, `aes_gcm_decrypt`
    - **Root Cause**: `aes_gcm` ignored invalid AAD type errors and `append(nonce, ciphertext...)` mutated the caller's nonce backing slice; `random_bytes` had no allocation limit; `json_stringify` lacked cycle/depth protection on nested containers.
    - **Trigger**: `aes_gcm_encrypt` with invalid AAD or reused nonce slice, `random_bytes(1000000000)`, or `json_stringify` on cyclic array/hash.
    - **Fix Summary**: Propagated AAD errors and allocated fresh output buffers; capped `random_bytes` (16 MB); enforced depth-64/cycle detection in `json_stringify` via `bramandObjectToNative`.
    - **Status**: `[FIXED]` — `vm.TestAuditSTD10_VM01_VM04_Builtins`.

90. **`[BULT-15]` `vm/builtins_concurrency.go` Unbounded `chan` Buffer & Unbounded `sleep`**
    - **Severity**: MEDIUM | **File**: `vm/builtins_concurrency.go` (`13-95`) | **Symbol**: `chan`, `sleep`
    - **Root Cause**: `chan(N)` allowed huge/negative channel allocations (`chan(1000000000)`) causing instant OOM; `sleep(ms)` lacked upper/negative bounds.
    - **Trigger**: `chan(1000000000)` or `sleep(-10)`.
    - **Fix Summary**: Capped channel capacity (`0..1_000_000`) and clamped negative/excessive `sleep` durations safely.
    - **Status**: `[FIXED]` — `vm.TestAuditSTD10_VM01_VM04_Builtins`.

91. **`[BULT-16]` `vm/builtins_encoding.go` `csv_stringify` Unlocked `Array`/`Hash` & Nil Element Panic**
    - **Severity**: MEDIUM | **File**: `vm/builtins_encoding.go` (`105-320`) | **Symbol**: `csv_stringify`
    - **Root Cause**: `csv_stringify` read `Array.Elements` and nested `Hash.Pairs` without snapshot-unlocking and panicked if `el == nil` in custom headers or rows.
    - **Trigger**: Concurrent `csv_stringify` on mutated arrays/hashes or arrays containing nil entries.
    - **Fix Summary**: Snapshotted `Array.Elements` and `Hash.Pairs` under `RLock()` and guarded `el == nil`.
    - **Status**: `[FIXED]` — `vm.TestAuditSTD10_VM01_VM04_Builtins`.

92. **`[BULT-17]` `vm/builtins_collections.go` `getSortedHashKeys` Lock-Across-Sort & `__iter_*` Unlocked Reads**
    - **Severity**: MEDIUM | **File**: `vm/builtins_collections.go` (`13-310, 372-385`) | **Symbol**: `getSortedHashKeys`, `keys`, `__iter_len`, `__iter_key`, `__iter_val`, `__iter_item`
    - **Root Cause**: `getSortedHashKeys` held `h.Mu.RLock()` across `sort.Slice`, and `keys` returned unsorted keys while `__iter_*` read `Array`/`Hash`/`Bytes` unlocked.
    - **Trigger**: Concurrent `keys(h)` or `__iter_*` calls on shared collections.
    - **Fix Summary**: Unlocked `h.Mu.RUnlock()` before `sort.Slice` in `getSortedHashKeys`, routed `keys` through `getSortedHashKeys`, and added `Mu.RLock()` in `__iter_*`.
    - **Status**: `[FIXED]` — `vm.TestAuditSTD10_VM01_VM04_Builtins`.

93. **`[BULT-18]` `vm/builtins_math.go` & `builtins_stats.go` `big_int` Octal, `abs(MinInt64)` & `NaN`/`Inf` Casts**
    - **Severity**: HIGH | **File**: `vm/builtins_math.go`, `vm/builtins_stats.go` (`math:12-660`, `stats:10-135`) | **Symbol**: `big_int`, `big_float`, `vec`, `matrix`, `abs`, `floor`, `ceil`, `round`, `trunc`, `min`, `max`, `sum`, `mode`
    - **Root Cause**: `big_int("010")` parsed as octal `8`; `abs(MinInt64)` overflowed `int64`; `floor`/`ceil`/`round`/`trunc`/`min`/`max`/`sum`/`mode` blindly cast `NaN`/`Inf`/large floats to `int64`; `vec`/`matrix` read arrays unlocked.
    - **Trigger**: `big_int("010")`, `abs(-9223372036854775808)`, `floor(0.0/0.0)`, `max(1e30, 1)`.
    - **Fix Summary**: Defaulted `big_int` to base 10; promoted `abs(MinInt64)` to `*object.BigInt`; added `floatToIntOrError` and `numberFromFloat`; snapshotted arrays under `RLock` in `vec`/`matrix`/`stats`.
    - **Status**: `[FIXED]` — `vm.TestAuditSTD10_VM01_VM04_Builtins`.

94. **`[BULT-19]` `vm/builtins_types.go` `int`/`float`/`toFloat` BigInt/BigFloat/NaN Bugs & `bramandObjectToNative` Cycles**
    - **Severity**: HIGH | **File**: `vm/builtins_types.go` (`14-316`) | **Symbol**: `toFloat`, `bramandObjectToNative`, `int`, `float`
    - **Root Cause**: `int()`, `float()`, and `toFloat()` failed on `*object.BigInt` / `*object.BigFloat` and `int(float("NaN"))` produced garbage `int64`; `bramandObjectToNative` omitted `Tuple` and `Bytes` and crashed with stack overflow on cyclic arrays/hashes.
    - **Trigger**: `int(big_int("123"))`, `float(big_float("2.5"))`, `int(0.0/0.0)`, or `json_stringify` on cyclic/tuple structures.
    - **Fix Summary**: Added full `BigInt`/`BigFloat` conversions and `NaN`/`Inf` rejection in `int()`; added `Tuple`, `Bytes`, depth-64, and `visited` cycle checks in `bramandObjectToNativeDepth`.
    - **Status**: `[FIXED]` — `vm.TestAuditSTD10_VM01_VM04_Builtins`.

95. **`[BULT-20]` `vm/builtins_sql.go` Unclosed Quote Panic, Negative/Standalone `OFFSET`, Non-Equi JOIN, `NaN` & `NULL` Logic**
    - **Severity**: HIGH | **File**: `vm/builtins_sql.go` (`60-1175`) | **Symbol**: `ParseSQL`, `unquoteSQLString`, `ExecuteSQL`, `compareSQLValues`, `evalSQLExpr`, `ConvertBramandTables`
    - **Root Cause**: `unquoteSQLString("'")` panicked on `s[1:len(s)-1]`; negative `LIMIT`/`OFFSET` panicked, standalone `OFFSET` was mishandled and failed to break out of `WHERE`/`GROUP BY`/`HAVING`/`ORDER BY` parser loops; `JOIN ON` ignored comparison operator; `evalSQLExpr` resolved quoted strings as column names; `NULL == NULL` and finite vs `'NaN'` string comparisons falsely matched; table conversion lacked locks.
    - **Trigger**: `SELECT * FROM t WHERE name = 'role'`, `SELECT * FROM t WHERE x > 1 OFFSET 1`, `JOIN ON a.x > b.y`, `WHERE col = NULL`, `WHERE num = 'NaN'`.
    - **Fix Summary**: Guarded `unquoteSQLString`, rejected negative `LIMIT`/`OFFSET`, broke on `OFFSET` across all clause loops, evaluated `join.Comparison`, tracked `RightIsQuoted`, enforced SQL `NULL` and non-`NaN` equality rules in `compareSQLValues`, and locked `Hash`/`Array` in `ConvertBramandTables`.
    - **Status**: `[FIXED]` — `vm.TestAuditSTD09_SQLEdgeCases`, `vm.TestAuditSTD09_SQLOffsetClauseAndNaNComparison`.

96. **`[BULT-21]` `vm/builtins_term.go` `StartTermReader` 10ms Busy-Loop on `io.EOF`**
    - **Severity**: HIGH | **File**: `vm/builtins_term.go` (`33-130`) | **Symbol**: `StartTermReader`
    - **Root Cause**: When `os.Stdin.Read` returned `io.EOF` or non-transient error (`n == 0`), the reader goroutine slept 10ms and looped forever.
    - **Trigger**: Calling `read_key`/`poll_key` with closed/EOF stdin.
    - **Fix Summary**: Retried only on `EINTR`/`EAGAIN`/`EWOULDBLOCK`; exited cleanly and reset `termReaderStarted = false` on `io.EOF` or permanent errors.
    - **Status**: `[FIXED]` — `vm.TestAuditSTD07_TermReaderExitsOnEOF`.

97. **`[BULT-22]` `vm/builtins_datetime.go` Token Replacement Corruption & `datetime_test.go` Panic**
    - **Severity**: MEDIUM | **File**: `vm/builtins_datetime.go`, `vm/datetime_test.go` (`builtins_datetime.go:40-150`; `datetime_test.go:104`) | **Symbol**: `convertToLayout`, `TestDatetimeStdModule`
    - **Root Cause**: `strings.NewReplacer` replaced letters `a`/`A`/`Z` inside English words (`"at"` -> `"pmt"`); `datetime_test.go:104` unconditionally cast `duration()` result to `*object.Integer` instead of supporting `*object.Float`.
    - **Trigger**: `datetime_format(ms, "YYYY-MM-DD at HH:mm A")` or `go test ./vm -run TestDatetimeStdModule`.
    - **Fix Summary**: Replaced `strings.NewReplacer` with a longest-token layout scanner respecting `'...'` escapes and word boundaries; updated `datetime_test.go` to handle both `*object.Integer` and `*object.Float`.
    - **Status**: `[FIXED]` — `vm.TestAuditSTD08_DatetimeLayoutScannerAndYearPadding`, `vm.TestDatetimeStdModule`.

98. **`[BULT-23]` `stdlib/go_std/registry.go` Unsynchronized Global `modules` Map Race**
    - **Severity**: MEDIUM | **File**: `stdlib/go_std/registry.go` (`15-45`) | **Symbol**: `RegisterModule`, `GetModule`, `AllModules`
    - **Root Cause**: Global `modules` map was mutated and read without a mutex across concurrent VM/module initializations.
    - **Trigger**: Concurrent `RegisterModule` / `GetModule` / `AllModules` calls.
    - **Fix Summary**: Guarded `modules` with `sync.RWMutex` (`modulesMu`).
    - **Status**: `[FIXED]` — `go_std.TestRegistryConcurrentAccess` (`stdlib/go_std/registry_test.go`).

99. **`[BULT-24]` `vm/builtins_crypto.go` `csv_parse` / `base64` / `sha` / `hmac` Bounds & `jwt` Error Handling**
    - **Severity**: MEDIUM | **File**: `vm/builtins_crypto.go`, `vm/builtins_encoding.go` (`crypto:74-815`, `encoding:15-220`) | **Symbol**: `json_stringify`, `csv_stringify`, `aes_gcm_encrypt`, `aes_gcm_decrypt`
    - **Root Cause**: `csv_stringify` held locks while iterating row hashes and panicked on nil elements; `aes_gcm` shared underlying nonce slices across caller writes.
    - **Trigger**: Concurrent `csv_stringify` on array of hashes or `aes_gcm` reusing caller nonce buffer.
    - **Fix Summary**: Snapshotted rows before unlocking and allocated fresh nonce+ciphertext buffers.
    - **Status**: `[FIXED]` — `vm.TestAuditSTD10_VM01_VM04_Builtins`.

100. **`[BULT-25]` `vm/builtins_types.go` & `vm/builtins_binary.go` Signed `int64` Overflow (`offset + N`) in Buffer Builtins**
     - **Severity**: HIGH | **File**: `vm/builtins.go`, `vm/builtins_types.go`, `vm/builtins_binary.go` (`builtins.go:72-74`; `builtins_types.go:418-655`; `builtins_binary.go:1098-1350`) | **Symbol**: `inBoundsOffset`, `read_u16`/`write_u16`/`read_u32`/`write_u32`/`read_u64`/`write_u64`, `readUint16`..`writeFloat64`
     - **Root Cause**: Builtin bounds checks computed `offset + width > len(buf)`, overflowing signed `int64` to negative when `offset` was near `math.MaxInt64` and triggering Go slice bounds panics.
     - **Trigger**: Calling `read_u16(bytes(8), 9223372036854775807)` or `buf_read_f64_be(buf, 9223372036854775807)`.
     - **Fix Summary**: Centralized overflow-safe `inBoundsOffset(offset, width, length)` (`offset >= 0 && width >= 0 && length >= width && offset <= length-width`) across all typed buffer builtins in `builtins_types.go` and `builtins_binary.go`.
     - **Status**: `[FIXED]` — `vm.TestAuditWaveD_OverflowDeadlockAndContractSnapshot` (`vm/builtins_audit_test.go`).

101. **`[BULT-26]` `buf_copy` & `buf_compare` Self-Deadlock and ABBA Lock-Order Deadlock**
     - **Severity**: HIGH | **File**: `vm/builtins_binary.go` (`586-667, 926-965`) | **Symbol**: `buf_copy`, `buf_compare`
     - **Root Cause**: `buf_copy(b, b)` attempted to acquire `dst.Mu.Lock()` while already holding `src.Mu.RLock()` on the same `*object.Bytes` (instant self-deadlock), and `buf_copy(a, b)` / `buf_compare(a, b)` acquired locks on two buffers in argument order (ABBA deadlock under concurrent reversed calls).
     - **Trigger**: `buf_copy(b, b)` or concurrent `buf_compare(a, b)` vs `buf_compare(b, a)`.
     - **Fix Summary**: Snapshotted source bytes under `RLock` and released before locking destination in `buf_copy`, and used pointer-identity shortcut + snapshot comparison in `buf_compare`.
     - **Status**: `[FIXED]` — `vm.TestAuditWaveD_OverflowDeadlockAndContractSnapshot` (`vm/builtins_audit_test.go`).

---

### B.5 Pure `.bmd` Standard Library (`stdlib/bmd_std/**/*.bmd`)

100. **`[STD-01a]` `net/middleware.bmd` `auth_bearer` Rejects User Closures & Builtins**
     - **Severity**: HIGH | **File**: `stdlib/bmd_std/net/middleware.bmd` (`146` -> `140-174`) | **Symbol**: `auth_bearer`
     - **Root Cause**: Checked `type(validator_or_token) == "FUNCTION"`, rejecting user `"CLOSURE"` and native `"BUILTIN"` validators.
     - **Trigger**: `mw.auth_bearer(fn(tok, ctx) { return tok == "ok"; })`.
     - **Fix Summary**: Check `vt == "CLOSURE" || vt == "FUNCTION" || vt == "BUILTIN"`.
     - **Status**: `[FIXED]` — `tests/regression_stdlib_audit_test.bmd`.

101. **`[STD-01b]` `io/index.bmd` `pipe` Ignores Closure/Builtin Callbacks**
     - **Severity**: MEDIUM | **File**: `stdlib/bmd_std/io/index.bmd` (`196` -> `190-261`) | **Symbol**: `pipe`
     - **Root Cause**: Checked `opt_type == "FUNCTION"`, silently skipping `"CLOSURE"` and `"BUILTIN"` callbacks.
     - **Trigger**: `io.pipe(reader, writer, fn(err, n) { ... })`.
     - **Fix Summary**: Accept `"CLOSURE" || "FUNCTION" || "BUILTIN"`.
     - **Status**: `[FIXED]` — `tests/regression_stdlib_audit_test.bmd`.

102. **`[STD-01c]` `circuitbreaker/index.bmd` Omits `"BUILTIN"` in Fallback Check**
     - **Severity**: LOW | **File**: `stdlib/bmd_std/circuitbreaker/index.bmd` (`79` -> `83-119`) | **Symbol**: `run_fallback`
     - **Root Cause**: Checked `FUNCTION` and `CLOSURE` without `BUILTIN`.
     - **Trigger**: Passing a builtin function as circuitbreaker fallback.
     - **Fix Summary**: Accept `"CLOSURE" || "FUNCTION" || "BUILTIN"`.
     - **Status**: `[FIXED]` — `tests/regression_stdlib_audit_test.bmd`.

103. **`[STD-01d]` `dataframe/index.bmd` Omits `"BUILTIN"` in `add_column` Mapper Check**
     - **Severity**: LOW | **File**: `stdlib/bmd_std/dataframe/index.bmd` (`318` -> `366-392`) | **Symbol**: `DataFrame.add_column`
     - **Root Cause**: Checked `FUNCTION` and `CLOSURE` without `BUILTIN`.
     - **Trigger**: Passing a builtin mapper function to `df.add_column`.
     - **Fix Summary**: Accept `"CLOSURE" || "FUNCTION" || "BUILTIN"`.
     - **Status**: `[FIXED]` — `tests/regression_stdlib_audit_test.bmd`.

104. **`[STD-01e]` `https/server.bmd` Omits `"STRUCT"` in Router Detection**
     - **Severity**: LOW | **File**: `stdlib/bmd_std/https/server.bmd` (`85` -> `80-95`) | **Symbol**: `create_server`
     - **Root Cause**: Checked `t1 == "HASH"` without `t1 == "STRUCT"` when inspecting `.lookup`.
     - **Trigger**: Mounting a struct-typed router onto `https_server.create_server(router)`.
     - **Fix Summary**: Accept `(t1 == "HASH" || t1 == "STRUCT") && arg1["lookup"] != null`.
     - **Status**: `[FIXED]` — `tests/38_pure_bmd_dns_https_test.bmd`.

105. **`[CONC-02a]` `net/middleware.bmd` Unsynchronized `MiddlewarePipeline` & `rate_limit`**
     - **Severity**: HIGH | **File**: `stdlib/bmd_std/net/middleware.bmd` (`5-125` -> `5-139`) | **Symbol**: `MiddlewarePipeline`, `rate_limit`
     - **Root Cause**: `rate_limit` mutated `clients`/`record["count"]` and `MiddlewarePipeline.use` mutated `middlewares` concurrently across HTTP requests without a mutex.
     - **Trigger**: Concurrent HTTP requests hitting `rate_limit` or `MiddlewarePipeline`.
     - **Fix Summary**: Added `mu = mutex()` to both `MiddlewarePipeline` (snapshotting `middlewares` in `run`) and `rate_limit`.
     - **Status**: `[FIXED]` — `tests/regression_stdlib_audit_test.bmd`.

106. **`[CONC-02b]` `net/ws_room.bmd` Unsynchronized `RoomHub` Room & Client Maps**
     - **Severity**: HIGH | **File**: `stdlib/bmd_std/net/ws_room.bmd` (`5-130` -> `5-154`) | **Symbol**: `RoomHub`
     - **Root Cause**: `join`, `leave`, `leave_all`, `broadcast`, `broadcast_all`, `room_count`, `list_rooms`, `list_clients`, and `is_in_room` mutated/iterated `rooms` and `clients` without locking.
     - **Trigger**: Concurrent WebSocket room join/leave/broadcast traffic.
     - **Fix Summary**: Added `mu = mutex()` to `RoomHub` and snapshotted target connections before invoking `send`/`write` outside the lock.
     - **Status**: `[FIXED]` — `tests/37_pure_bmd_ws_test.bmd`.

107. **`[STD-02a]` `http/parser.bmd` `Content-Length` Slices by Rune Count Instead of Byte Count**
     - **Severity**: HIGH | **File**: `stdlib/bmd_std/http/parser.bmd` (`180-279` -> `226-444`) | **Symbol**: `parse_request`, `parse_response`
     - **Root Cause**: Used `len(body)` (runes) and `slice(body, 0, cl)` instead of wire byte length (`len(bytes(raw_body))`) and didn't validate numeric `Content-Length`.
     - **Trigger**: Multi-byte UTF-8 body with trailing bytes or non-numeric `Content-Length`.
     - **Fix Summary**: Converted `raw_body` to `bytes(raw_body)`, validated `type(cl) == "INTEGER" && cl >= 0`, and sliced exact wire bytes.
     - **Status**: `[FIXED]` — `tests/regression_stdlib_audit_test.bmd`.

108. **`[STD-02b]` `http/parser.bmd` `find_header_split` Uses `O(N^2)` Rune Indexing**
     - **Severity**: MEDIUM | **File**: `stdlib/bmd_std/http/parser.bmd` (`75-94` -> `75-102`) | **Symbol**: `find_header_split`
     - **Root Cause**: Indexed `text[i]` in a loop (O(N) `[]rune` conversion per step) and risked UTF-8 replacement on binary bodies.
     - **Trigger**: Parsing HTTP messages with large or binary bodies.
     - **Fix Summary**: Operated directly on `bytes(text)` scanning for `[13, 10, 13, 10]` / `[10, 10]`.
     - **Status**: `[FIXED]` — `tests/regression_stdlib_audit_test.bmd`.

109. **`[STD-02c]` `http/parser.bmd` Missing `Transfer-Encoding: chunked` Decoding**
     - **Severity**: HIGH | **File**: `stdlib/bmd_std/http/parser.bmd` (`180-279` -> `103-225, 226-444`) | **Symbol**: `parse_hex_int`, `decode_chunked_with_status`, `decode_chunked`
     - **Root Cause**: `Transfer-Encoding: chunked` was ignored, leaving raw hex chunk sizes and `\r\n` framing in `body`.
     - **Trigger**: Any HTTP/1.1 chunked response or request.
     - **Fix Summary**: Implemented RFC 7230 `parse_hex_int`, `decode_chunked_with_status`, and `decode_chunked` in `parse_request`/`parse_response`.
     - **Status**: `[FIXED]` — `tests/regression_stdlib_audit_test.bmd`.

110. **`[STD-02d]` `http/parser.bmd` Start-Line Parsing Fails on Extra Whitespace / Non-Numeric Status**
     - **Severity**: MEDIUM | **File**: `stdlib/bmd_std/http/parser.bmd` (`124-249` -> `226-444`) | **Symbol**: `parse_request`, `parse_response`
     - **Root Cause**: `split(line, " ")` preserved empty tokens on consecutive spaces and `parse_response` ignored `int(status)` failure.
     - **Trigger**: `"HTTP/1.1 ABC OK"`.
     - **Fix Summary**: Filtered empty tokens, required `>= 2` parts, and returned `null` if `type(status) != "INTEGER"`.
     - **Status**: `[FIXED]` — `tests/36_pure_bmd_http_test.bmd`.

111. **`[STD-02e]` `http/server.bmd` UTF-8 `Content-Length` Hang, Unbounded Headers & Socket Leaks**
     - **Severity**: CRITICAL | **File**: `stdlib/bmd_std/http/server.bmd` (`12-156` -> `15-204`) | **Symbol**: `handle_client_connection`
     - **Root Cause**: Checked `len(parsed["body"]) < expected_len` (runes < bytes) hanging until socket timeout; header loop had no size cap; chunked requests were unread; `tcp_close` was skipped if handler omitted `res.send()` or threw.
     - **Trigger**: POSTing `"Namaste ✦"` with `Content-Length: 11`.
     - **Fix Summary**: Added `defer` socket close, 64 KB header limit (`431`), 32 MB body limit (`413`), byte-accurate `len(bytes(body_buf))`, and chunked request body reading.
     - **Status**: `[FIXED]` — `tests/regression_stdlib_audit_test.bmd`.

112. **`[STD-02f]` `http/client.bmd` IPv6 `[::1]:port` URL Bug, Keep-Alive Hang & Header/Socket Limits**
     - **Severity**: HIGH | **File**: `stdlib/bmd_std/http/client.bmd` (`13-241` -> `13-342`) | **Symbol**: `parse_url`, `request`
     - **Root Cause**: `parse_url` split on the first `:` breaking IPv6 `[::1]:8080`; `request` ignored `Content-Length`/chunked completion, lacked header cap, and risked leaking `conn`.
     - **Trigger**: `http_client.parse_url("http://[::1]:8080/api/v1")`.
     - **Fix Summary**: Added bracketed IPv6 + `?` query parsing, `defer tcp_close(conn)`, 64 KB header cap, byte-accurate `Content-Length` + chunked completion checks, and `.header()` method.
     - **Status**: `[FIXED]` — `tests/regression_stdlib_audit_test.bmd`.

113. **`[STD-02g]` `https/client.bmd` IPv6 URL Bug, UTF-8 `Content-Length` Hang & Chunked/Header Bounds**
     - **Severity**: HIGH | **File**: `stdlib/bmd_std/https/client.bmd` (`13-261` -> `13-343`) | **Symbol**: `parse_url`, `request`
     - **Root Cause**: Same IPv6 `[::1]:port` parsing bug plus `len(split_res[1]) >= expected_len` (rune count) hanging on multi-byte UTF-8 HTTPS responses.
     - **Trigger**: `https://[::1]:8443/path` or UTF-8 HTTPS response with `Content-Length`.
     - **Fix Summary**: Fixed IPv6 URL parsing, added `defer tcp_close(conn)`, 64 KB header cap, `len(bytes(split_res[1]))`, and chunked completion detection.
     - **Status**: `[FIXED]` — `tests/regression_stdlib_audit_test.bmd`.

114. **`[STD-03a]` `ws/connection.bmd` Unsynchronized State & Dropped Early Messages (Baseline `37_pure_bmd_ws`)**
     - **Severity**: CRITICAL | **File**: `stdlib/bmd_std/ws/connection.bmd` (`6-164` -> `9-220`) | **Symbol**: `WebSocket` (`on`, `emit`, `send`, `close`, `start_reader`)
     - **Root Cause**: `ws/client.bmd` started `start_reader()` before `client.on("message", cb)` registered; early replies arriving immediately after `on_open` were dropped because `listeners["message"]` was empty, and `is_closed`/`buffer`/`listeners`/`tcp_write` were unlocked.
     - **Trigger**: `tests/37_pure_bmd_ws_test.bmd:188-195`.
     - **Fix Summary**: Added `mu`/`write_mu`, buffered early `"message"` events in `pending_messages` (cap 1024), and flushed them when `on("message", cb)` registers.
     - **Status**: `[FIXED]` — `tests/37_pure_bmd_ws_test.bmd` (16/16 pass).

115. **`[STD-03b]` `ws/connection.bmd` Missing RFC 6455 Fragmentation & Binary `payload_bytes` Preservation**
     - **Severity**: HIGH | **File**: `stdlib/bmd_std/ws/connection.bmd` (`114-161` -> `120-215`) | **Symbol**: `WebSocket.start_reader`
     - **Root Cause**: Ignored `OP_CONT` / `fin == false`, and emitted string `dec["payload"]` for `OP_BIN` instead of raw `dec["payload_bytes"]`.
     - **Trigger**: Fragmented WS messages or binary frames with non-UTF-8 bytes (`[0xFF, 0x00, 0xFE, 0x80]`).
     - **Fix Summary**: Implemented RFC 6455 `frag_active`/`frag_opcode`/`frag_buf` reassembly with interleaved control frames, `1002`/`1009` close codes, and `BYTES` preservation for `OP_BIN`.
     - **Status**: `[FIXED]` — `tests/regression_stdlib_audit_test.bmd`.

116. **`[STD-03c]` `ws/frame.bmd` Missing `fin` Param, 64-Bit MSB Check, Payload Cap & Control Validation**
     - **Severity**: HIGH | **File**: `stdlib/bmd_std/ws/frame.bmd` (`31-204` -> `34-227`) | **Symbol**: `encode_frame`, `decode_frame`
     - **Root Cause**: `encode_frame` hardcoded `FIN=1`; `decode_frame` lacked 64-bit MSB=0 check, OOM payload cap, and fragmented/>125B control-frame rejection.
     - **Trigger**: Frame with 64-bit MSB `0x80` set or fragmented ping frame.
     - **Fix Summary**: Added optional `fin = true` arg, `MAX_FRAME_PAYLOAD` (16 MB), MSB=0 validation, and control-frame validation returning `fatal: true`.
     - **Status**: `[FIXED]` — `tests/regression_stdlib_audit_test.bmd`.

117. **`[STD-03d]` `ws/server.bmd` Unsynchronized `clients`, Unbounded Handshake & Binary Leftover Corruption**
     - **Severity**: HIGH | **File**: `stdlib/bmd_std/ws/server.bmd` (`19-169` -> `7-228`) | **Symbol**: `create_server`
     - **Root Cause**: `clients` array lacked mutex protection; handshake read had no cap; leftover bytes after `\r\n\r\n` used rune `slice()`, corrupting non-UTF-8 WS frame bytes `>= 0x80`.
     - **Trigger**: Concurrent client broadcasts or pipelined masked WS frame in handshake packet.
     - **Fix Summary**: Added `clients_mu = mutex()` with snapshot iteration, `MAX_HANDSHAKE_BYTES` (64 KB), and `bytes(raw_req)` slicing.
     - **Status**: `[FIXED]` — `tests/37_pure_bmd_ws_test.bmd`.

118. **`[STD-03e]` `ws/client.bmd` IPv6 URL Bug, Missing SNI Host, Unbounded Handshake & Leftover Corruption**
     - **Severity**: HIGH | **File**: `stdlib/bmd_std/ws/client.bmd` (`14-159` -> `16-216`) | **Symbol**: `parse_ws_url`, `connect`
     - **Root Cause**: `parse_ws_url` broke on `[::1]:port`; `tls_dial` omitted SNI host; handshake read was unbounded; leftover bytes used rune `slice()`.
     - **Trigger**: `ws_client.parse_ws_url("wss://[::1]:8443/live")` or coalesced server frames.
     - **Fix Summary**: Fixed IPv6 `[host]:port` parsing, passed `parsed_url["host"]` for SNI, capped handshake reads (64 KB), and sliced on `bytes(raw_res)`.
     - **Status**: `[FIXED]` — `tests/regression_stdlib_audit_test.bmd`.

119. **`[STD-03f]` `ws/handshake.bmd` Unbounded Headers & Weak Response Validation**
     - **Severity**: MEDIUM | **File**: `stdlib/bmd_std/ws/handshake.bmd` (`51-221` -> `52-235`) | **Symbol**: `parse_handshake_request`, `parse_handshake_response`
     - **Root Cause**: No header size cap; `parse_handshake_response` ignored `Upgrade: websocket`, `Connection: Upgrade`, numeric status check, and `Sec-WebSocket-Accept` verification.
     - **Trigger**: Server returning 101 with wrong `Sec-WebSocket-Accept` or missing `Upgrade` header.
     - **Fix Summary**: Enforced `MAX_HANDSHAKE_BYTES` (64 KB), `Upgrade`/`Connection`/integer status validation, and optional `expected_client_key` verification.
     - **Status**: `[FIXED]` — `tests/regression_stdlib_audit_test.bmd`.

120. **`[STD-04a]` `dns/packet.bmd` Allows Labels > 63 Bytes & Compression Pointer Loops**
     - **Severity**: HIGH | **File**: `stdlib/bmd_std/dns/packet.bmd` (`134-245` -> `134-271`) | **Symbol**: `encode_qname`, `decode_qname`
     - **Root Cause**: `encode_qname` wrote labels `>= 64` bytes (colliding with `0xC0`/`0x40` flags); `decode_qname` accepted reserved `0x40`/`0x80` label octets and looped `max_hops` times on `0xC0 0x00` pointer loops.
     - **Trigger**: Malicious packet with `0xC0 0x00` or 64-byte DNS label.
     - **Fix Summary**: Enforced `1 <= len <= 63` and total `<= 255` in `encode_qname`; rejected `(octet & 0xC0) != 0` types, out-of-bounds offsets, and visited-offset loops in `decode_qname`.
     - **Status**: `[FIXED]` — `tests/regression_stdlib_audit_test.bmd`.

121. **`[STD-04b]` `dns/packet.bmd` Missing `NS`, `PTR`, `MX` & Multi-Chunk `TXT` Decoding/Encoding**
     - **Severity**: MEDIUM | **File**: `stdlib/bmd_std/dns/packet.bmd` (`357-549` -> `325-565`) | **Symbol**: `decode_response`, `encode_response`
     - **Root Cause**: `decode_rr` fell back to raw hex for `NS`/`PTR`/`MX` and stopped after the first `TXT` chunk.
     - **Trigger**: Decoding `NS`, `PTR`, `MX`, or >255B multi-chunk `TXT` records.
     - **Fix Summary**: Implemented `TYPE_NS`, `TYPE_PTR`, `TYPE_MX` (`preference` + `exchange`), and multi-chunk `TYPE_TXT` decoding and encoding.
     - **Status**: `[FIXED]` — `tests/regression_stdlib_audit_test.bmd`.

122. **`[STD-04c]` `dns/resolver.bmd` Missing TX-ID Check, Unsynchronized `CACHE` & `set_cache` Bug**
     - **Severity**: HIGH | **File**: `stdlib/bmd_std/dns/resolver.bmd` (`8-149` -> `12-180`) | **Symbol**: `CACHE`, `clear_cache`, `get_cache`, `set_cache`, `resolve_records`
     - **Root Cause**: `resolve_records` accepted any `decoded["id"]` (off-path spoofing), accessed `CACHE` unlocked, and `set_cache` omitted `"full_records"` breaking cache hits.
     - **Trigger**: `dns.set_cache(...)` followed by `dns.resolve_records(...)` or mismatched UDP TX-ID reply.
     - **Fix Summary**: Added `cache_mu = mutex()`, populated `"full_records"` in `set_cache`, and enforced `decoded["id"] == query_id && decoded["qr"] == 1`.
     - **Status**: `[FIXED]` — `tests/regression_stdlib_audit_test.bmd`.

123. **`[STD-05a]` `math/tensor.bmd` Missing `Tensor.div` & Shape Mismatch Guards**
     - **Severity**: HIGH | **File**: `stdlib/bmd_std/math/tensor.bmd` (`101-597` -> `47-167, 465-515`) | **Symbol**: `Tensor.div`, `add`, `sub`, `mul`, `eye`, `from_array`
     - **Root Cause**: `broadcast_div` called nonexistent `b1.div(b2)`; arithmetic methods omitted shape equality checks; `from_array` skipped ragged-row validation.
     - **Trigger**: `t1.div(t2)` or `tensor.broadcast_div(b1, b2)`.
     - **Fix Summary**: Added `_shapes_equal`, `Tensor.div` with div-by-zero guard, shape checks on `add`/`sub`/`mul`/`div`, and ragged/negative dimension checks.
     - **Status**: `[FIXED]` — `tests/regression_stdlib_audit_test.bmd`.

124. **`[STD-05b]` `math/decimal.bmd` Missing `ROUND_HALF_EVEN`, `shift < 0` Precision Loss & `-0.5` Sign Bug**
     - **Severity**: HIGH | **File**: `stdlib/bmd_std/math/decimal.bmd` (`64-147` -> `64-182`) | **Symbol**: `Decimal.div`, `Decimal.round`
     - **Root Cause**: `ROUND_HALF_EVEN` was missing; `div` truncated `num` before dividing when `shift < 0`; tie-breaking checked `quo >= 0` causing `-0.5` to round to `+1`.
     - **Trigger**: `decimal("2.5").round(0, ROUND_HALF_EVEN)`, `decimal("-0.5").round(0, ROUND_HALF_UP)`, `decimal("1.0000").div(decimal("3.0"), 1, ROUND_HALF_UP)`.
     - **Fix Summary**: Rewrote `div` and `round` using exact integer `num / den` with `twice_rem`, sign tracking, and `ROUND_HALF_EVEN`.
     - **Status**: `[FIXED]` — `tests/regression_stdlib_audit_test.bmd`.

125. **`[STD-05c]` `math/opt.bmd` Broken `root_brent` Convergence Criteria & Signed `p/q` Step Bug**
     - **Severity**: MEDIUM | **File**: `stdlib/bmd_std/math/opt.bmd` (`4-263` -> `4-274`) | **Symbol**: `root_brent`, `root_bisection`
     - **Root Cause**: Compared `abs_fb < abs_m` (y vs x), omitted `|fc| < |fb|` swap, omitted `abs()` in Brent step bounds, computed `d = p / q` instead of `abs_p / q` (causing `root_brent` to step outside the bracket when `p < 0`), and omitted machine-epsilon `tol1`.
     - **Trigger**: `opt.root_brent` on asymmetric brackets like `x^3 - 2x - 5` on `[1, 4]` or when `p < 0`.
     - **Fix Summary**: Implemented textbook Brent (`zbrent`) bounds with `abs(p)`, `abs(q)`, `abs(tol1 * q)`, `abs(e * q)`, `d = abs_p / q`, machine-epsilon `tol1`, and `|fc| < |fb|` swap.
     - **Status**: `[FIXED]` — `tests/regression_stdlib_audit_test.bmd` (`opt.root_brent never steps outside bracket when p < 0`).

126. **`[STD-05d]` `math/sparse.bmd` `csr_from_dense` Zero-Threshold & `csr_add` Dense OOM**
     - **Severity**: MEDIUM | **File**: `stdlib/bmd_std/math/sparse.bmd` (`73-175` -> `73-215`) | **Symbol**: `csr_from_dense`, `csr_add`, `CSRMatrix.matmul`
     - **Root Cause**: `csr_from_dense` dropped entries `<= 1e-12`; `csr_add` converted both sparse matrices to dense 2D arrays; `matmul` lacked empty `B` guard.
     - **Trigger**: `csr_from_dense([[1e-13]])` or adding large sparse matrices.
     - **Fix Summary**: Preserved all `val != 0.0` (with optional `zero_tol = 0.0`), rewrote `csr_add` as O(nnz(A)+nnz(B)) sparse merge, and guarded empty `B` in `matmul`.
     - **Status**: `[FIXED]` — `tests/regression_stdlib_audit_test.bmd`.

127. **`[STD-05e]` `math/calculus.bmd` Unguarded `h == 0`, `a == b` & `intervals <= 0`**
     - **Severity**: LOW | **File**: `stdlib/bmd_std/math/calculus.bmd` (`4-137` -> `4-180`) | **Symbol**: `diff`, `integrate_simpson`, `integrate_trapezoid`, `integrate_gauss`, `integrate_adaptive`
     - **Root Cause**: `h == 0` or `intervals <= 0` divided by zero; `a == b` ran full quadrature loops.
     - **Trigger**: `diff(f, 1.0, 0.0)` or `integrate_simpson(f, 3.0, 3.0, 10)`.
     - **Fix Summary**: Added `step == 0` and `intervals <= 0` panic guards and fast `0.0` return when `a == b`.
     - **Status**: `[FIXED]` — `tests/regression_stdlib_audit_test.bmd`.

128. **`[STD-05f]` `math/decomp.bmd` Empty & Singular Matrix Division-by-Zero Panics**
     - **Severity**: MEDIUM | **File**: `stdlib/bmd_std/math/decomp.bmd` (`84-443` -> `84-471`) | **Symbol**: `lu_decompose`, `qr_decompose`, `cholesky_decompose`, `solve_linear_system`
     - **Root Cause**: Empty matrices indexed `A[0]` out-of-bounds, and `solve_linear_system` divided by `U[row][row] == 0.0`.
     - **Trigger**: `decomp.solve_linear_system([[1.0, 2.0], [2.0, 4.0]], [3.0, 6.0])` or `lu_decompose([])`.
     - **Fix Summary**: Added empty/shape validation across matrix routines and returned `null` on singular pivots.
     - **Status**: `[FIXED]` — `tests/regression_stdlib_audit_test.bmd`.

129. **`[STD-06a]` `ml/autograd.bmd` Width-1 Hidden Layer Crash, `pow_val` 0-Base & Counters Race**
     - **Severity**: HIGH | **File**: `stdlib/bmd_std/ml/autograd.bmd` (`5-296` -> `8-325`) | **Symbol**: `get_next_val_id`, `pow_val`, `Neuron.call`, `Layer.call`, `MLP.call`
     - **Root Cause**: `Layer.call` returned scalar `Value` on 1-neuron layers breaking `[1, 2]` hidden layers; `pow_val` `_backward` hit `0.0 ** neg` `NaN`/`Inf`; `val_id_counter` and `ml_rng_seed` lacked mutexes.
     - **Trigger**: `ml.new_mlp(2, [1, 2]).call([0.5, -0.3])` or `ml.val(0.0).pow_val(0.0).backward()`.
     - **Fix Summary**: `Layer.call` always returns `ARRAY`, `MLP.call` unwraps final 1-element output only, `Neuron.call` wraps non-arrays, `pow_val` guards 0 base, and counters use `mutex()`.
     - **Status**: `[FIXED]` — `tests/regression_stdlib_audit_test.bmd`, `tests/13_day12_tensor_ml_test.bmd`, `tests/16_deep_qa_security_audit_test.bmd`.

130. **`[STD-07a]` `tui/input.bmd` `secret()` 100% CPU Loop, Ignored Spaces/Ctrl+C & Raw-Mode Leak**
     - **Severity**: HIGH | **File**: `stdlib/bmd_std/tui/input.bmd` (`38-98` -> `9-105`) | **Symbol**: `secret`, `ask`, `confirm`, `choose`
     - **Root Cause**: `read_key()` with 0 args spun at 100% CPU; missed `"space"` and `"ctrl_c"` token strings; omitted `defer terminal.raw_mode(false);`.
     - **Trigger**: Calling `input.secret("Password")` with spaces, Ctrl+C, or idle input.
     - **Fix Summary**: Added `defer terminal.raw_mode(false);`, `terminal.read_key(50)`, `"space"`/`"ctrl_c"`/`"ctrl_d"` handling, and `null` EOF guards.
     - **Status**: `[FIXED]` — `tests/10_tui_cli_stdlib_test.bmd`.

131. **`[STD-07b]` `tui/table.bmd` & `tui/style.bmd` Empty Headers & Negative `max_len` Truncate**
     - **Severity**: MEDIUM | **File**: `stdlib/bmd_std/tui/table.bmd`, `tui/style.bmd` (`table:52-138`, `style:31-134`) | **Symbol**: `calc_col_widths`, `render_table`, `strip_ansi`, `truncate`
     - **Root Cause**: Empty `headers` crashed on `widths[0]`; `strip_ansi(null)` failed `len()`; `truncate(s, -2, ...)` passed `-2` to `slice()`.
     - **Trigger**: `tui_table.render_table([], [], null)` or `tui_style.truncate("abcdef", -2, "...")`.
     - **Fix Summary**: Returned `""` on empty headers, coerced non-strings in `strip_ansi`, and returned `""` for `max_len <= 0` in `truncate`.
     - **Status**: `[FIXED]` — `tests/regression_stdlib_audit_test.bmd`.

132. **`[STD-08a]` `datetime/index.bmd` Integer Division Truncation & Missing 4-Digit Year Padding**
     - **Severity**: MEDIUM | **File**: `stdlib/bmd_std/datetime/index.bmd` (`58-134` -> `58-143`) | **Symbol**: `duration`, `from_ms`, `new`, `pad4`
     - **Root Cause**: Integer divisors (`1000`, `86400000`) truncated sub-unit durations; `new()` did not zero-pad years `< 1000` for RFC3339 parsing.
     - **Trigger**: `datetime.duration(1500)` or `datetime.new(476, 9, 4)`.
     - **Fix Summary**: Switched to float divisors and added `pad4(year)` in `new()`.
     - **Status**: `[FIXED]` — `tests/regression_stdlib_audit_test.bmd`.

133. **`[STD-10a]` `db/doc.bmd` `update(null)` Crash, `id_counter` Collision & Non-Atomic Persistence**
     - **Severity**: HIGH | **File**: `stdlib/bmd_std/db/doc.bmd` (`75-285` -> `75-415`) | **Symbol**: `merge_doc_fields`, `persist_docs_to_disk`, `compute_next_id_counter`, `Collection`, `DocumentDB`
     - **Root Cause**: `update(f, null)` called `keys(null)`; `load()` set `id_counter = len(docs) + 1` colliding after `remove()`; `write_file` overwrote directly; no mutex existed.
     - **Trigger**: Deleting `"items_1"`, reloading, and inserting a new doc, or calling `update(f, null)`.
     - **Fix Summary**: Guarded `null`/non-hash `update_doc`, computed `max(suffix)+1`, added `.bak` persistence, and added `mutex()` to `Collection`/`DocumentDB`.
     - **Status**: `[FIXED]` — `tests/regression_stdlib_audit_test.bmd`.

134. **`[STD-10b]` `db/kv.bmd` Unsynchronized WAL/Index & Unsafe `compact`/`clear` Writes**
     - **Severity**: HIGH | **File**: `stdlib/bmd_std/db/kv.bmd` (`18-172` -> `18-235`) | **Symbol**: `replay_wal_log`, `safe_write_wal`, `KVStore`
     - **Root Cause**: `KVStore` lacked a mutex; `compact`/`clear` truncated WAL without `.bak` fallback; `set()` mutated `index` even when WAL append failed.
     - **Trigger**: Concurrent `KVStore` operations or `compact()` failure.
     - **Fix Summary**: Added `mu = mutex()`, verified disk append before updating `index`, and added `safe_write_wal` with `.bak` recovery.
     - **Status**: `[FIXED]` — `tests/16_deep_qa_security_audit_test.bmd`.

135. **`[STD-10c]` `semaphore/index.bmd` Permit Counter vs Channel Race**
     - **Severity**: HIGH | **File**: `stdlib/bmd_std/semaphore/index.bmd` (`4-60` -> `4-75`) | **Symbol**: `new` (`acquire`, `try_acquire`, `release`, `available`)
     - **Root Cause**: Receiving from `tokens` outside `mu` before updating `current_permits` created a race window causing spurious `release() == false` and stale `available()`.
     - **Trigger**: Concurrent `acquire`/`release` across spawned tasks.
     - **Fix Summary**: Replaced split channel+counter with a single `mu`-guarded `current_permits` count and FIFO `waiters` queue of `chan(1)` handoffs.
     - **Status**: `[FIXED]` — `tests/regression_stdlib_audit_test.bmd`.

136. **`[STD-10d]` `circuitbreaker/index.bmd` Unbounded Concurrent `HALF_OPEN` Probes**
     - **Severity**: HIGH | **File**: `stdlib/bmd_std/circuitbreaker/index.bmd` (`9-166` -> `8-215`) | **Symbol**: `new` (`get_state`, `execute`)
     - **Root Cause**: Concurrent callers arriving after `reset_timeout` all saw `HALF_OPEN` and bypassed probe concurrency limits.
     - **Trigger**: Burst of concurrent `breaker.execute` calls when `reset_timeout` elapses.
     - **Fix Summary**: Performed `OPEN -> HALF_OPEN` transition and `half_open_in_flight < half_open_max_calls` admission atomically under `mu`.
     - **Status**: `[FIXED]` — `tests/regression_stdlib_audit_test.bmd`.

137. **`[STD-10e]` `retry/index.bmd` `max_attempts <= 0` Reports `attempts: 1`**
     - **Severity**: LOW | **File**: `stdlib/bmd_std/retry/index.bmd` (`33-93` -> `4-105`) | **Symbol**: `retry`
     - **Root Cause**: Initialized `attempt = 1` before checking `max_attempts`, reporting `"attempts": 1` when 0 attempts ran.
     - **Trigger**: `retry(op, { "max_attempts": 0 })`.
     - **Fix Summary**: Returned `{ "ok": false, "attempts": 0, ... }` immediately for `max_attempts <= 0` and clamped negative delays.
     - **Status**: `[FIXED]` — `tests/regression_stdlib_audit_test.bmd`.

138. **`[STD-10f]` `collections/index.bmd` Negative `n` in `drop` & `take`**
     - **Severity**: MEDIUM | **File**: `stdlib/bmd_std/collections/index.bmd` (`137-159` -> `137-170`) | **Symbol**: `take`, `drop`
     - **Root Cause**: `drop(arr, -2)` started indexing at `-2`, reading tail elements via negative indexing and duplicating items.
     - **Trigger**: `coll.drop([1, 2, 3], -2)`.
     - **Fix Summary**: Clamped negative/null `n` to `0` in `drop` and returned `[]` for `n <= 0` in `take`.
     - **Status**: `[FIXED]` — `tests/regression_stdlib_audit_test.bmd`.

139. **`[STD-10g]` `dataframe/index.bmd` Mixed-Type/`null` `sort_by` Crash & `ColumnVector` Length Mismatch**
     - **Severity**: MEDIUM | **File**: `stdlib/bmd_std/dataframe/index.bmd` (`40-231` -> `44-120, 244-287`) | **Symbol**: `_compare_df_values`, `sort_dataframe_rows`, `ColumnVector.add`, `ColumnVector.mul`
     - **Root Cause**: Direct `v1 > v2` comparisons failed on `null`/mixed types; `ColumnVector.add`/`mul` ignored mismatched vector lengths.
     - **Trigger**: `df.sort_by("v", true)` with `[10, "alpha", null]`.
     - **Fix Summary**: Implemented total-order `_compare_df_values` and vector length mismatch validation in `add`/`mul`.
     - **Status**: `[FIXED]` — `tests/regression_stdlib_audit_test.bmd`.

140. **`[STD-10h]` `strings/index.bmd` Negative `truncate`, Empty `pad_char` & `O(N^2)` `slice`**
     - **Severity**: MEDIUM | **File**: `stdlib/bmd_std/strings/index.bmd` (`17-102` -> `17-125`) | **Symbol**: `pad_left`, `pad_right`, `char_at`, `slice`, `truncate`
     - **Root Cause**: `truncate(s, -1, ...)` sliced negatively; empty/null `pad_char` failed padding; `slice`/`char_at` indexed `s[i]` in a loop (`O(N^2)`).
     - **Trigger**: `strings.truncate("hello", -1, "...")` or `strings.pad_left("x", 3, "")`.
     - **Fix Summary**: Returned `""` for `max_len <= 0` in `truncate`, normalized `pad_char`, and delegated `slice`/`char_at` to `substring`.
     - **Status**: `[FIXED]` — `tests/regression_stdlib_audit_test.bmd`.

141. **`[STD-10i]` `io/index.bmd` `BufferReader.read` Negative `max_bytes` Rewinds Cursor**
     - **Severity**: MEDIUM | **File**: `stdlib/bmd_std/io/index.bmd` (`66-78` -> `46-124`) | **Symbol**: `BufferReader.read`
     - **Root Cause**: Negative `max_bytes` mutated `offset = offset + max_bytes`, moving the read cursor backwards.
     - **Trigger**: `io.BufferReader("hello").read(-5)`.
     - **Fix Summary**: Returned empty buffer without modifying `offset` when `max_bytes == null || max_bytes <= 0`.
     - **Status**: `[FIXED]` — `tests/regression_stdlib_audit_test.bmd`.

142. **`[PARS-04/STD-COMPAT]` `process/index.bmd` `let spawn = spawn_process;` Keyword Variable**
     - **Severity**: HIGH | **File**: `stdlib/bmd_std/process/index.bmd` (`26` -> alias in `compiler/compile_statements.go:1305`) | **Symbol**: `spawn`, `spawn_process`
     - **Root Cause**: Declared `let spawn = spawn_process;` using keyword `spawn`, failing once `[PARS-04]` rejected keyword variables.
     - **Trigger**: Importing `"std/process"` after `[PARS-04]`.
     - **Fix Summary**: Removed `let spawn = spawn_process;` and exported `"spawn"` alias cleanly on `std/process` module namespace hash.
     - **Status**: `[FIXED]` — `tests/39_pure_bmd_process_ipc_test.bmd` (13/13 pass), `tests/42_week6_e2e_system_test.bmd` (9/9 pass).

---

### B.6 Package Manager, CLI, REPL & TestRunner (`pkg/`, `main.go`, `repl/`, `testrunner/`)

143. **`[PKG-01b]` `pkg/dependency.go` Unvalidated Relative Dependency Traversal & Missing Cycle Guard**
     - **Severity**: HIGH | **File**: `pkg/dependency.go` (`43-234` -> `41-310`) | **Symbol**: `Get`, `validateDepNameAndVer`
     - **Root Cause**: Transitive relative manifest dependencies lacked `fromDir` tracking, cycle detection (`A -> B -> C -> A`), and `..` path traversal checks.
     - **Trigger**: Circular `bmdpkg.json` dependencies or `name: "../../evil"` in dependency manifest.
     - **Fix Summary**: Tracked `inspectedDirs`/`visitedEdges` and validated names/versions via `validateDepNameAndVer`.
     - **Status**: `[FIXED]` — `pkg.TestPkg01_FreshTransitiveDependenciesAndCycleDetection`.

144. **`[PKG-02b]` `pkg/cache.go` `locateRecordPath` Unvalidated Path Joins**
     - **Severity**: MEDIUM | **File**: `pkg/cache.go` (`289-368` -> `292-375`) | **Symbol**: `locateRecordPath`
     - **Root Cause**: `locateRecordPath` joined `integrity.db` keys onto `tarballsDir` / `registryDir` without `..` containment validation.
     - **Trigger**: Tampered `integrity.db` key `"tarballs/../../etc/passwd"`.
     - **Fix Summary**: Added `isSafeRelativeUnder` containment check using `filepath.Rel`.
     - **Status**: `[FIXED]` — `pkg.TestPkg04_VerifyZeroRedundancyPrefixBoundary`.

145. **`[PKG-03b]` `pkg/lock.go` Unconditional `syscall.Signal(0)` Breaks Windows Cross-Compile**
     - **Severity**: HIGH | **File**: `pkg/lock.go`, `pkg/lock_unix.go`, `pkg/lock_windows.go` (`lock.go:11, 221-229` -> `lock_unix.go:11`, `lock_windows.go:12`) | **Symbol**: `isProcessAlive`
     - **Root Cause**: Unconditional Unix `syscall.Signal(0)` import failed `GOOS=windows` builds.
     - **Trigger**: `GOOS=windows GOARCH=amd64 go build ./...`.
     - **Fix Summary**: Isolated `isProcessAlive` into `lock_unix.go` (`!windows`) and `lock_windows.go` (`windows` `OpenProcess`/`GetExitCodeProcess`).
     - **Status**: `[FIXED]` — `GOOS=windows GOARCH=amd64 go build ./...`.

146. **`[PKG-04b]` `pkg/bundle.go` Missing Relative Import Resolution in External Packages & Traversal Checks**
     - **Severity**: HIGH | **File**: `pkg/bundle.go` (`100-394` -> `88-405`) | **Symbol**: `DeserializeBundle`, `ResolveBundleModule`, `ReadActiveBundleFile`, `GetBundleManifest`, `BuildBundle`
     - **Root Cause**: External packages with subdirectory entrypoints (`src/entry.bmd`) lost their directory prefix in `BuildBundle`, breaking `./helper.bmd`; `ReadActiveBundleFile` / `GetBundleManifest` lacked `..` checks; `DeserializeBundle` had unbounded decompression.
     - **Trigger**: Bundling package with `src/entry.bmd` relative import, or `ReadActiveBundleFile("embed:bundle/../../etc/passwd")`.
     - **Fix Summary**: Preserved `VirtualPath` (`normImport/relEntry`), prevented relative bundle misses from falling back globally, added `normalizeBundleKey`, and bounded `DeserializeBundle`.
     - **Status**: `[FIXED]` — `pkg.TestPkg04_BundleNestedRelativeImportsInExternalPackage`, `TestPkg04_ManifestAndPathTraversalChecks`.

147. **`[PKG-04c]` `pkg/archive.go` Zip-Slip, Escaping Symlinks, Decompression Bombs & Walk FD Leak**
     - **Severity**: CRITICAL | **File**: `pkg/archive.go` (`57-300` -> `24-490`) | **Symbol**: `extractTarReader`, `ExtractZip`, `CreateTarGz`, `validateArchiveEntryPath`
     - **Root Cause**: `stripPrefix` could become `".."` and bypass `strings.HasPrefix`; symlinks/hardlinks escaping `destDir` were ignored; decompression had no size/entry limits; `CreateTarGz` used `defer f.Close()` inside `filepath.Walk` leaking FDs.
     - **Trigger**: Tar/Zip archive with `pkgroot/../../evil.txt`, escaping symlink, or bomb payload.
     - **Fix Summary**: Added `validateArchiveEntryPath` (`filepath.Rel`), `validateArchiveLinkTarget`, `ensureNoSymlinkParent`, 64MB/256MB/10000-entry caps, and `copyFileIntoTar` closing files per iteration.
     - **Status**: `[FIXED]` — `pkg.TestPkg04_ArchiveZipSlipAndSymlinkRejection`.

148. **`[PKG-04f]` `pkg/archive.go` Tar Hardlink `Linkname` Post-`stripPrefix` Escape Bypass**
     - **Severity**: HIGH | **File**: `pkg/archive.go` (`276-305`) | **Symbol**: `extractTarReader` (`case tar.TypeLink`)
     - **Root Cause**: `tar.TypeLink` validated raw `hdr.Linkname` before applying `stripPrefix` and skipped parent symlink checks, allowing a stripped hardlink target (e.g. `pkgroot/../../etc/passwd`) to bypass containment validation.
     - **Trigger**: Extracting a `.tar.gz` with a `tar.TypeLink` entry whose `Linkname` traverses outside `destDir` after prefix stripping.
     - **Fix Summary**: Applied `validateArchiveEntryPath`, `isSafeRelativeUnder`, and `ensureNoSymlinkParent` to post-`stripPrefix` hardlink `Linkname` targets inside `extractTarReader`.
     - **Status**: `[FIXED]` — `pkg.TestPkg04_ArchiveZipSlipAndSymlinkRejection/TarGzEscapingHardlinkStripPrefix` (`pkg/pkg_audit_test.go`).

148. **`[PKG-04d]` `pkg/redundancy.go`, `manifest.go`, `resolver.go`, `installer.go` Prefix & Traversal Bugs**
     - **Severity**: HIGH | **File**: `pkg/redundancy.go`, `pkg/manifest.go`, `pkg/resolver.go`, `pkg/installer.go` (`redundancy:97-103`, `manifest:139-141`, `resolver:224-229`, `installer:180-433`) | **Symbol**: `VerifyZeroRedundancy`, `Manifest.Validate`, `ResolveRegistryPackage`, `install*`
     - **Root Cause**: `VerifyZeroRedundancy` used `strings.HasPrefix` without separator check (matching `/registry_evil`); `Manifest`/`Resolver`/`Installer` lacked `..` and containment checks.
     - **Trigger**: Sibling `/tmp/registry_evil` directory or `name: "../../evil"`.
     - **Fix Summary**: Used `filepath.Rel` boundary validation in `VerifyZeroRedundancy` and added strict `.`/`..` + containment checks in `manifest.go`, `resolver.go`, and `installer.go`.
     - **Status**: `[FIXED]` — `pkg.TestPkg04_VerifyZeroRedundancyPrefixBoundary`, `TestPkg04_ManifestAndPathTraversalChecks`.

149. **`[PKG-04e]` `main.go` Unsafe `uint64` Payload Slice Cast, Ignored `outF.Close()` & `pkg remove` Traversal**
     - **Severity**: HIGH | **File**: `main.go` (`235-389, 919-933` -> `40-440, 991-1015`) | **Symbol**: `checkEmbeddedStandalone`, `handleBuildCommand`, `handlePkgCommand`
     - **Root Cause**: `handleBuildCommand` cast `oldPayloadLen` (`uint64`) to `int` without bounds validation (panicking on corrupted footers), omitted `comp.SetCurrentFile`, ignored `outF.Close()` errors, and `pkg remove` joined unvalidated `pkgName`.
     - **Trigger**: Rebuilding corrupted binary footer or `bramand pkg remove ../../target`.
     - **Fix Summary**: Validated `uint64` payload length bounds before `int`/`int64` casts, checked `outF.Close()`, set `comp.SetCurrentFile`, and validated `pkgName` containment inside `GetRegistryDir()`.
     - **Status**: `[FIXED]` — `pkg.TestStandaloneBinaryBuildAndRun`, `pkg.TestPkg04_ManifestAndPathTraversalChecks`.

150. **`[TOOL-01]` `repl/repl.go` Ignores Parser Errors, Corrupts `NaN`/`Inf` & Panics on Nil Hash Key**
     - **Severity**: MEDIUM | **File**: `repl/repl.go` (`47-170` -> `26-180`) | **Symbol**: `Start`, `formatReplValueDepth`
     - **Root Cause**: `repl.Start` did not check `p.SyntaxErrors`/`p.Errors()`; `formatReplValueDepth` appended `.0` to `NaN`/`Inf` floats (`"NaN.0"`), held `RLock()` across recursive formatting, and panicked on `pair.Key == nil`.
     - **Trigger**: Evaluating `0.0/0.0` or syntax errors in REPL, or formatting hash with nil key.
     - **Fix Summary**: Reported parser errors before compiling, formatted `NaN`/`Inf` cleanly, snapshot-unlocked arrays/hashes, and guarded `pair.Key == nil`.
     - **Status**: `[FIXED]` — `repl.TestFormatReplValueAuditEdgeCases` (`repl/repl_audit_test.go`).

151. **`[TOOL-02]` `repl/editor.bmd` & `repl/commands.bmd` Space Splitting, Unchecked Writes & Missing Args**
     - **Severity**: MEDIUM | **File**: `repl/editor.bmd`, `repl/commands.bmd` (`editor:13-44`, `commands:58-76`) | **Symbol**: `run_editor_mode`, `execute_repl_command`
     - **Root Cause**: `editor.bmd` split on single `" "` breaking multi-space commands and ignored `write_file` errors; `commands.bmd` evaluated bare `:disasm`/`:type`/`:time` without arguments and ignored `disasm` errors.
     - **Trigger**: `:editor   out.bmd` or typing `:disasm` with no argument in REPL.
     - **Fix Summary**: Fixed whitespace trimming/slicing and `write_file` error checks in `editor.bmd`; added usage guards and `ERROR` checks in `commands.bmd`.
     - **Status**: `[FIXED]` — `repl.TestReplMultilineEscapedStringAndCommands`.

152. **`[TOOL-03]` `repl/depth.bmd` Ignores Backslash Escapes & Comments**
     - **Severity**: MEDIUM | **File**: `repl/depth.bmd` (`4-30` -> `4-72`) | **Symbol**: `count_delimiter_depth`
     - **Root Cause**: Toggled string state on `\"` and counted `{`/`}` inside `//` and `/* ... */` comments.
     - **Trigger**: Multi-line REPL input `let s = "a \" { b";` or `let x = 1; // {`.
     - **Fix Summary**: Handled `\` escapes inside strings and skipped `//` and `/* ... */` comments outside strings.
     - **Status**: `[FIXED]` — `repl.TestReplDepthEscapedQuotesAndComments`.

153. **`[TOOL-04]` `testrunner/runner.go` Ignores `-v` Flag & Corrupts CWD / Symlinks Under `go test`**
     - **Severity**: MEDIUM | **File**: `testrunner/runner.go` (`30-169` -> `31-185`) | **Symbol**: `Run`, `runSingleTestFile`
     - **Root Cause**: Hardcoded `vm.ResetTestContext(false)` ignoring `opts.Verbose`; symlinked `os.Executable()` (even `*.test` binaries) into CWD using `os.Stat` and removed relative `"./bramand"` after CWD changed; read `ctx.Cases` unlocked without `comp.SetCurrentFile`.
     - **Trigger**: Running `bramand test` vs `bramand test -v` or calling `testrunner.Run` inside `go test`.
     - **Fix Summary**: Passed `!verbose` to `ResetTestContext`, saved/restored `origCwd`, checked `os.Lstat`, skipped `.test` binaries, removed exact `createdSymlinkPath`, used `ctx.Snapshot()`, and called `comp.SetCurrentFile`.
     - **Status**: `[FIXED]` — `testrunner.TestRunnerVerboseFlagAndCwdPreservation` (`testrunner/runner_test.go`).

154. **`[TOOL-05]` `main.go` `handleBuildCommand` Omits Root `bmdpkg.json` Dependencies**
     - **Severity**: MEDIUM | **File**: `main.go` (`322-360` -> `265-435`) | **Symbol**: `handleBuildCommand`, `collectBundleDependencies`
     - **Root Cause**: `handleBuildCommand` only scanned source AST imports and ignored dependencies (and transitive deps) declared in root `bmdpkg.json`.
     - **Trigger**: `bramand build` on a project with dependencies in `bmdpkg.json`.
     - **Fix Summary**: Added `collectBundleDependencies` walking direct + transitive `bmdpkg.json` dependencies into the standalone bundle.
     - **Status**: `[FIXED]` — `pkg.TestPkg04_BundleNestedRelativeImportsInExternalPackage`.
