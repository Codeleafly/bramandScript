package vm

import (
	"fmt"

	"bramandscript/object"
)

func (vm *VM) executeCall(numArgs int) error {
	if numArgs < 0 || vm.sp-1-numArgs < 0 {
		return fmt.Errorf("stack underflow during function call")
	}
	callee := vm.stack[vm.sp-1-numArgs]
	if callee == nil {
		return fmt.Errorf("calling null or undefined value")
	}
	switch callee := callee.(type) {
	case *object.Closure:
		return vm.callClosure(callee, numArgs)
	case *object.Builtin:
		return vm.callBuiltin(callee, numArgs)
	case *object.Hash:
		callee.Mu.RLock()
		callPair, hasCall := callee.Pairs[(&object.String{Value: "__call__"}).HashKey()]
		callee.Mu.RUnlock()
		if hasCall && callPair.Value != nil {
			if cl, isCl := callPair.Value.(*object.Closure); isCl {
				bound := &object.Closure{Fn: cl.Fn, Free: cl.Free, Instance: callee}
				vm.stack[vm.sp-1-numArgs] = bound
				return vm.callClosure(bound, numArgs)
			}
			if b, isB := callPair.Value.(*object.Builtin); isB {
				vm.stack[vm.sp-1-numArgs] = b
				return vm.callBuiltin(b, numArgs)
			}
		}
		return fmt.Errorf("calling non-function and non-builtin: %s", callee.Type())
	default:
		return fmt.Errorf("calling non-function and non-builtin: %s", callee.Type())
	}
}

func (vm *VM) executeCallSpread() error {
	if vm.sp < 2 {
		return fmt.Errorf("stack underflow during spread call")
	}
	argsObj := vm.pop()
	argsArr, ok := argsObj.(*object.Array)
	if !ok {
		return fmt.Errorf("spread call expected ARRAY of arguments, got %s", argsObj.Type())
	}

	argsArr.Mu.RLock()
	elems := make([]object.Object, len(argsArr.Elements))
	copy(elems, argsArr.Elements)
	argsArr.Mu.RUnlock()

	for _, el := range elems {
		if el == nil {
			el = Null
		}
		if err := vm.push(el); err != nil {
			return err
		}
	}
	return vm.executeCall(len(elems))
}

func (vm *VM) callClosure(cl *object.Closure, numArgs int) error {
	if cl == nil || cl.Fn == nil {
		return fmt.Errorf("calling nil closure")
	}
	if numArgs > cl.Fn.NumParameters {
		return fmt.Errorf("wrong number of arguments: want=%d, got=%d",
			cl.Fn.NumParameters, numArgs)
	}

	for numArgs < cl.Fn.NumParameters {
		if err := vm.push(Null); err != nil {
			return err
		}
		numArgs++
	}

	if cl.Fn.IsAsync {
		args := make([]object.Object, numArgs)
		for i := numArgs - 1; i >= 0; i-- {
			args[i] = vm.pop()
		}
		_ = vm.pop()

		childVM, err := vm.newChildVMSafe(cl, args)
		if err != nil {
			return err
		}
		fut := object.NewFuture()
		go func(cvm *VM, future *object.Future) {
			if err := cvm.Run(); err != nil {
				future.Reject(err)
			} else {
				res := cvm.LastPoppedStackElem()
				if res == nil {
					res = Null
				}
				future.Resolve(res)
			}
		}(childVM, fut)

		return vm.push(fut)
	}

	if cl.Instance != nil && vm.framesIndex > 0 {
		caller := vm.currentFrame()
		if caller != nil && caller.cl != nil && caller.cl.Instance == cl.Instance {
			vm.flushInstanceBeforeNestedCall(caller)
		}
	}

	entrySnap := syncInstanceIn(cl)

	frame := NewFrame(cl, vm.sp-numArgs)
	frame.contractDepth = len(vm.activeContracts)
	frame.freeEntry = entrySnap

	neededSP := frame.basePointer + cl.Fn.NumLocals
	if neededSP < frame.basePointer {
		return fmt.Errorf("stack overflow: invalid frame stack size")
	}
	if err := vm.ensureStack(neededSP); err != nil {
		return err
	}
	if err := vm.pushFrame(frame); err != nil {
		return err
	}

	for i := numArgs; i < cl.Fn.NumLocals; i++ {
		vm.stack[frame.basePointer+i] = nil
	}
	vm.sp = neededSP
	return nil
}

