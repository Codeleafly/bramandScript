package vm

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"math/big"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"bramandscript/code"
	"bramandscript/compiler"
	"bramandscript/object"
)

const StackSize = 65536
const GlobalsSize = 65536
const MaxFrames = 1024

const DefaultMaxFrames = 1024
const InitialFrames = 64
const InitialStackSize = 2048
const DefaultMaxStackSize = 1048576

var True = &object.Boolean{Value: true}
var False = &object.Boolean{Value: false}
var Null = &object.Null{}

func init() {
	compiler.ComptimeEvaluator = func(bc *compiler.Bytecode) (object.Object, error) {
		sandboxVM := New(bc)
		err := sandboxVM.Run()
		if err != nil {
			return nil, err
		}
		res := sandboxVM.LastPoppedStackElem()
		if res == nil {
			res = Null
		}
		return res, nil
	}
}

type RuntimeError struct {
	Line       int
	Col        int
	Message    string
	StackTrace []object.StackFrameInfo
}

func (re *RuntimeError) Error() string {
	return re.Message
}

func (re *RuntimeError) FormatStackTrace() string {
	var sb strings.Builder
	sb.WriteString("Runtime Error: ")
	sb.WriteString(re.Message)
	if len(re.StackTrace) > 0 {
		for _, frame := range re.StackTrace {
			sb.WriteString("\n  at ")
			fn := frame.Function
			if fn == "" {
				fn = "<anonymous>"
			}
			sb.WriteString(fn)
			if frame.Line > 0 {
				sb.WriteString(fmt.Sprintf(" (line %d)", frame.Line))
			}
		}
	}
	return sb.String()
}

func (vm *VM) captureStackTrace() []object.StackFrameInfo {
	var frames []object.StackFrameInfo
	for i := vm.framesIndex - 1; i >= 0; i-- {
		f := vm.frames[i]
		if f == nil || f.cl == nil || f.cl.Fn == nil {
			continue
		}
		fnName := f.cl.Fn.Name
		if fnName == "" {
			if i == 0 {
				fnName = "<main>"
			} else {
				fnName = "<anonymous>"
			}
		}
		line := 1
		if f.ip >= 0 && f.ip < len(f.cl.Fn.SourceMap) {
			line = f.cl.Fn.SourceMap[f.ip]
		}
		frames = append(frames, object.StackFrameInfo{
			Function: fnName,
			Line:     line,
		})
	}
	return frames
}

func (vm *VM) wrapError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := err.(*RuntimeError); ok {
		return err
	}
	frame := vm.currentFrame()
	line := 1
	if frame != nil && frame.cl != nil && frame.cl.Fn != nil {
		if frame.ip >= 0 && frame.ip < len(frame.cl.Fn.SourceMap) {
			line = frame.cl.Fn.SourceMap[frame.ip]
		} else if len(frame.cl.Fn.SourceMap) > 0 {
			line = frame.cl.Fn.SourceMap[len(frame.cl.Fn.SourceMap)-1]
		}
	}
	frames := vm.captureStackTrace()
	if line == 1 && len(frames) > 0 && frames[0].Line > 1 {
		line = frames[0].Line
	}
	return &RuntimeError{Line: line, Col: 1, Message: err.Error(), StackTrace: frames}
}

// ModuleTable manages the in-memory singleton registry of loaded modules.
type ModuleTable struct {
	mu      sync.RWMutex
	modules map[string]*object.Hash
}

func NewModuleTable() *ModuleTable {
	return &ModuleTable{
		modules: make(map[string]*object.Hash),
	}
}

func (mt *ModuleTable) Register(path string, mod *object.Hash) {
	mt.mu.Lock()
	defer mt.mu.Unlock()
	mt.modules[path] = mod
}

func (mt *ModuleTable) Get(path string) (*object.Hash, bool) {
	mt.mu.RLock()
	defer mt.mu.RUnlock()
	mod, ok := mt.modules[path]
	return mod, ok
}

func (mt *ModuleTable) Count() int {
	mt.mu.RLock()
	defer mt.mu.RUnlock()
	return len(mt.modules)
}