func (vm *VM) pushClosure(constIndex, numFree int) error {
	if constIndex < 0 || constIndex >= len(vm.constants) {
		return fmt.Errorf("closure constant index out of bounds: %d", constIndex)
	}
	if vm.sp < numFree {
		return fmt.Errorf("stack underflow building closure")
	}
	constant := vm.constants[constIndex]
	function, ok := constant.(*object.CompiledFunction)
	if !ok {
		return fmt.Errorf("not a function: %+v", constant)
	}

	free := make([]object.Object, numFree)
	for i := 0; i < numFree; i++ {
		free[i] = vm.stack[vm.sp-numFree+i]
	}
	vm.sp = vm.sp - numFree

	closure := &object.Closure{Fn: function, Free: free}
	return vm.push(closure)
}

func (vm *VM) callBuiltinDirect(builtin *object.Builtin, args ...object.Object) object.Object {
	if builtin == nil {
		return &object.Error{Message: "calling nil builtin"}
	}
	if builtin.FnVM != nil {
		if vm == nil {
			return builtin.FnVM(nil, args...)
		}
		return builtin.FnVM(vm, args...)
	}
	if builtin.Fn == nil {
		return &object.Error{Message: "calling builtin with nil handler"}
	}
	return builtin.Fn(args...)
}

func (vm *VM) callBuiltin(builtin *object.Builtin, numArgs int) error {
	if vm.sp < numArgs+1 {
		return fmt.Errorf("stack underflow during builtin call")
	}
	args := make([]object.Object, numArgs)
	copy(args, vm.stack[vm.sp-numArgs:vm.sp])
	result := vm.callBuiltinDirect(builtin, args...)
	for i := vm.sp - numArgs - 1; i < vm.sp; i++ {
		vm.stack[i] = nil
	}
	vm.sp = vm.sp - numArgs - 1

	if errObj, ok := result.(*object.Error); ok && errObj.Fatal {
		return fmt.Errorf("%s", errObj.Message)
	}

	if result == nil {
		result = Null
	}
	return vm.push(result)
}

func (vm *VM) executeSpawn(callee object.Object, args []object.Object) error {
	if callee == nil {
		if pushErr := vm.push(Null); pushErr != nil {
			return pushErr
		}
		return fmt.Errorf("calling null or undefined value")
	}

	if h, ok := callee.(*object.Hash); ok {
		h.Mu.RLock()
		callPair, hasCall := h.Pairs[(&object.String{Value: "__call__"}).HashKey()]
		h.Mu.RUnlock()
		if hasCall && callPair.Value != nil {
			if cl, isCl := callPair.Value.(*object.Closure); isCl {
				callee = &object.Closure{Fn: cl.Fn, Free: cl.Free, Instance: h}
			} else if b, isB := callPair.Value.(*object.Builtin); isB {
				callee = b
			}
		}
	}

	switch fn := callee.(type) {
	case *object.Closure:
		childVM, err := vm.newChildVMSafe(fn, args)
		if err != nil {
			if pushErr := vm.push(Null); pushErr != nil {
				return pushErr
			}
			return err
		}
		if err := vm.push(Null); err != nil {
			return err
		}
		go func(cvm *VM) {
			_ = cvm.Run()
		}(childVM)
		return nil

	case *object.Builtin:
		if err := vm.push(Null); err != nil {
			return err
		}
		childVM := vm.SnapshotExecutionContext()
		go func(b *object.Builtin, taskArgs []object.Object, cvm *VM) {
			_ = cvm.callBuiltinDirect(b, taskArgs...)
		}(fn, args, childVM)
		return nil

	default:
		if err := vm.push(Null); err != nil {
			return err
		}
		return fmt.Errorf("calling non-function and non-builtin: %s", callee.Type())
	}
}