func (mt *ModuleTable) Names() []string {
	mt.mu.RLock()
	defer mt.mu.RUnlock()
	names := make([]string, 0, len(mt.modules))
	for k := range mt.modules {
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}

type GlobalsStore struct {
	mu          sync.RWMutex
	data        []object.Object
	moduleTable *ModuleTable
}

type VM struct {
	constants []object.Object

	stack []object.Object
	sp    int // Always points to the next value. Top of stack is stack[sp-1]

	globalsStore *GlobalsStore
	globalsMu    *sync.RWMutex

	frames      []*Frame
	framesIndex int

	maxFrames    int
	maxStackSize int

	profiler *Profiler
	recorder *ExecutionRecorder

	activeContracts []*object.PackageContract
	perms           *Permissions
	permsExplicit   bool

	MaxSteps  uint64
	StepCount uint64
	Timeout   time.Duration
	StartTime time.Time
}

func (vm *VM) SetPermissions(p *Permissions) {
	if vm == nil || p == nil {
		return
	}
	vm.perms = p.clone()
	vm.permsExplicit = true
}

func (vm *VM) SetMaxSteps(steps uint64) {
	vm.MaxSteps = steps
}

func (vm *VM) SetTimeout(d time.Duration) {
	vm.Timeout = d
}

func (vm *VM) SetMaxFrames(max int) {
	vm.maxFrames = max
}

func (vm *VM) SetMaxStackSize(max int) {
	vm.maxStackSize = max
}

func (vm *VM) ModuleTable() *ModuleTable {
	if vm.globalsStore != nil {
		return vm.globalsStore.moduleTable
	}
	return nil
}

func (vm *VM) GetModule(path string) (*object.Hash, bool) {
	if vm.globalsStore != nil && vm.globalsStore.moduleTable != nil {
		return vm.globalsStore.moduleTable.Get(path)
	}
	return nil, false
}

func (vm *VM) RegisterModule(path string, mod *object.Hash) {
	if vm.globalsStore != nil && vm.globalsStore.moduleTable != nil {
		vm.globalsStore.moduleTable.Register(path, mod)
	}
}

func New(bytecode *compiler.Bytecode) *VM {
	if bytecode == nil {
		bytecode = &compiler.Bytecode{}
	}
	numLocals := bytecode.NumLocals
	if numLocals < 0 {
		numLocals = 0
	}
	if numLocals > DefaultMaxStackSize {
		numLocals = DefaultMaxStackSize
	}
	mainFn := &object.CompiledFunction{
		Name:         "<main>",
		Instructions: bytecode.Instructions,
		NumLocals:    numLocals,
		SourceMap:    bytecode.SourceMap,
	}
	mainClosure := &object.Closure{Fn: mainFn}
	mainFrame := NewFrame(mainClosure, 0)

	frames := make([]*Frame, InitialFrames)
	frames[0] = mainFrame

	stackCap := InitialStackSize
	for stackCap < numLocals {
		stackCap *= 2
	}
	if stackCap > DefaultMaxStackSize {
		stackCap = DefaultMaxStackSize
	}

	gs := &GlobalsStore{data: make([]object.Object, 1024), moduleTable: NewModuleTable()}
	return &VM{
		constants: bytecode.Constants,

		stack: make([]object.Object, stackCap),
		sp:    numLocals,

		globalsStore: gs,
		globalsMu:    &gs.mu,

		frames:        frames,
		framesIndex:   1,
		maxFrames:     DefaultMaxFrames,
		maxStackSize:  DefaultMaxStackSize,
		perms:         ClonePermissions(),
		permsExplicit: isPermissionsExplicitlyConfigured(),
	}
}

func NewWithGlobalsStore(bytecode *compiler.Bytecode, s []object.Object) *VM {
	vm := New(bytecode)
	if s == nil {
		s = make([]object.Object, 1024)
	}
	gs := &GlobalsStore{data: s, moduleTable: NewModuleTable()}
	vm.globalsStore = gs
	vm.globalsMu = &gs.mu
	return vm
}

func (vm *VM) getGlobal(index int) object.Object {
	if vm.globalsStore == nil {
		return Null
	}
	mu := vm.globalsMu
	if mu == nil {
		mu = &vm.globalsStore.mu
	}
	mu.RLock()
	defer mu.RUnlock()
	if index < 0 || index >= len(vm.globalsStore.data) {
		return Null
	}
	return vm.globalsStore.data[index]
}

func (vm *VM) setGlobal(index int, val object.Object) {
	if index < 0 {
		return
	}
	if vm.globalsStore == nil {
		gs := &GlobalsStore{data: make([]object.Object, 1024), moduleTable: NewModuleTable()}
		vm.globalsStore = gs
		vm.globalsMu = &gs.mu
	}
	mu := vm.globalsMu
	if mu == nil {
		mu = &vm.globalsStore.mu
	}
	mu.Lock()
	defer mu.Unlock()
	if index >= len(vm.globalsStore.data) {
		newCap := len(vm.globalsStore.data) * 2
		if newCap <= index {
			newCap = index + 1024
		}
		newData := make([]object.Object, newCap)
		copy(newData, vm.globalsStore.data)
		vm.globalsStore.data = newData
	}
	vm.globalsStore.data[index] = val
}

func sameObjectRef(a, b object.Object) bool {
	if a == nil || b == nil {
		return a == b
	}
	ta, tb := reflect.TypeOf(a), reflect.TypeOf(b)
	if ta != tb || !ta.Comparable() {
		return false
	}
	return a == b
}

func readFreeValue(v object.Object) object.Object {
	if cell, ok := v.(*object.Cell); ok {
		if cell == nil {
			return Null
		}
		cell.Mu.RLock()
		val := cell.Value
		cell.Mu.RUnlock()
		return val
	}
	return v
}

func writeFreeValue(free []object.Object, i int, val object.Object) {
	if cell, ok := free[i].(*object.Cell); ok {
		if cell != nil {
			cell.Mu.Lock()
			cell.Value = val
			cell.Mu.Unlock()
		}
		return
	}
	free[i] = val
}

func syncInstanceIn(cl *object.Closure) []object.Object {
	if cl == nil || cl.Instance == nil || cl.Fn == nil || len(cl.Fn.FreeNames) == 0 {
		return nil
	}
	n := len(cl.Fn.FreeNames)
	if n > len(cl.Free) {
		n = len(cl.Free)
	}
	snap := make([]object.Object, n)
	cl.Instance.Mu.RLock()
	for i := 0; i < n; i++ {
		k := (&object.String{Value: cl.Fn.FreeNames[i]}).HashKey()
		if p, ok := cl.Instance.Pairs[k]; ok {
			val := p.Value
			if mCl, isCl := val.(*object.Closure); isCl && mCl.Fn != nil && mCl.Fn.IsMethod && mCl.Instance != cl.Instance {
				val = &object.Closure{Fn: mCl.Fn, Free: mCl.Free, Instance: cl.Instance}
			}
			writeFreeValue(cl.Free, i, val)
			snap[i] = val
		} else {
			snap[i] = readFreeValue(cl.Free[i])
		}
	}
	cl.Instance.Mu.RUnlock()
	return snap
}

func (vm *VM) flushInstanceBeforeNestedCall(caller *Frame) {
	if caller == nil || caller.cl == nil || caller.cl.Instance == nil || caller.cl.Fn == nil || len(caller.cl.Fn.FreeNames) == 0 {
		return
	}
	cl := caller.cl
	n := len(cl.Fn.FreeNames)
	if n > len(cl.Free) {
		n = len(cl.Free)
	}
	cl.Instance.Mu.Lock()
	for i := 0; i < n; i++ {
		strObj := &object.String{Value: cl.Fn.FreeNames[i]}
		hk := strObj.HashKey()
		if _, exists := cl.Instance.Pairs[hk]; exists {
			nowVal := readFreeValue(cl.Free[i])
			if caller.freeEntry == nil || i >= len(caller.freeEntry) || !sameObjectRef(nowVal, caller.freeEntry[i]) {
				cl.Instance.Pairs[hk] = object.HashPair{Key: strObj, Value: nowVal}
				if caller.freeEntry != nil && i < len(caller.freeEntry) {
					caller.freeEntry[i] = nowVal
				}
			}
		}
	}
	cl.Instance.Mu.Unlock()
}

func (vm *VM) syncInstanceOut(frame *Frame) {
	if frame == nil || frame.cl == nil || frame.cl.Instance == nil || frame.cl.Fn == nil || len(frame.cl.Fn.FreeNames) == 0 {
		return
	}
	cl := frame.cl
	n := len(cl.Fn.FreeNames)
	if n > len(cl.Free) {
		n = len(cl.Free)
	}
	cl.Instance.Mu.Lock()
	for i := 0; i < n; i++ {
		strObj := &object.String{Value: cl.Fn.FreeNames[i]}
		hk := strObj.HashKey()
		if _, exists := cl.Instance.Pairs[hk]; exists {
			nowVal := readFreeValue(cl.Free[i])
			if frame.freeEntry == nil || i >= len(frame.freeEntry) || !sameObjectRef(nowVal, frame.freeEntry[i]) {
				cl.Instance.Pairs[hk] = object.HashPair{Key: strObj, Value: nowVal}
			}
		}
	}
	cl.Instance.Mu.Unlock()
}

func (vm *VM) refreshCallerInstance(caller *Frame) {
	if caller == nil || caller.cl == nil || caller.cl.Instance == nil || caller.cl.Fn == nil || len(caller.cl.Fn.FreeNames) == 0 {
		return
	}
	cl := caller.cl
	n := len(cl.Fn.FreeNames)
	if n > len(cl.Free) {
		n = len(cl.Free)
	}
	cl.Instance.Mu.RLock()
	for i := 0; i < n; i++ {
		nowVal := readFreeValue(cl.Free[i])
		if caller.freeEntry == nil || i >= len(caller.freeEntry) || sameObjectRef(nowVal, caller.freeEntry[i]) {
			k := (&object.String{Value: cl.Fn.FreeNames[i]}).HashKey()
			if p, ok := cl.Instance.Pairs[k]; ok {
				val := p.Value
				if mCl, isCl := val.(*object.Closure); isCl && mCl.Fn != nil && mCl.Fn.IsMethod && mCl.Instance != cl.Instance {
					val = &object.Closure{Fn: mCl.Fn, Free: mCl.Free, Instance: cl.Instance}
				}
				writeFreeValue(cl.Free, i, val)
				if caller.freeEntry != nil && i < len(caller.freeEntry) {
					caller.freeEntry[i] = val
				}
			}
		}
	}
	cl.Instance.Mu.RUnlock()
}

func (vm *VM) runDefers(frame *Frame) {
	if frame == nil || len(frame.defers) == 0 {
		return
	}
	defers := frame.defers
	frame.defers = nil
	for i := len(defers) - 1; i >= 0; i-- {
		vm.flushInstanceBeforeNestedCall(frame)
		d := defers[i]
		_, _ = vm.ExecuteCallable(d.Callee, d.Args...)
		vm.refreshCallerInstance(frame)
	}
}

func (vm *VM) handleException(errObj object.Object) bool {
	if e, ok := errObj.(*object.Error); ok && len(e.StackTrace) == 0 {
		e.StackTrace = vm.captureStackTrace()
	}
	oldSP := vm.sp
	for vm.framesIndex > 0 {
		frame := vm.currentFrame()
		if len(frame.handlers) > 0 {
			handler, _ := frame.PopHandler()
			for i := handler.SP; i < oldSP && i < len(vm.stack); i++ {
				vm.stack[i] = nil
			}
			if len(vm.activeContracts) > handler.ContractDepth {
				vm.activeContracts = vm.activeContracts[:handler.ContractDepth]
			}
			vm.sp = handler.SP
			if err := vm.push(errObj); err != nil {
				return false
			}
			frame.ip = handler.CatchIP - 1
			vm.refreshCallerInstance(frame)
			return true
		}
		if vm.framesIndex > 1 {
			unwound := vm.popFrame()
			vm.runDefers(unwound)
			vm.syncInstanceOut(unwound)
			if unwound != nil && len(vm.activeContracts) > unwound.contractDepth {
				vm.activeContracts = vm.activeContracts[:unwound.contractDepth]
			}
			if vm.framesIndex > 0 {
				vm.refreshCallerInstance(vm.currentFrame())
			}
		} else {
			break
		}
	}
	if vm.framesIndex == 1 && vm.frames[0] != nil {
		mainFrame := vm.frames[0]
		vm.runDefers(mainFrame)
		vm.syncInstanceOut(mainFrame)
		if len(vm.activeContracts) > mainFrame.contractDepth {
			vm.activeContracts = vm.activeContracts[:mainFrame.contractDepth]
		}
	}
	return false
}

// CollectVMContracts returns a deduplicated snapshot of all PackageContracts
// active on the VM (both activeContracts and call stack frames).
func (vm *VM) CollectVMContracts() []*object.PackageContract {
	if vm == nil {
		return nil
	}
	var contracts []*object.PackageContract
	seen := make(map[*object.PackageContract]bool)
	for _, c := range vm.activeContracts {
		if c != nil && !seen[c] {
			seen[c] = true
			contracts = append(contracts, c)
		}
	}
	for i := 0; i < vm.framesIndex && i < len(vm.frames); i++ {
		f := vm.frames[i]
		if f != nil && f.contract != nil && !seen[f.contract] {
			seen[f.contract] = true
			contracts = append(contracts, f.contract)
		}
	}
	return contracts
}

// CollectVMContracts returns a deduplicated snapshot of all active and frame PackageContracts on vm.
func CollectVMContracts(vm *VM) []*object.PackageContract {
	return vm.CollectVMContracts()
}

// SnapshotExecutionContext creates a goroutine-safe execution context VM inheriting
// globals, constants, cloned permissions, limits, and all active + frame PackageContracts
// so callbacks and spawned workers never race on the parent VM's frames or activeContracts.
func (vm *VM) SnapshotExecutionContext() *VM {
	if vm == nil {
		return New(&compiler.Bytecode{})
	}
	return &VM{
		constants:       vm.constants,
		globalsStore:    vm.globalsStore,
		globalsMu:       vm.globalsMu,
		maxFrames:       vm.maxFrames,
		maxStackSize:    vm.maxStackSize,
		profiler:        vm.profiler,
		activeContracts: vm.CollectVMContracts(),
		perms:           vm.perms.clone(),
		permsExplicit:   vm.permsExplicit,
		MaxSteps:        vm.MaxSteps,
		Timeout:         vm.Timeout,
		StartTime:       vm.StartTime,
	}
}

func (vm *VM) newChildVMSafe(cl *object.Closure, args []object.Object) (*VM, error) {
	if cl == nil || cl.Fn == nil {
		return nil, fmt.Errorf("cannot spawn nil closure")
	}
	if len(args) > cl.Fn.NumParameters {
		return nil, fmt.Errorf("wrong number of arguments: want=%d, got=%d", cl.Fn.NumParameters, len(args))
	}

	childFree := make([]object.Object, len(cl.Free))
	copy(childFree, cl.Free)
	childCl := &object.Closure{
		Fn:       cl.Fn,
		Free:     childFree,
		Instance: cl.Instance,
	}

	entrySnap := syncInstanceIn(childCl)

	maxStack := vm.maxStackSize
	if maxStack <= 0 {
		maxStack = DefaultMaxStackSize
	}
	needed := cl.Fn.NumLocals
	if needed < cl.Fn.NumParameters {
		needed = cl.Fn.NumParameters
	}
	if needed < len(args) {
		needed = len(args)
	}
	if needed > maxStack {
		return nil, fmt.Errorf("stack overflow: maximum stack size of %d exceeded", maxStack)
	}
	stackCap := InitialStackSize
	for stackCap < needed {
		stackCap *= 2
	}
	if stackCap > maxStack {
		stackCap = maxStack
	}
	childStack := make([]object.Object, stackCap)
	for i, arg := range args {
		childStack[i] = arg
	}
	for i := len(args); i < cl.Fn.NumParameters; i++ {
		childStack[i] = Null
	}

	contracts := vm.CollectVMContracts()

	childFrames := make([]*Frame, InitialFrames)
	frame := NewFrame(childCl, 0)
	frame.freeEntry = entrySnap
	frame.contractDepth = len(contracts)
	childFrames[0] = frame

	return &VM{
		constants:       vm.constants,
		stack:           childStack,
		sp:              needed,
		globalsStore:    vm.globalsStore,
		globalsMu:       vm.globalsMu,
		frames:          childFrames,
		framesIndex:     1,
		maxFrames:       vm.maxFrames,
		maxStackSize:    vm.maxStackSize,
		profiler:        vm.profiler,
		activeContracts: contracts,
		perms:           vm.perms.clone(),
		permsExplicit:   vm.permsExplicit,
		MaxSteps:        vm.MaxSteps,
		Timeout:         vm.Timeout,
		StartTime:       vm.StartTime,
	}, nil
}

func (vm *VM) newChildVM(cl *object.Closure, args []object.Object) *VM {
	child, _ := vm.newChildVMSafe(cl, args)
	return child
}

var activeVM atomic.Pointer[VM]

func SetActiveVM(vm *VM) {
	activeVM.Store(vm)
}

func GetActiveVM() *VM {
	return activeVM.Load()
}

func (vm *VM) checkPackageContracts(perm PermissionType) error {
	checkOne := func(c *object.PackageContract) error {
		if c == nil {
			return nil
		}
		switch perm {
		case PermRun:
			if !c.Subprocess {
				return fmt.Errorf("SecurityError: Package '%s' violated supply-chain permission contract: process execution is undeclared (subprocess: false in bmdpkg.json)", c.PackageName)
			}
		case PermNet:
			if !c.Network {
				return fmt.Errorf("SecurityError: Package '%s' violated supply-chain permission contract: network access is undeclared (network: false in bmdpkg.json)", c.PackageName)
			}
		case PermWrite:
			if !c.FilesystemWrite {
				return fmt.Errorf("SecurityError: Package '%s' violated supply-chain permission contract: filesystem write access is undeclared (filesystem_write: false in bmdpkg.json)", c.PackageName)
			}
		case PermRead:
			if !c.FilesystemRead {
				return fmt.Errorf("SecurityError: Package '%s' violated supply-chain permission contract: filesystem read access is undeclared (filesystem_read: false in bmdpkg.json)", c.PackageName)
			}
		}
		return nil
	}

	// 1. Check active contracts (for top-level module code currently initializing)
	for i := len(vm.activeContracts) - 1; i >= 0; i-- {
		if err := checkOne(vm.activeContracts[i]); err != nil {
			return err
		}
	}

	// 2. Check call stack frames
	for i := vm.framesIndex - 1; i >= 0; i-- {
		frame := vm.frames[i]
		if frame != nil && frame.contract != nil {
			if err := checkOne(frame.contract); err != nil {
				return err
			}
		}
	}

	return nil
}

func (vm *VM) ExecuteCallable(callable object.Object, args ...object.Object) (object.Object, error) {
	if vm == nil {
		return ExecuteCallable(callable, args...)
	}
	if callable == nil {
		return nil, fmt.Errorf("object is not callable: null")
	}

	if h, ok := callable.(*object.Hash); ok {
		h.Mu.RLock()
		callPair, hasCall := h.Pairs[(&object.String{Value: "__call__"}).HashKey()]
		h.Mu.RUnlock()
		if !hasCall || callPair.Value == nil {
			return nil, fmt.Errorf("object is not callable: %s", callable.Type())
		}
		switch target := callPair.Value.(type) {
		case *object.Closure:
			callable = &object.Closure{Fn: target.Fn, Free: target.Free, Instance: h}
		case *object.Builtin:
			callable = target
		default:
			return nil, fmt.Errorf("object is not callable: %s", callable.Type())
		}
	}

	switch fn := callable.(type) {
	case *object.Builtin:
		res := vm.callBuiltinDirect(fn, args...)
		if errObj, isErr := res.(*object.Error); isErr && errObj.Fatal {
			return nil, fmt.Errorf("%s", errObj.Message)
		}
		if res == nil {
			return Null, nil
		}
		return res, nil
	case *object.Closure:
		if fn.Fn == nil {
			return nil, fmt.Errorf("cannot call closure with nil function")
		}
		if len(args) > fn.Fn.NumParameters {
			return nil, fmt.Errorf("wrong number of arguments: want=%d, got=%d", fn.Fn.NumParameters, len(args))
		}
		if fn.Fn.IsAsync {
			paddedArgs := make([]object.Object, fn.Fn.NumParameters)
			copy(paddedArgs, args)
			for i := len(args); i < fn.Fn.NumParameters; i++ {
				paddedArgs[i] = Null
			}
			childVM, err := vm.newChildVMSafe(fn, paddedArgs)
			if err != nil {
				return nil, err
			}
			fut := object.NewFuture()
			go func(cvm *VM, future *object.Future) {
				if err := cvm.Run(); err != nil {
					future.Reject(err)
					return
				}
				res := cvm.LastPoppedStackElem()
				if res == nil {
					res = Null
				}
				future.Resolve(res)
			}(childVM, fut)
			return fut, nil
		}

		childVM, err := vm.newChildVMSafe(fn, args)
		if err != nil {
			return nil, err
		}
		if err := childVM.Run(); err != nil {
			return nil, err
		}
		res := childVM.LastPoppedStackElem()
		if res == nil {
			return Null, nil
		}
		return res, nil
	default:
		return nil, fmt.Errorf("object is not callable: %s", callable.Type())
	}
}

func ExecuteCallable(callable object.Object, args ...object.Object) (object.Object, error) {
	if active := GetActiveVM(); active != nil {
		return active.ExecuteCallable(callable, args...)
	}
	ephemeral := New(&compiler.Bytecode{})
	return ephemeral.ExecuteCallable(callable, args...)
}

func (vm *VM) currentFrame() *Frame {
	return vm.frames[vm.framesIndex-1]
}

func (vm *VM) pushFrame(f *Frame) error {
	limit := vm.maxFrames
	if limit <= 0 {
		limit = DefaultMaxFrames
	}
	if vm.framesIndex >= limit {
		return fmt.Errorf("stack overflow: maximum call stack size of %d frames exceeded", limit)
	}
	if vm.framesIndex >= len(vm.frames) {
		newCap := len(vm.frames) * 2
		if newCap > limit {
			newCap = limit
		}
		newFrames := make([]*Frame, newCap)
		copy(newFrames, vm.frames)
		vm.frames = newFrames
	}
	vm.frames[vm.framesIndex] = f
	vm.framesIndex++
	return nil
}

func (vm *VM) popFrame() *Frame {
	vm.framesIndex--
	return vm.frames[vm.framesIndex]
}

func (vm *VM) executeReturnValue(returnValue object.Object) error {
	if cell, ok := returnValue.(*object.Cell); ok {
		cell.Mu.RLock()
		returnValue = cell.Value
		cell.Mu.RUnlock()
		if returnValue == nil {
			returnValue = Null
		}
	}

	frame := vm.popFrame()
	vm.runDefers(frame)
	vm.syncInstanceOut(frame)
	if frame != nil && len(vm.activeContracts) > frame.contractDepth {
		vm.activeContracts = vm.activeContracts[:frame.contractDepth]
	}

	if vm.framesIndex == 0 {
		for i := frame.basePointer; i < vm.sp && i < len(vm.stack); i++ {
			vm.stack[i] = nil
		}
		vm.sp = 0
		vm.stack[0] = returnValue
		return nil
	}
	for i := frame.basePointer; i < vm.sp && i < len(vm.stack); i++ {
		vm.stack[i] = nil
	}
	vm.sp = frame.basePointer - 1

	if err := vm.push(returnValue); err != nil {
		return err
	}
	vm.refreshCallerInstance(vm.currentFrame())
	return nil
}

func (vm *VM) StackTop() object.Object {
	if vm.sp <= 0 || vm.sp > len(vm.stack) {
		return nil
	}
	return vm.stack[vm.sp-1]
}

func (vm *VM) LastPoppedStackElem() object.Object {
	if vm == nil || vm.sp < 0 || vm.sp >= len(vm.stack) {
		return nil
	}
	return vm.stack[vm.sp]
}

func (vm *VM) ensureStack(needed int) error {
	limit := vm.maxStackSize
	if limit <= 0 {
		limit = DefaultMaxStackSize
	}
	if needed > limit {
		return fmt.Errorf("stack overflow: maximum stack size of %d exceeded", limit)
	}
	if needed > len(vm.stack) {
		newCap := len(vm.stack) * 2
		if newCap == 0 {
			newCap = InitialStackSize
		}
		for newCap < needed {
			newCap *= 2
		}
		if newCap > limit {
			newCap = limit
		}
		newStack := make([]object.Object, newCap)
		copy(newStack, vm.stack)
		vm.stack = newStack
	}
	return nil
}

func (vm *VM) push(o object.Object) error {
	limit := vm.maxStackSize
	if limit <= 0 {
		limit = DefaultMaxStackSize
	}
	if vm.sp >= limit {
		return fmt.Errorf("stack overflow: maximum stack size of %d exceeded", limit)
	}
	if vm.sp >= len(vm.stack) {
		newCap := len(vm.stack) * 2
		if newCap > limit {
			newCap = limit
		}
		newStack := make([]object.Object, newCap)
		copy(newStack, vm.stack)
		vm.stack = newStack
	}

	vm.stack[vm.sp] = o
	vm.sp++

	return nil
}

func (vm *VM) pop() object.Object {
	if vm.sp <= 0 {
		return Null
	}
	o := vm.stack[vm.sp-1]
	vm.sp--
	return o
}

func (vm *VM) Run() error {
	if vm.Timeout > 0 && vm.StartTime.IsZero() {
		vm.StartTime = time.Now()
	}
	err := vm.runLoop()
	if err != nil {
		return vm.wrapError(err)
	}
	return nil
}

func (vm *VM) RunProfiled() (*ProfileReport, error) {
	vm.profiler = NewProfiler()
	vm.profiler.StartTime = time.Now()
	err := vm.Run()
	vm.profiler.EndTime = time.Now()
	report := vm.profiler.GenerateReport()
	return report, err
}

func (vm *VM) RunRecorded(sourceFile string) (*ExecutionTrace, error) {
	vm.recorder = NewExecutionRecorder(sourceFile)
	err := vm.Run()
	return vm.recorder.Trace, err
}

func (vm *VM) runLoop() error {
	var ip int
	var ins code.Instructions
	var op code.Opcode

	for vm.framesIndex > 0 && vm.currentFrame().ip < len(vm.currentFrame().Instructions())-1 {
		if vm.MaxSteps > 0 {
			vm.StepCount++
			if vm.StepCount > vm.MaxSteps {
				return fmt.Errorf("execution step limit exceeded (%d steps)", vm.MaxSteps)
			}
		}
		if vm.Timeout > 0 {
			if time.Since(vm.StartTime) > vm.Timeout {
				return fmt.Errorf("execution timeout exceeded (%v)", vm.Timeout)
			}
		}

		vm.currentFrame().ip++

		ip = vm.currentFrame().ip
		ins = vm.currentFrame().Instructions()
		op = code.Opcode(ins[ip])

		var t0 time.Time
		if vm.profiler != nil {
			t0 = time.Now()
		}

		if vm.recorder != nil {
			vm.recorder.RecordStep(vm, op, ip)
		}

		switch op {
		case code.OpConstant:
			if ip+8 >= len(ins) {
				return fmt.Errorf("truncated OpConstant at ip=%d", ip)
			}
			constIndex := binary.BigEndian.Uint64(ins[ip+1:])
			vm.currentFrame().ip += 8
			if constIndex >= uint64(len(vm.constants)) {
				return fmt.Errorf("constant index out of bounds: %d", constIndex)
			}

			err := vm.push(vm.constants[constIndex])
			if err != nil {
				if vm.handleException(&object.Error{Message: err.Error()}) {
					if vm.profiler != nil {
						vm.profiler.RecordOpcode(op, time.Since(t0))
					}
					continue
				}
				return err
			}

		case code.OpPop:
			vm.pop()

		case code.OpAdd, code.OpSub, code.OpMul, code.OpDiv, code.OpMod, code.OpPow,
			code.OpBitAnd, code.OpBitOr, code.OpBitXor, code.OpShiftLeft, code.OpShiftRight:
			err := vm.executeBinaryOperation(op)
			if err != nil {
				if vm.handleException(&object.Error{Message: err.Error()}) {
					if vm.profiler != nil {
						vm.profiler.RecordOpcode(op, time.Since(t0))
					}
					continue
				}
				return err
			}

		case code.OpTrue:
			err := vm.push(True)
			if err != nil {
				if vm.handleException(&object.Error{Message: err.Error()}) {
					if vm.profiler != nil {
						vm.profiler.RecordOpcode(op, time.Since(t0))
					}
					continue
				}
				return err
			}

		case code.OpFalse:
			err := vm.push(False)
			if err != nil {
				if vm.handleException(&object.Error{Message: err.Error()}) {
					if vm.profiler != nil {
						vm.profiler.RecordOpcode(op, time.Since(t0))
					}
					continue
				}
				return err
			}

		case code.OpNull:
			err := vm.push(Null)
			if err != nil {
				if vm.handleException(&object.Error{Message: err.Error()}) {
					if vm.profiler != nil {
						vm.profiler.RecordOpcode(op, time.Since(t0))
					}
					continue
				}
				return err
			}

		case code.OpEqual, code.OpNotEqual, code.OpGreaterThan, code.OpGreaterThanEqual:
			err := vm.executeComparison(op)
			if err != nil {
				if vm.handleException(&object.Error{Message: err.Error()}) {
					if vm.profiler != nil {
						vm.profiler.RecordOpcode(op, time.Since(t0))
					}
					continue
				}
				return err
			}

		case code.OpMinus:
			err := vm.executeMinusOperator()
			if err != nil {
				if vm.handleException(&object.Error{Message: err.Error()}) {
					if vm.profiler != nil {
						vm.profiler.RecordOpcode(op, time.Since(t0))
					}
					continue
				}
				return err
			}

		case code.OpBang:
			err := vm.executeBangOperator()
			if err != nil {
				if vm.handleException(&object.Error{Message: err.Error()}) {
					if vm.profiler != nil {
						vm.profiler.RecordOpcode(op, time.Since(t0))
					}
					continue
				}
				return err
			}

		case code.OpBitNot:
			err := vm.executeBitNotOperator()
			if err != nil {
				if vm.handleException(&object.Error{Message: err.Error()}) {
					if vm.profiler != nil {
						vm.profiler.RecordOpcode(op, time.Since(t0))
					}
					continue
				}
				return err
			}

		case code.OpAnd:
			if vm.sp < 2 {
				return fmt.Errorf("stack underflow on OpAnd")
			}
			right := vm.pop()
			left := vm.pop()
			if err := vm.push(nativeBoolToBooleanObject(isTruthy(left) && isTruthy(right))); err != nil {
				return err
			}

		case code.OpOr:
			if vm.sp < 2 {
				return fmt.Errorf("stack underflow on OpOr")
			}
			right := vm.pop()
			left := vm.pop()
			if err := vm.push(nativeBoolToBooleanObject(isTruthy(left) || isTruthy(right))); err != nil {
				return err
			}

		case code.OpJump:
			if ip+8 >= len(ins) {
				return fmt.Errorf("truncated OpJump at ip=%d", ip)
			}
			uPos := binary.BigEndian.Uint64(ins[ip+1:])
			if uPos > uint64(len(ins)) {
				return fmt.Errorf("jump target out of bounds: %d", uPos)
			}
			vm.currentFrame().ip = int(uPos) - 1

		case code.OpJumpNotTruthy:
			if ip+8 >= len(ins) {
				return fmt.Errorf("truncated OpJumpNotTruthy at ip=%d", ip)
			}
			uPos := binary.BigEndian.Uint64(ins[ip+1:])
			vm.currentFrame().ip += 8

			condition := vm.pop()
			if !isTruthy(condition) {
				if uPos > uint64(len(ins)) {
					return fmt.Errorf("jump target out of bounds: %d", uPos)
				}
				vm.currentFrame().ip = int(uPos) - 1
			}

		case code.OpJumpTruthy:
			if ip+8 >= len(ins) {
				return fmt.Errorf("truncated OpJumpTruthy at ip=%d", ip)
			}
			uPos := binary.BigEndian.Uint64(ins[ip+1:])
			vm.currentFrame().ip += 8

			condition := vm.pop()
			if isTruthy(condition) {
				if uPos > uint64(len(ins)) {
					return fmt.Errorf("jump target out of bounds: %d", uPos)
				}
				vm.currentFrame().ip = int(uPos) - 1
			}

		case code.OpJumpNotNull:
			if ip+8 >= len(ins) {
				return fmt.Errorf("truncated OpJumpNotNull at ip=%d", ip)
			}
			uPos := binary.BigEndian.Uint64(ins[ip+1:])
			vm.currentFrame().ip += 8

			condition := vm.pop()
			if condition != Null && condition != nil {
				if uPos > uint64(len(ins)) {
					return fmt.Errorf("jump target out of bounds: %d", uPos)
				}
				vm.currentFrame().ip = int(uPos) - 1
			}

		case code.OpJumpNull:
			if ip+8 >= len(ins) {
				return fmt.Errorf("truncated OpJumpNull at ip=%d", ip)
			}
			uPos := binary.BigEndian.Uint64(ins[ip+1:])
			vm.currentFrame().ip += 8

			condition := vm.pop()
			if condition == Null || condition == nil {
				if uPos > uint64(len(ins)) {
					return fmt.Errorf("jump target out of bounds: %d", uPos)
				}
				vm.currentFrame().ip = int(uPos) - 1
			}

		case code.OpDup:
			if vm.sp == 0 {
				return fmt.Errorf("stack underflow on dup")
			}
			err := vm.push(vm.stack[vm.sp-1])
			if err != nil {
				if vm.handleException(&object.Error{Message: err.Error()}) {
					if vm.profiler != nil {
						vm.profiler.RecordOpcode(op, time.Since(t0))
					}
					continue
				}
				return err
			}

		case code.OpSetGlobal:
			if ip+8 >= len(ins) {
				return fmt.Errorf("truncated OpSetGlobal at ip=%d", ip)
			}
			uIdx := binary.BigEndian.Uint64(ins[ip+1:])
			vm.currentFrame().ip += 8
			if uIdx > uint64(GlobalsSize*16) {
				return fmt.Errorf("global index out of bounds: %d", uIdx)
			}
			vm.setGlobal(int(uIdx), vm.pop())

		case code.OpGetGlobal:
			if ip+8 >= len(ins) {
				return fmt.Errorf("truncated OpGetGlobal at ip=%d", ip)
			}
			uIdx := binary.BigEndian.Uint64(ins[ip+1:])
			vm.currentFrame().ip += 8

			var val object.Object = Null
			if uIdx <= uint64(GlobalsSize*16) {
				val = vm.getGlobal(int(uIdx))
			}
			if val == nil {
				val = Null
			}
			err := vm.push(val)
			if err != nil {
				if vm.handleException(&object.Error{Message: err.Error()}) {
					if vm.profiler != nil {
						vm.profiler.RecordOpcode(op, time.Since(t0))
					}
					continue
				}
				return err
			}

		case code.OpPushHandler:
			if ip+8 >= len(ins) {
				return fmt.Errorf("truncated OpPushHandler at ip=%d", ip)
			}
			uPos := binary.BigEndian.Uint64(ins[ip+1:])
			vm.currentFrame().ip += 8
			if uPos > uint64(len(ins)) {
				return fmt.Errorf("exception handler target out of bounds: %d", uPos)
			}
			vm.currentFrame().PushHandlerWithContractDepth(int(uPos), vm.sp, len(vm.activeContracts))

		case code.OpPopHandler:
			vm.currentFrame().PopHandler()

		case code.OpThrow:
			val := vm.pop()
			if val == nil {
				val = Null
			}
			if !vm.handleException(val) {
				return fmt.Errorf("%s", val.Inspect())
			}
			if vm.profiler != nil {
				vm.profiler.RecordOpcode(op, time.Since(t0))
			}
			continue

		case code.OpDefer:
			if ip+2 >= len(ins) {
				return fmt.Errorf("truncated OpDefer at ip=%d", ip)
			}
			numArgs := int(binary.BigEndian.Uint16(ins[ip+1:]))
			vm.currentFrame().ip += 2
			if vm.sp < numArgs+1 {
				return fmt.Errorf("stack underflow on OpDefer")
			}
			args := make([]object.Object, numArgs)
			for i := numArgs - 1; i >= 0; i-- {
				args[i] = vm.pop()
			}
			callee := vm.pop()
			vm.currentFrame().PushDefer(DeferredCall{
				Callee: callee,
				Args:   args,
			})

		case code.OpSpread:
			val := vm.pop()
			err := vm.push(&object.SpreadWrapper{Value: val})
			if err != nil {
				return err
			}

		case code.OpModule:
			if ip+8 >= len(ins) {
				return fmt.Errorf("truncated OpModule at ip=%d", ip)
			}
			constIdx := binary.BigEndian.Uint64(ins[ip+1:])
			vm.currentFrame().ip += 8
			if constIdx >= uint64(len(vm.constants)) {
				return fmt.Errorf("module constant index out of bounds: %d", constIdx)
			}

			pathObj := vm.constants[constIdx]
			modPath := ""
			if s, ok := pathObj.(*object.String); ok {
				modPath = s.Value
			}

			if vm.sp > 0 {
				top := vm.stack[vm.sp-1]
				if h, ok := top.(*object.Hash); ok {
					h.ReadOnly = true
					if modPath != "" && vm.globalsStore != nil && vm.globalsStore.moduleTable != nil {
						vm.globalsStore.moduleTable.Register(modPath, h)
					}
				}
			}

		case code.OpEnterPackage:
			if ip+8 >= len(ins) {
				return fmt.Errorf("truncated OpEnterPackage at ip=%d", ip)
			}
			constIdx := binary.BigEndian.Uint64(ins[ip+1:])
			vm.currentFrame().ip += 8
			if constIdx >= uint64(len(vm.constants)) {
				return fmt.Errorf("package contract constant index out of bounds: %d", constIdx)
			}

			contractObj := vm.constants[constIdx]
			if c, ok := contractObj.(*object.PackageContract); ok {
				vm.activeContracts = append(vm.activeContracts, c)
			}

		case code.OpLeavePackage:
			if len(vm.activeContracts) > 0 {
				vm.activeContracts = vm.activeContracts[:len(vm.activeContracts)-1]
			}

		case code.OpDefLocal:
			if ip+2 >= len(ins) {
				return fmt.Errorf("truncated OpDefLocal at ip=%d", ip)
			}
			localIndex := int(binary.BigEndian.Uint16(ins[ip+1:]))
			vm.currentFrame().ip += 2

			frame := vm.currentFrame()
			slot := frame.basePointer + localIndex
			if err := vm.ensureStack(slot + 1); err != nil {
				return err
			}
			vm.stack[slot] = vm.pop()

		case code.OpSetLocal:
			if ip+2 >= len(ins) {
				return fmt.Errorf("truncated OpSetLocal at ip=%d", ip)
			}
			localIndex := int(binary.BigEndian.Uint16(ins[ip+1:]))
			vm.currentFrame().ip += 2

			frame := vm.currentFrame()
			slot := frame.basePointer + localIndex
			if err := vm.ensureStack(slot + 1); err != nil {
				return err
			}
			val := vm.pop()
			if cell, ok := vm.stack[slot].(*object.Cell); ok {
				cell.Mu.Lock()
				cell.Value = val
				cell.Mu.Unlock()
			} else {
				vm.stack[slot] = val
			}

		case code.OpGetLocal:
			if ip+2 >= len(ins) {
				return fmt.Errorf("truncated OpGetLocal at ip=%d", ip)
			}
			localIndex := int(binary.BigEndian.Uint16(ins[ip+1:]))
			vm.currentFrame().ip += 2

			frame := vm.currentFrame()
			slot := frame.basePointer + localIndex
			if slot < 0 || slot >= len(vm.stack) {
				return fmt.Errorf("local variable slot out of bounds: %d", slot)
			}
			val := vm.stack[slot]
			if cell, ok := val.(*object.Cell); ok {
				cell.Mu.RLock()
				val = cell.Value
				cell.Mu.RUnlock()
			}
			if val == nil {
				val = Null
			}
			err := vm.push(val)
			if err != nil {
				if vm.handleException(&object.Error{Message: err.Error()}) {
					if vm.profiler != nil {
						vm.profiler.RecordOpcode(op, time.Since(t0))
					}
					continue
				}
				return err
			}

		case code.OpGetLocalCell:
			if ip+2 >= len(ins) {
				return fmt.Errorf("truncated OpGetLocalCell at ip=%d", ip)
			}
			localIndex := int(binary.BigEndian.Uint16(ins[ip+1:]))
			vm.currentFrame().ip += 2

			frame := vm.currentFrame()
			slot := frame.basePointer + localIndex
			if err := vm.ensureStack(slot + 1); err != nil {
				return err
			}
			val := vm.stack[slot]
			cell, isCell := val.(*object.Cell)
			if !isCell {
				if val == nil {
					val = Null
				}
				cell = &object.Cell{Value: val}
				vm.stack[slot] = cell
			}
			err := vm.push(cell)
			if err != nil {
				return err
			}

		case code.OpArray:
			if ip+2 >= len(ins) {
				return fmt.Errorf("truncated OpArray at ip=%d", ip)
			}
			numElements := int(binary.BigEndian.Uint16(ins[ip+1:]))
			vm.currentFrame().ip += 2
			if vm.sp < numElements {
				return fmt.Errorf("stack underflow on OpArray")
			}

			array := vm.buildArray(vm.sp-numElements, vm.sp)
			vm.sp = vm.sp - numElements

			err := vm.push(array)
			if err != nil {
				return err
			}

		case code.OpTuple:
			if ip+2 >= len(ins) {
				return fmt.Errorf("truncated OpTuple at ip=%d", ip)
			}
			numElements := int(binary.BigEndian.Uint16(ins[ip+1:]))
			vm.currentFrame().ip += 2
			if vm.sp < numElements {
				return fmt.Errorf("stack underflow on OpTuple")
			}

			tuple := vm.buildTuple(vm.sp-numElements, vm.sp)
			vm.sp = vm.sp - numElements

			err := vm.push(tuple)
			if err != nil {
				return err
			}

		case code.OpAwait:
			val := vm.pop()
			switch v := val.(type) {
			case *object.Future:
				res, err := v.Await()
				if err != nil {
					if vm.handleException(&object.Error{Message: err.Error()}) {
						if vm.profiler != nil {
							vm.profiler.RecordOpcode(op, time.Since(t0))
						}
						continue
					}
					return err
				}
				if res == nil {
					res = Null
				}
				err = vm.push(res)
				if err != nil {
					return err
				}
			case *object.Channel:
				res, ok := v.Recv()
				if !ok || res == nil {
					res = Null
				}
				err := vm.push(res)
				if err != nil {
					return err
				}
			default:
				err := vm.push(val)
				if err != nil {
					return err
				}
			}

		case code.OpHash:
			if ip+2 >= len(ins) {
				return fmt.Errorf("truncated OpHash at ip=%d", ip)
			}
			numElements := int(binary.BigEndian.Uint16(ins[ip+1:]))
			vm.currentFrame().ip += 2
			if vm.sp < numElements {
				return fmt.Errorf("stack underflow on OpHash")
			}

			hash, err := vm.buildHash(vm.sp-numElements, vm.sp)
			if err != nil {
				if vm.handleException(&object.Error{Message: err.Error()}) {
					if vm.profiler != nil {
						vm.profiler.RecordOpcode(op, time.Since(t0))
					}
					continue
				}
				return err
			}
			vm.sp = vm.sp - numElements

			err = vm.push(hash)
			if err != nil {
				if vm.handleException(&object.Error{Message: err.Error()}) {
					if vm.profiler != nil {
						vm.profiler.RecordOpcode(op, time.Since(t0))
					}
					continue
				}
				return err
			}

		case code.OpIndex:
			if vm.sp < 2 {
				return fmt.Errorf("stack underflow on OpIndex")
			}
			index := vm.pop()
			left := vm.pop()

			err := vm.executeIndexExpression(left, index)
			if err != nil {
				if vm.handleException(&object.Error{Message: err.Error()}) {
					if vm.profiler != nil {
						vm.profiler.RecordOpcode(op, time.Since(t0))
					}
					continue
				}
				return err
			}

		case code.OpSetIndex:
			if vm.sp < 3 {
				return fmt.Errorf("stack underflow on OpSetIndex")
			}
			value := vm.pop()
			index := vm.pop()
			left := vm.pop()

			err := vm.executeSetIndex(left, index, value)
			if err != nil {
				if vm.handleException(&object.Error{Message: err.Error()}) {
					if vm.profiler != nil {
						vm.profiler.RecordOpcode(op, time.Since(t0))
					}
					continue
				}
				return err
			}

		case code.OpCall:
			if ip+1 >= len(ins) {
				return fmt.Errorf("truncated OpCall at ip=%d", ip)
			}
			numArgs := int(ins[ip+1])
			vm.currentFrame().ip += 1

			err := vm.executeCall(numArgs)
			if err != nil {
				if vm.handleException(&object.Error{Message: err.Error()}) {
					if vm.profiler != nil {
						vm.profiler.RecordOpcode(op, time.Since(t0))
					}
					continue
				}
				return err
			}

		case code.OpCallSpread:
			err := vm.executeCallSpread()
			if err != nil {
				if vm.handleException(&object.Error{Message: err.Error()}) {
					if vm.profiler != nil {
						vm.profiler.RecordOpcode(op, time.Since(t0))
					}
					continue
				}
				return err
			}

		case code.OpReturnValue:
			returnValue := vm.pop()
			err := vm.executeReturnValue(returnValue)
			if err != nil {
				return err
			}
			if vm.framesIndex == 0 {
				if vm.profiler != nil {
					vm.profiler.RecordOpcode(op, time.Since(t0))
				}
				return nil
			}

		case code.OpTryPropagate:
			val := vm.pop()
			switch v := val.(type) {
			case *object.Result:
				if v.IsOk {
					err := vm.push(v.Value)
					if err != nil {
						return err
					}
				} else {
					err := vm.executeReturnValue(v)
					if err != nil {
						return err
					}
					if vm.framesIndex == 0 {
						if vm.profiler != nil {
							vm.profiler.RecordOpcode(op, time.Since(t0))
						}
						return nil
					}
				}
			case *object.Option:
				if v.HasValue {
					err := vm.push(v.Value)
					if err != nil {
						return err
					}
				} else {
					err := vm.executeReturnValue(v)
					if err != nil {
						return err
					}
					if vm.framesIndex == 0 {
						if vm.profiler != nil {
							vm.profiler.RecordOpcode(op, time.Since(t0))
						}
						return nil
					}
				}
			case *object.Error:
				err := vm.executeReturnValue(v)
				if err != nil {
					return err
				}
				if vm.framesIndex == 0 {
					if vm.profiler != nil {
						vm.profiler.RecordOpcode(op, time.Since(t0))
					}
					return nil
				}
			default:
				err := vm.push(val)
				if err != nil {
					return err
				}
			}

		case code.OpReturn:
			frame := vm.popFrame()
			vm.runDefers(frame)
			vm.syncInstanceOut(frame)
			if frame != nil && len(vm.activeContracts) > frame.contractDepth {
				vm.activeContracts = vm.activeContracts[:frame.contractDepth]
			}
			if vm.framesIndex == 0 {
				for i := frame.basePointer; i < vm.sp && i < len(vm.stack); i++ {
					vm.stack[i] = nil
				}
				vm.sp = 0
				vm.stack[0] = Null
				if vm.profiler != nil {
					vm.profiler.RecordOpcode(op, time.Since(t0))
				}
				return nil
			}
			for i := frame.basePointer; i < vm.sp && i < len(vm.stack); i++ {
				vm.stack[i] = nil
			}
			vm.sp = frame.basePointer - 1

			err := vm.push(Null)
			if err != nil {
				return err
			}
			vm.refreshCallerInstance(vm.currentFrame())

		case code.OpSpawn:
			if ip+1 >= len(ins) {
				return fmt.Errorf("truncated OpSpawn at ip=%d", ip)
			}
			numArgs := int(ins[ip+1])
			vm.currentFrame().ip += 1
			if vm.sp < 1+numArgs {
				return fmt.Errorf("stack underflow on OpSpawn")
			}

			callee := vm.stack[vm.sp-1-numArgs]
			args := make([]object.Object, numArgs)
			copy(args, vm.stack[vm.sp-numArgs:vm.sp])
			vm.sp = vm.sp - 1 - numArgs

			if err := vm.executeSpawn(callee, args); err != nil {
				if vm.handleException(&object.Error{Message: err.Error()}) {
					if vm.profiler != nil {
						vm.profiler.RecordOpcode(op, time.Since(t0))
					}
					continue
				}
				return err
			}

		case code.OpSpawnSpread:
			if vm.sp < 2 {
				return fmt.Errorf("stack underflow on OpSpawnSpread")
			}
			argsObj := vm.pop()
			callee := vm.pop()
			argsArr, ok := argsObj.(*object.Array)
			if !ok {
				if pushErr := vm.push(Null); pushErr != nil {
					return pushErr
				}
				err := fmt.Errorf("spread spawn expected ARRAY of arguments, got %s", argsObj.Type())
				if vm.handleException(&object.Error{Message: err.Error()}) {
					if vm.profiler != nil {
						vm.profiler.RecordOpcode(op, time.Since(t0))
					}
					continue
				}
				return err
			}
			argsArr.Mu.RLock()
			args := make([]object.Object, len(argsArr.Elements))
			copy(args, argsArr.Elements)
			argsArr.Mu.RUnlock()

			if err := vm.executeSpawn(callee, args); err != nil {
				if vm.handleException(&object.Error{Message: err.Error()}) {
					if vm.profiler != nil {
						vm.profiler.RecordOpcode(op, time.Since(t0))
					}
					continue
				}
				return err
			}

		case code.OpSend:
			if vm.sp < 2 {
				return fmt.Errorf("stack underflow on OpSend")
			}
			val := vm.pop()
			chObj := vm.pop()

			channel, ok := chObj.(*object.Channel)
			if !ok {
				err := fmt.Errorf("send operator <- requires CHANNEL, got %s", chObj.Type())
				if vm.handleException(&object.Error{Message: err.Error()}) {
					if vm.profiler != nil {
						vm.profiler.RecordOpcode(op, time.Since(t0))
					}
					continue
				}
				return err
			}
			err := channel.Send(val)
			if err != nil {
				if vm.handleException(&object.Error{Message: err.Error()}) {
					if vm.profiler != nil {
						vm.profiler.RecordOpcode(op, time.Since(t0))
					}
					continue
				}
				return err
			}
			err = vm.push(Null)
			if err != nil {
				if vm.handleException(&object.Error{Message: err.Error()}) {
					if vm.profiler != nil {
						vm.profiler.RecordOpcode(op, time.Since(t0))
					}
					continue
				}
				return err
			}

		case code.OpReceive:
			if vm.sp < 1 {
				return fmt.Errorf("stack underflow on OpReceive")
			}
			chObj := vm.pop()

			channel, ok := chObj.(*object.Channel)
			if !ok {
				err := fmt.Errorf("receive operator <- requires CHANNEL, got %s", chObj.Type())
				if vm.handleException(&object.Error{Message: err.Error()}) {
					if vm.profiler != nil {
						vm.profiler.RecordOpcode(op, time.Since(t0))
					}
					continue
				}
				return err
			}
			val, _ := channel.Recv()
			if val == nil {
				val = Null
			}
			err := vm.push(val)
			if err != nil {
				if vm.handleException(&object.Error{Message: err.Error()}) {
					if vm.profiler != nil {
						vm.profiler.RecordOpcode(op, time.Since(t0))
					}
					continue
				}
				return err
			}

		case code.OpGetBuiltin:
			if ip+2 >= len(ins) {
				return fmt.Errorf("truncated OpGetBuiltin at ip=%d", ip)
			}
			builtinIndex := int(binary.BigEndian.Uint16(ins[ip+1:]))
			vm.currentFrame().ip += 2
			if builtinIndex < 0 || builtinIndex >= len(compiler.Builtins) {
				return fmt.Errorf("builtin index out of bounds: %d", builtinIndex)
			}

			definition := compiler.Builtins[builtinIndex]
			builtin := getBuiltinByName(definition.Name)
			if builtin == nil {
				return fmt.Errorf("unregistered builtin: %s", definition.Name)
			}
			err := vm.push(builtin)
			if err != nil {
				return err
			}

		case code.OpClosure:
			if ip+9 >= len(ins) {
				return fmt.Errorf("truncated OpClosure at ip=%d", ip)
			}
			uConstIdx := binary.BigEndian.Uint64(ins[ip+1:])
			numFree := int(ins[ip+9])
			vm.currentFrame().ip += 9
			if uConstIdx >= uint64(len(vm.constants)) {
				return fmt.Errorf("closure constant index out of bounds: %d", uConstIdx)
			}

			err := vm.pushClosure(int(uConstIdx), numFree)
			if err != nil {
				if vm.handleException(&object.Error{Message: err.Error()}) {
					if vm.profiler != nil {
						vm.profiler.RecordOpcode(op, time.Since(t0))
					}
					continue
				}
				return err
			}

		case code.OpGetFree:
			if ip+1 >= len(ins) {
				return fmt.Errorf("truncated OpGetFree at ip=%d", ip)
			}
			freeIndex := int(ins[ip+1])
			vm.currentFrame().ip += 1

			currentClosure := vm.currentFrame().cl
			if currentClosure == nil || freeIndex < 0 || freeIndex >= len(currentClosure.Free) {
				return fmt.Errorf("free variable index out of bounds: %d", freeIndex)
			}
			val := currentClosure.Free[freeIndex]
			if cell, ok := val.(*object.Cell); ok {
				cell.Mu.RLock()
				val = cell.Value
				cell.Mu.RUnlock()
			}
			if val == nil {
				val = Null
			}
			err := vm.push(val)
			if err != nil {
				return err
			}

		case code.OpSetFree:
			if ip+1 >= len(ins) {
				return fmt.Errorf("truncated OpSetFree at ip=%d", ip)
			}
			freeIndex := int(ins[ip+1])
			vm.currentFrame().ip += 1

			currentClosure := vm.currentFrame().cl
			if currentClosure == nil || freeIndex < 0 || freeIndex >= len(currentClosure.Free) {
				return fmt.Errorf("free variable index out of bounds: %d", freeIndex)
			}
			val := vm.pop()
			if cell, ok := currentClosure.Free[freeIndex].(*object.Cell); ok {
				cell.Mu.Lock()
				cell.Value = val
				cell.Mu.Unlock()
			} else {
				currentClosure.Free[freeIndex] = val
			}

		case code.OpGetFreeCell:
			if ip+1 >= len(ins) {
				return fmt.Errorf("truncated OpGetFreeCell at ip=%d", ip)
			}
			freeIndex := int(ins[ip+1])
			vm.currentFrame().ip += 1

			currentClosure := vm.currentFrame().cl
			if currentClosure == nil || freeIndex < 0 || freeIndex >= len(currentClosure.Free) {
				return fmt.Errorf("free variable cell index out of bounds: %d", freeIndex)
			}
			cellObj := currentClosure.Free[freeIndex]
			if cellObj == nil {
				cellObj = &object.Cell{Value: Null}
				currentClosure.Free[freeIndex] = cellObj
			}
			err := vm.push(cellObj)
			if err != nil {
				return err
			}

		case code.OpCurrentClosure:
			currentClosure := vm.currentFrame().cl
			err := vm.push(currentClosure)
			if err != nil {
				return err
			}
		}

		if vm.profiler != nil {
			vm.profiler.RecordOpcode(op, time.Since(t0))
		}
	}

	if vm.framesIndex > 0 {
		vm.runDefers(vm.frames[0])
		vm.syncInstanceOut(vm.frames[0])
	}

	return nil
}

func ObjectsEqual(left, right object.Object) bool {
	return objectsEqualDepth(left, right, 0)
}

func bigFloatCmpSafe(a, b *big.Float) (eq bool) {
	if a == nil || b == nil {
		return a == b
	}
	defer func() {
		if recover() != nil {
			eq = false
		}
	}()
	return a.Cmp(b) == 0
}

func objectsEqualDepth(left, right object.Object, depth int) bool {
	if depth > 64 {
		return false
	}
	if left == right {
		if f, ok := left.(*object.Float); ok && math.IsNaN(f.Value) {
			return false
		}
		return true
	}
	if left == nil || right == nil {
		return left == right
	}
	if left.Type() != right.Type() {
		if isNumericType(left.Type()) && isNumericType(right.Type()) {
			if lf, ok := left.(*object.Float); ok && math.IsNaN(lf.Value) {
				return false
			}
			if rf, ok := right.(*object.Float); ok && math.IsNaN(rf.Value) {
				return false
			}
			if l, ok := left.(*object.Integer); ok {
				switch r := right.(type) {
				case *object.BigInt:
					return r.Value != nil && r.Value.Cmp(big.NewInt(l.Value)) == 0
				case *object.Float:
					return float64(l.Value) == r.Value
				}
			}
			if l, ok := left.(*object.BigInt); ok {
				if r, ok := right.(*object.Integer); ok {
					return l.Value != nil && l.Value.Cmp(big.NewInt(r.Value)) == 0
				}
			}
			if l, ok := left.(*object.Float); ok {
				if r, ok := right.(*object.Integer); ok {
					return l.Value == float64(r.Value)
				}
			}
			lf, ok1 := toBigFloat(left)
			rf, ok2 := toBigFloat(right)
			if !ok1 || !ok2 {
				return false
			}
			return bigFloatCmpSafe(lf, rf)
		}
		if l, ok := left.(*object.Vector); ok {
			if r, ok := right.(*object.Array); ok {
				r.Mu.RLock()
				rElems := make([]object.Object, len(r.Elements))
				copy(rElems, r.Elements)
				r.Mu.RUnlock()
				if len(l.Elements) != len(rElems) {
					return false
				}
				for i := range l.Elements {
					if !objectsEqualDepth(&object.Float{Value: l.Elements[i]}, rElems[i], depth+1) {
						return false
					}
				}
				return true
			}
		}
		if l, ok := left.(*object.Array); ok {
			if r, ok := right.(*object.Vector); ok {
				l.Mu.RLock()
				lElems := make([]object.Object, len(l.Elements))
				copy(lElems, l.Elements)
				l.Mu.RUnlock()
				if len(lElems) != len(r.Elements) {
					return false
				}
				for i := range lElems {
					if !objectsEqualDepth(lElems[i], &object.Float{Value: r.Elements[i]}, depth+1) {
						return false
					}
				}
				return true
			}
		}
		return false
	}
	switch l := left.(type) {
	case *object.Vector:
		r := right.(*object.Vector)
		if len(l.Elements) != len(r.Elements) {
			return false
		}
		for i := range l.Elements {
			if l.Elements[i] != r.Elements[i] {
				return false
			}
		}
		return true
	case *object.Matrix:
		r := right.(*object.Matrix)
		if l.Rows != r.Rows || l.Cols != r.Cols {
			return false
		}
		for i := 0; i < l.Rows; i++ {
			for j := 0; j < l.Cols; j++ {
				if l.Data[i][j] != r.Data[i][j] {
					return false
				}
			}
		}
		return true
	case *object.Integer:
		return l.Value == right.(*object.Integer).Value
	case *object.Float:
		return l.Value == right.(*object.Float).Value
	case *object.Boolean:
		return l.Value == right.(*object.Boolean).Value
	case *object.String:
		return l.Value == right.(*object.String).Value
	case *object.Null:
		return true
	case *object.BigInt:
		r := right.(*object.BigInt)
		if l.Value == nil || r.Value == nil {
			return l.Value == r.Value
		}
		return l.Value.Cmp(r.Value) == 0
	case *object.BigFloat:
		return bigFloatCmpSafe(l.Value, right.(*object.BigFloat).Value)
	case *object.Bytes:
		r := right.(*object.Bytes)
		if l == r {
			return true
		}
		l.Mu.RLock()
		lb := make([]byte, len(l.Value))
		copy(lb, l.Value)
		l.Mu.RUnlock()

		r.Mu.RLock()
		rb := make([]byte, len(r.Value))
		copy(rb, r.Value)
		r.Mu.RUnlock()
		return bytes.Equal(lb, rb)
	case *object.Array:
		r := right.(*object.Array)
		if l == r {
			return true
		}
		l.Mu.RLock()
		lElems := make([]object.Object, len(l.Elements))
		copy(lElems, l.Elements)
		l.Mu.RUnlock()

		r.Mu.RLock()
		rElems := make([]object.Object, len(r.Elements))
		copy(rElems, r.Elements)
		r.Mu.RUnlock()

		if len(lElems) != len(rElems) {
			return false
		}
		for i := range lElems {
			if !objectsEqualDepth(lElems[i], rElems[i], depth+1) {
				return false
			}
		}
		return true
	case *object.Tuple:
		r := right.(*object.Tuple)
		if l == r {
			return true
		}
		if len(l.Elements) != len(r.Elements) {
			return false
		}
		for i := range l.Elements {
			if !objectsEqualDepth(l.Elements[i], r.Elements[i], depth+1) {
				return false
			}
		}
		return true
	case *object.Result:
		r := right.(*object.Result)
		if l.IsOk != r.IsOk {
			return false
		}
		if l.IsOk {
			return objectsEqualDepth(l.Value, r.Value, depth+1)
		}
		return objectsEqualDepth(l.Err, r.Err, depth+1)
	case *object.Option:
		r := right.(*object.Option)
		if l.HasValue != r.HasValue {
			return false
		}
		if l.HasValue {
			return objectsEqualDepth(l.Value, r.Value, depth+1)
		}
		return true
	case *object.Hash:
		r := right.(*object.Hash)
		if l == r {
			return true
		}
		l.Mu.RLock()
		lPairs := make(map[object.HashKey]object.HashPair, len(l.Pairs))
		for k, v := range l.Pairs {
			lPairs[k] = v
		}
		l.Mu.RUnlock()

		r.Mu.RLock()
		rPairs := make(map[object.HashKey]object.HashPair, len(r.Pairs))
		for k, v := range r.Pairs {
			rPairs[k] = v
		}
		r.Mu.RUnlock()

		if len(lPairs) != len(rPairs) {
			return false
		}
		for k, pair := range lPairs {
			rPair, ok := rPairs[k]
			if !ok {
				return false
			}
			if !objectsEqualDepth(pair.Value, rPair.Value, depth+1) {
				return false
			}
		}
		return true
	case *object.Error:
		return l.Message == right.(*object.Error).Message
	case *object.Builtin:
		r := right.(*object.Builtin)
		return l == r
	default:
		// Reference/handle types (Channel, Closure, Mutex, WaitGroup, Sockets, etc.) use pointer identity.
		return left == right
	}
}

func isTruthy(obj object.Object) bool {
	if obj == nil {
		return false
	}
	switch obj := obj.(type) {
	case *object.Boolean:
		return obj.Value
	case *object.Null:
		return false
	case *object.Integer:
		return obj.Value != 0
	case *object.Float:
		return obj.Value != 0.0
	case *object.String:
		return obj.Value != ""
	case *object.Bytes:
		obj.Mu.RLock()
		defer obj.Mu.RUnlock()
		return len(obj.Value) > 0
	case *object.BigInt:
		return obj.Value != nil && obj.Value.Sign() != 0
	case *object.BigFloat:
		return obj.Value != nil && obj.Value.Sign() != 0
	default:
		return true
	}
}

// IsTruthy returns whether an object is considered truthy in BramandScript.
func IsTruthy(obj object.Object) bool {
	return isTruthy(obj)
}

func nativeBoolToBooleanObject(input bool) *object.Boolean {
	if input {
		return True
	}
	return False
}
