package vm

import (
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"unicode/utf8"

	"bramandscript/object"
)

func (vm *VM) buildArray(startIndex, endIndex int) object.Object {
	elements := make([]object.Object, 0, endIndex-startIndex)
	for i := startIndex; i < endIndex; i++ {
		val := vm.stack[i]
		if val == nil {
			val = Null
		}
		if sw, ok := val.(*object.SpreadWrapper); ok {
			switch inner := sw.Value.(type) {
			case *object.Array:
				inner.Mu.RLock()
				elements = append(elements, inner.Elements...)
				inner.Mu.RUnlock()
			case *object.Tuple:
				elements = append(elements, inner.Elements...)
			case *object.String:
				for _, r := range inner.Value {
					elements = append(elements, &object.String{Value: string(r)})
				}
			default:
				elements = append(elements, inner)
			}
		} else {
			elements = append(elements, val)
		}
	}
	return &object.Array{Elements: elements}
}

func (vm *VM) buildTuple(startIndex, endIndex int) object.Object {
	elements := make([]object.Object, 0, endIndex-startIndex)
	for i := startIndex; i < endIndex; i++ {
		val := vm.stack[i]
		if val == nil {
			val = Null
		}
		if sw, ok := val.(*object.SpreadWrapper); ok {
			switch inner := sw.Value.(type) {
			case *object.Array:
				inner.Mu.RLock()
				elements = append(elements, inner.Elements...)
				inner.Mu.RUnlock()
			case *object.Tuple:
				elements = append(elements, inner.Elements...)
			default:
				elements = append(elements, inner)
			}
		} else {
			elements = append(elements, val)
		}
	}
	return &object.Tuple{Elements: elements}
}

func (vm *VM) buildHash(startIndex, endIndex int) (object.Object, error) {
	hashedPairs := make(map[object.HashKey]object.HashPair)

	for i := startIndex; i < endIndex; i += 2 {
		key := vm.stack[i]
		value := vm.stack[i+1]
		if key == nil {
			key = Null
		}
		if value == nil {
			value = Null
		}

		if sw, ok := key.(*object.SpreadWrapper); ok {
			if srcHash, isHash := sw.Value.(*object.Hash); isHash {
				srcHash.Mu.RLock()
				for hk, pair := range srcHash.Pairs {
					hashedPairs[hk] = pair
				}
				srcHash.Mu.RUnlock()
				continue
			} else {
				return nil, fmt.Errorf("cannot spread non-hash %s into hash literal", sw.Value.Type())
			}
		}

		pair := object.HashPair{Key: key, Value: value}

		hashKey, ok := key.(object.Hashable)
		if !ok {
			return nil, fmt.Errorf("unusable as hash key: %s", key.Type())
		}

		hashedPairs[hashKey.HashKey()] = pair
	}

	return &object.Hash{Pairs: hashedPairs}, nil
}

func (vm *VM) executeStringIndex(str, index object.Object) error {
	s := str.(*object.String).Value
	i := index.(*object.Integer).Value

	if i < 0 {
		runeCount := int64(utf8.RuneCountInString(s))
		i = runeCount + i
		if i < 0 || i >= runeCount {
			return vm.push(Null)
		}
	}

	var cur int64
	for _, r := range s {
		if cur == i {
			return vm.push(&object.String{Value: string(r)})
		}
		cur++
	}
	return vm.push(Null)
}

func (vm *VM) executeHashIndex(hash, index object.Object) error {
	hashObject := hash.(*object.Hash)

	key, ok := index.(object.Hashable)
	if !ok {
		return fmt.Errorf("unusable as hash key: %s", index.Type())
	}

	hashObject.Mu.RLock()
	pair, ok := hashObject.Pairs[key.HashKey()]
	hashObject.Mu.RUnlock()
	if ok {
		val := pair.Value
		if cl, isCl := val.(*object.Closure); isCl && cl.Fn != nil && cl.Fn.IsMethod {
			hashObject.Mu.RLock()
			_, isStruct := hashObject.Pairs[(&object.String{Value: "__struct__"}).HashKey()]
			hashObject.Mu.RUnlock()
			if isStruct && cl.Instance != hashObject {
				val = &object.Closure{Fn: cl.Fn, Free: cl.Free, Instance: hashObject}
			}
		}
		return vm.push(val)
	}

	hashObject.Mu.RLock()
	embedPair, hasEmbeds := hashObject.Pairs[(&object.String{Value: "__embeds__"}).HashKey()]
	hashObject.Mu.RUnlock()
	if hasEmbeds {
		if embedArr, isArr := embedPair.Value.(*object.Array); isArr {
			embedArr.Mu.RLock()
			for _, embObj := range embedArr.Elements {
				if embHash, isH := embObj.(*object.Hash); isH {
					embHash.Mu.RLock()
					p, ok := embHash.Pairs[key.HashKey()]
					embHash.Mu.RUnlock()
					if ok {
						embedArr.Mu.RUnlock()
						val := p.Value
						if cl, isCl := val.(*object.Closure); isCl && cl.Fn != nil && cl.Fn.IsMethod && cl.Instance != embHash {
							val = &object.Closure{Fn: cl.Fn, Free: cl.Free, Instance: embHash}
						}
						return vm.push(val)
					}
				}
			}
			embedArr.Mu.RUnlock()
		}
	}

	if strIdx, ok := index.(*object.String); ok {
		if strIdx.Value == "length" || strIdx.Value == "len" {
			hashObject.Mu.RLock()
			rawPair, hasRaw := hashObject.Pairs[(&object.String{Value: "_raw"}).HashKey()]
			if hasRaw {
				if rb, isBytes := rawPair.Value.(*object.Bytes); isBytes {
					rb.Mu.RLock()
					blen := int64(len(rb.Value))
					rb.Mu.RUnlock()
					hashObject.Mu.RUnlock()
					return vm.push(&object.Integer{Value: blen})
				}
			}
			l := len(hashObject.Pairs)
			hashObject.Mu.RUnlock()
			return vm.push(&object.Integer{Value: int64(l)})
		}
	}

	if intIdx, ok := index.(*object.Integer); ok {
		hashObject.Mu.RLock()
		rawPair, hasRaw := hashObject.Pairs[(&object.String{Value: "_raw"}).HashKey()]
		if hasRaw {
			if rb, isBytes := rawPair.Value.(*object.Bytes); isBytes {
				rb.Mu.RLock()
				i := intIdx.Value
				if i >= 0 && i < int64(len(rb.Value)) {
					v := int64(rb.Value[i])
					rb.Mu.RUnlock()
					hashObject.Mu.RUnlock()
					return vm.push(&object.Integer{Value: v})
				}
				rb.Mu.RUnlock()
			}
		}
		hashObject.Mu.RUnlock()
	}

	return vm.push(Null)
}

func (vm *VM) executeSetIndex(left, index, value object.Object) error {
	switch l := left.(type) {
	case *object.Array:
		idx, ok := index.(*object.Integer)
		if !ok {
			return fmt.Errorf("array index must be an INTEGER, got %s", index.Type())
		}
		l.Mu.Lock()
		defer l.Mu.Unlock()
		if l.ReadOnly {
			return fmt.Errorf("TypeError: cannot mutate read-only array")
		}
		i := idx.Value
		if i < 0 || i >= int64(len(l.Elements)) {
			return fmt.Errorf("index out of bounds: %d (array length is %d)", i, len(l.Elements))
		}
		l.Elements[i] = value
		return nil

	case *object.Hash:
		key, ok := index.(object.Hashable)
		if !ok {
			return fmt.Errorf("unusable as hash key: %s", index.Type())
		}
		l.Mu.Lock()
		defer l.Mu.Unlock()
		if l.ReadOnly {
			return fmt.Errorf("TypeError: cannot mutate read-only module namespace")
		}
		if intKey, isInt := index.(*object.Integer); isInt {
			rawKey := (&object.String{Value: "_raw"}).HashKey()
			if rawPair, hasRaw := l.Pairs[rawKey]; hasRaw {
				if rb, isBytes := rawPair.Value.(*object.Bytes); isBytes {
					if intVal, isValInt := value.(*object.Integer); isValInt {
						rb.Mu.Lock()
						defer rb.Mu.Unlock()
						i := intKey.Value
						if i >= 0 && i < int64(len(rb.Value)) {
							rb.Value[i] = byte(intVal.Value & 0xFF)
							return nil
						}
					}
				}
			}
		}
		l.Pairs[key.HashKey()] = object.HashPair{Key: index, Value: value}
		return nil

	case *object.Bytes:
		idx, ok := index.(*object.Integer)
		if !ok {
			return fmt.Errorf("bytes index must be an INTEGER, got %s", index.Type())
		}
		val, ok := value.(*object.Integer)
		if !ok {
			return fmt.Errorf("bytes element must be an INTEGER, got %s", value.Type())
		}
		l.Mu.Lock()
		defer l.Mu.Unlock()
		i := idx.Value
		if i < 0 || i >= int64(len(l.Value)) {
			return fmt.Errorf("index out of bounds: %d (bytes length is %d)", i, len(l.Value))
		}
		l.Value[i] = byte(val.Value)
		return nil

	case *object.Tuple:
		return fmt.Errorf("TypeError: cannot mutate immutable Tuple")

	default:
		return fmt.Errorf("index assignment not supported for type: %s", left.Type())
	}
}

func (vm *VM) executeArrayIndex(array, index object.Object) error {
	arrayObject := array.(*object.Array)
	arrayObject.Mu.RLock()
	defer arrayObject.Mu.RUnlock()
	i := index.(*object.Integer).Value
	length := int64(len(arrayObject.Elements))
	if i < 0 {
		i = length + i
	}
	if i < 0 || i >= length {
		return vm.push(Null)
	}

	return vm.push(arrayObject.Elements[i])
}

func (vm *VM) executeBytesIndex(bytesObj, index object.Object) error {
	b := bytesObj.(*object.Bytes)
	b.Mu.RLock()
	defer b.Mu.RUnlock()
	i := index.(*object.Integer).Value
	length := int64(len(b.Value))
	if i < 0 {
		i = length + i
	}
	if i < 0 || i >= length {
		return vm.push(Null)
	}

	return vm.push(&object.Integer{Value: int64(b.Value[i])})
}

func (vm *VM) executeIndexExpression(left, index object.Object) error {
	switch {
	case left.Type() == object.ARRAY_OBJ && index.Type() == object.INTEGER_OBJ:
		return vm.executeArrayIndex(left, index)
	case left.Type() == object.TUPLE_OBJ && index.Type() == object.INTEGER_OBJ:
		tup := left.(*object.Tuple)
		i := index.(*object.Integer).Value
		if i < 0 {
			i = int64(len(tup.Elements)) + i
		}
		if i < 0 || i >= int64(len(tup.Elements)) {
			return vm.push(Null)
		}
		return vm.push(tup.Elements[i])
	case left.Type() == object.STRING_OBJ && index.Type() == object.INTEGER_OBJ:
		return vm.executeStringIndex(left, index)
	case left.Type() == object.BYTES_OBJ && index.Type() == object.INTEGER_OBJ:
		return vm.executeBytesIndex(left, index)
	case left.Type() == object.HASH_OBJ:
		return vm.executeHashIndex(left, index)
	case left.Type() == object.ERROR_OBJ && index.Type() == object.STRING_OBJ:
		errObj := left.(*object.Error)
		prop := index.(*object.String).Value
		if prop == "message" || prop == "msg" {
			return vm.push(&object.String{Value: errObj.Message})
		}
		if prop == "stack_trace" || prop == "stack" {
			return vm.push(&object.String{Value: errObj.FormatStackTrace()})
		}
		if prop == "frames" {
			var frameObjs []object.Object
			for _, f := range errObj.StackTrace {
				m := make(map[object.HashKey]object.HashPair)
				fnKey := (&object.String{Value: "fn"}).HashKey()
				m[fnKey] = object.HashPair{Key: &object.String{Value: "fn"}, Value: &object.String{Value: f.Function}}
				lineKey := (&object.String{Value: "line"}).HashKey()
				m[lineKey] = object.HashPair{Key: &object.String{Value: "line"}, Value: &object.Integer{Value: int64(f.Line)}}
				frameObjs = append(frameObjs, &object.Hash{Pairs: m})
			}
			return vm.push(&object.Array{Elements: frameObjs})
		}
		return vm.push(Null)
	case left.Type() == object.RESULT_OBJ && index.Type() == object.STRING_OBJ:
		if handled, err := vm.executeResultMethod(left, index); handled {
			return err
		}
		return vm.push(Null)
	case left.Type() == object.OPTION_OBJ && index.Type() == object.STRING_OBJ:
		if handled, err := vm.executeOptionMethod(left, index); handled {
			return err
		}
		return vm.push(Null)
	case left.Type() == object.FUTURE_OBJ && index.Type() == object.STRING_OBJ:
		fut := left.(*object.Future)
		prop := index.(*object.String).Value
		switch prop {
		case "is_done":
			return vm.push(&object.Builtin{
				Fn: func(args ...object.Object) object.Object {
					fut.Mu.RLock()
					done := fut.Status != "pending"
					fut.Mu.RUnlock()
					return nativeBoolToBooleanObject(done)
				},
			})
		case "result":
			return vm.push(&object.Builtin{
				Fn: func(args ...object.Object) object.Object {
					fut.Mu.RLock()
					defer fut.Mu.RUnlock()
					if fut.Status == "resolved" {
						return fut.Value
					} else if fut.Status == "rejected" {
						return &object.Error{Message: fut.Err.Error()}
					}
					return Null
				},
			})
		case "await":
			return vm.push(&object.Builtin{
				Fn: func(args ...object.Object) object.Object {
					res, err := fut.Await()
					if err != nil {
						return &object.Error{Message: err.Error()}
					}
					if res == nil {
						return Null
					}
					return res
				},
			})
		}
		return vm.push(Null)
	case (left.Type() == object.ARRAY_OBJ || left.Type() == object.STRING_OBJ || left.Type() == object.BYTES_OBJ || left.Type() == object.TUPLE_OBJ) && index.Type() == object.STRING_OBJ:
		prop := index.(*object.String).Value
		if prop == "length" || prop == "len" {
			switch l := left.(type) {
			case *object.Array:
				l.Mu.RLock()
				n := int64(len(l.Elements))
				l.Mu.RUnlock()
				return vm.push(&object.Integer{Value: n})
			case *object.Tuple:
				return vm.push(&object.Integer{Value: int64(len(l.Elements))})
			case *object.String:
				return vm.push(&object.Integer{Value: int64(utf8.RuneCountInString(l.Value))})
			case *object.Bytes:
				l.Mu.RLock()
				defer l.Mu.RUnlock()
				return vm.push(&object.Integer{Value: int64(len(l.Value))})
			}
		}
		if left.Type() == object.BYTES_OBJ {
			if handled, err := vm.executeBytesMethod(left, index); handled {
				return err
			}
		}
		return vm.push(Null)
	default:
		// Check math and concurrency methods
		if handled, err := vm.executeMathAndConcurrencyMethod(left, index); handled {
			return err
		}
		// Check networking methods
		if handled, err := vm.executeNetMethod(left, index); handled {
			return err
		}
		// Check bytes methods
		if handled, err := vm.executeBytesMethod(left, index); handled {
			return err
		}
		// Check process methods
		if handled, err := vm.executeProcessMethod(left, index); handled {
			return err
		}
		return fmt.Errorf("index operator not supported: %s[%s]", left.Type(), index.Type())
	}
}

func (vm *VM) executeResultMethod(left, index object.Object) (bool, error) {
	res, ok := left.(*object.Result)
	if !ok {
		return false, nil
	}
	prop, ok := index.(*object.String)
	if !ok {
		return false, nil
	}

	switch prop.Value {
	case "is_ok":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				return nativeBoolToBooleanObject(res.IsOk)
			},
		})
	case "is_err":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				return nativeBoolToBooleanObject(!res.IsOk)
			},
		})
	case "unwrap":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				if res.IsOk {
					return res.Value
				}
				errMsg := "unwrap called on Err"
				if res.Err != nil {
					errMsg = fmt.Sprintf("unwrap called on Err: %s", res.Err.Inspect())
				}
				return &object.Error{Message: errMsg}
			},
		})
	case "unwrap_or":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				if len(args) != 1 {
					return &object.Error{Message: "unwrap_or expects 1 argument"}
				}
				if res.IsOk {
					return res.Value
				}
				return args[0]
			},
		})
	case "unwrap_err":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				if !res.IsOk {
					return res.Err
				}
				return &object.Error{Message: "called unwrap_err on Ok"}
			},
		})
	case "map":
		callMap := func(v *VM, args ...object.Object) object.Object {
			if len(args) != 1 {
				return &object.Error{Message: "map expects 1 argument (callable)"}
			}
			if !res.IsOk {
				return res
			}
			var mapped object.Object
			var err error
			if v != nil {
				mapped, err = v.ExecuteCallable(args[0], res.Value)
			} else {
				mapped, err = ExecuteCallable(args[0], res.Value)
			}
			if err != nil {
				return &object.Error{Message: err.Error()}
			}
			return object.NewOk(mapped)
		}
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				return callMap(GetActiveVM(), args...)
			},
			FnVM: func(vmCtx any, args ...object.Object) object.Object {
				v, _ := vmCtx.(*VM)
				return callMap(v, args...)
			},
		})
	case "flat_map", "and_then":
		callFlatMap := func(v *VM, args ...object.Object) object.Object {
			if len(args) != 1 {
				return &object.Error{Message: prop.Value + " expects 1 argument (callable)"}
			}
			if !res.IsOk {
				return res
			}
			var mapped object.Object
			var err error
			if v != nil {
				mapped, err = v.ExecuteCallable(args[0], res.Value)
			} else {
				mapped, err = ExecuteCallable(args[0], res.Value)
			}
			if err != nil {
				return &object.Error{Message: err.Error()}
			}
			return mapped
		}
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				return callFlatMap(GetActiveVM(), args...)
			},
			FnVM: func(vmCtx any, args ...object.Object) object.Object {
				v, _ := vmCtx.(*VM)
				return callFlatMap(v, args...)
			},
		})
	}
	return false, nil
}

func (vm *VM) executeOptionMethod(left, index object.Object) (bool, error) {
	opt, ok := left.(*object.Option)
	if !ok {
		return false, nil
	}
	prop, ok := index.(*object.String)
	if !ok {
		return false, nil
	}

	switch prop.Value {
	case "is_some":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				return nativeBoolToBooleanObject(opt.HasValue)
			},
		})
	case "is_none":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				return nativeBoolToBooleanObject(!opt.HasValue)
			},
		})
	case "unwrap":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				if opt.HasValue {
					return opt.Value
				}
				return &object.Error{Message: "called Option.unwrap() on None"}
			},
		})
	case "unwrap_or":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				if len(args) != 1 {
					return &object.Error{Message: "unwrap_or expects 1 argument"}
				}
				if opt.HasValue {
					return opt.Value
				}
				return args[0]
			},
		})
	case "map":
		callMap := func(v *VM, args ...object.Object) object.Object {
			if len(args) != 1 {
				return &object.Error{Message: "map expects 1 argument (callable)"}
			}
			if !opt.HasValue {
				return opt
			}
			var mapped object.Object
			var err error
			if v != nil {
				mapped, err = v.ExecuteCallable(args[0], opt.Value)
			} else {
				mapped, err = ExecuteCallable(args[0], opt.Value)
			}
			if err != nil {
				return &object.Error{Message: err.Error()}
			}
			return object.NewSome(mapped)
		}
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				return callMap(GetActiveVM(), args...)
			},
			FnVM: func(vmCtx any, args ...object.Object) object.Object {
				v, _ := vmCtx.(*VM)
				return callMap(v, args...)
			},
		})
	case "flat_map", "and_then":
		callFlatMap := func(v *VM, args ...object.Object) object.Object {
			if len(args) != 1 {
				return &object.Error{Message: prop.Value + " expects 1 argument (callable)"}
			}
			if !opt.HasValue {
				return opt
			}
			var mapped object.Object
			var err error
			if v != nil {
				mapped, err = v.ExecuteCallable(args[0], opt.Value)
			} else {
				mapped, err = ExecuteCallable(args[0], opt.Value)
			}
			if err != nil {
				return &object.Error{Message: err.Error()}
			}
			return mapped
		}
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				return callFlatMap(GetActiveVM(), args...)
			},
			FnVM: func(vmCtx any, args ...object.Object) object.Object {
				v, _ := vmCtx.(*VM)
				return callFlatMap(v, args...)
			},
		})
	}
	return false, nil
}

func (vm *VM) executeBytesMethod(left, index object.Object) (bool, error) {
	b, ok := left.(*object.Bytes)
	if !ok {
		return false, nil
	}
	prop, ok := index.(*object.String)
	if !ok {
		return false, nil
	}

	switch prop.Value {
	case "read_u8":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				if len(args) != 1 {
					return &object.Error{Message: fmt.Sprintf("read_u8 expected 1 argument (offset), got %d", len(args))}
				}
				offset, ok := args[0].(*object.Integer)
				if !ok {
					return &object.Error{Message: "offset must be an INTEGER"}
				}
				b.Mu.RLock()
				defer b.Mu.RUnlock()
				if offset.Value < 0 || offset.Value >= int64(len(b.Value)) {
					return &object.Error{Message: fmt.Sprintf("read_u8 offset %d out of bounds (length %d)", offset.Value, len(b.Value))}
				}
				return &object.Integer{Value: int64(b.Value[offset.Value])}
			},
		})
	case "write_u8":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				if len(args) != 2 {
					return &object.Error{Message: fmt.Sprintf("write_u8 expected 2 arguments (offset, value), got %d", len(args))}
				}
				offset, ok := args[0].(*object.Integer)
				if !ok {
					return &object.Error{Message: "offset must be an INTEGER"}
				}
				val, ok := args[1].(*object.Integer)
				if !ok {
					return &object.Error{Message: "value must be an INTEGER"}
				}
				b.Mu.Lock()
				defer b.Mu.Unlock()
				if offset.Value < 0 || offset.Value >= int64(len(b.Value)) {
					return &object.Error{Message: fmt.Sprintf("write_u8 offset %d out of bounds (length %d)", offset.Value, len(b.Value))}
				}
				b.Value[offset.Value] = byte(val.Value)
				return b
			},
		})
	case "read_u16":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				if len(args) < 1 || len(args) > 2 {
					return &object.Error{Message: "read_u16 expected 1 or 2 arguments (offset, [endian])"}
				}
				offset, ok := args[0].(*object.Integer)
				if !ok {
					return &object.Error{Message: "offset must be an INTEGER"}
				}
				endian := "be"
				if len(args) == 2 {
					if e, ok := args[1].(*object.String); ok {
						endian = strings.ToLower(e.Value)
					}
				}
				b.Mu.RLock()
				defer b.Mu.RUnlock()
				if offset.Value < 0 || int64(len(b.Value)) < 2 || offset.Value > int64(len(b.Value))-2 {
					return &object.Error{Message: fmt.Sprintf("read_u16 offset %d out of bounds (length %d)", offset.Value, len(b.Value))}
				}
				var val uint16
				if endian == "le" {
					val = binary.LittleEndian.Uint16(b.Value[offset.Value:])
				} else {
					val = binary.BigEndian.Uint16(b.Value[offset.Value:])
				}
				return &object.Integer{Value: int64(val)}
			},
		})
	case "write_u16":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				if len(args) < 2 || len(args) > 3 {
					return &object.Error{Message: "write_u16 expected 2 or 3 arguments (offset, value, [endian])"}
				}
				offset, ok := args[0].(*object.Integer)
				if !ok {
					return &object.Error{Message: "offset must be an INTEGER"}
				}
				val, ok := args[1].(*object.Integer)
				if !ok {
					return &object.Error{Message: "value must be an INTEGER"}
				}
				endian := "be"
				if len(args) == 3 {
					if e, ok := args[2].(*object.String); ok {
						endian = strings.ToLower(e.Value)
					}
				}
				b.Mu.Lock()
				defer b.Mu.Unlock()
				if offset.Value < 0 || int64(len(b.Value)) < 2 || offset.Value > int64(len(b.Value))-2 {
					return &object.Error{Message: fmt.Sprintf("write_u16 offset %d out of bounds (length %d)", offset.Value, len(b.Value))}
				}
				if endian == "le" {
					binary.LittleEndian.PutUint16(b.Value[offset.Value:], uint16(val.Value))
				} else {
					binary.BigEndian.PutUint16(b.Value[offset.Value:], uint16(val.Value))
				}
				return b
			},
		})
	case "read_u32":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				if len(args) < 1 || len(args) > 2 {
					return &object.Error{Message: "read_u32 expected 1 or 2 arguments (offset, [endian])"}
				}
				offset, ok := args[0].(*object.Integer)
				if !ok {
					return &object.Error{Message: "offset must be an INTEGER"}
				}
				endian := "be"
				if len(args) == 2 {
					if e, ok := args[1].(*object.String); ok {
						endian = strings.ToLower(e.Value)
					}
				}
				b.Mu.RLock()
				defer b.Mu.RUnlock()
				if offset.Value < 0 || int64(len(b.Value)) < 4 || offset.Value > int64(len(b.Value))-4 {
					return &object.Error{Message: fmt.Sprintf("read_u32 offset %d out of bounds (length %d)", offset.Value, len(b.Value))}
				}
				var val uint32
				if endian == "le" {
					val = binary.LittleEndian.Uint32(b.Value[offset.Value:])
				} else {
					val = binary.BigEndian.Uint32(b.Value[offset.Value:])
				}
				return &object.Integer{Value: int64(val)}
			},
		})
	case "write_u32":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				if len(args) < 2 || len(args) > 3 {
					return &object.Error{Message: "write_u32 expected 2 or 3 arguments (offset, value, [endian])"}
				}
				offset, ok := args[0].(*object.Integer)
				if !ok {
					return &object.Error{Message: "offset must be an INTEGER"}
				}
				val, ok := args[1].(*object.Integer)
				if !ok {
					return &object.Error{Message: "value must be an INTEGER"}
				}
				endian := "be"
				if len(args) == 3 {
					if e, ok := args[2].(*object.String); ok {
						endian = strings.ToLower(e.Value)
					}
				}
				b.Mu.Lock()
				defer b.Mu.Unlock()
				if offset.Value < 0 || int64(len(b.Value)) < 4 || offset.Value > int64(len(b.Value))-4 {
					return &object.Error{Message: fmt.Sprintf("write_u32 offset %d out of bounds (length %d)", offset.Value, len(b.Value))}
				}
				if endian == "le" {
					binary.LittleEndian.PutUint32(b.Value[offset.Value:], uint32(val.Value))
				} else {
					binary.BigEndian.PutUint32(b.Value[offset.Value:], uint32(val.Value))
				}
				return b
			},
		})
	case "read_u64":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				if len(args) < 1 || len(args) > 2 {
					return &object.Error{Message: "read_u64 expected 1 or 2 arguments (offset, [endian])"}
				}
				offset, ok := args[0].(*object.Integer)
				if !ok {
					return &object.Error{Message: "offset must be an INTEGER"}
				}
				endian := "be"
				if len(args) == 2 {
					if e, ok := args[1].(*object.String); ok {
						endian = strings.ToLower(e.Value)
					}
				}
				b.Mu.RLock()
				defer b.Mu.RUnlock()
				if offset.Value < 0 || int64(len(b.Value)) < 8 || offset.Value > int64(len(b.Value))-8 {
					return &object.Error{Message: fmt.Sprintf("read_u64 offset %d out of bounds (length %d)", offset.Value, len(b.Value))}
				}
				var val uint64
				if endian == "le" {
					val = binary.LittleEndian.Uint64(b.Value[offset.Value:])
				} else {
					val = binary.BigEndian.Uint64(b.Value[offset.Value:])
				}
				return &object.Integer{Value: int64(val)}
			},
		})
	case "write_u64":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				if len(args) < 2 || len(args) > 3 {
					return &object.Error{Message: "write_u64 expected 2 or 3 arguments (offset, value, [endian])"}
				}
				offset, ok := args[0].(*object.Integer)
				if !ok {
					return &object.Error{Message: "offset must be an INTEGER"}
				}
				val, ok := args[1].(*object.Integer)
				if !ok {
					return &object.Error{Message: "value must be an INTEGER"}
				}
				endian := "be"
				if len(args) == 3 {
					if e, ok := args[2].(*object.String); ok {
						endian = strings.ToLower(e.Value)
					}
				}
				b.Mu.Lock()
				defer b.Mu.Unlock()
				if offset.Value < 0 || int64(len(b.Value)) < 8 || offset.Value > int64(len(b.Value))-8 {
					return &object.Error{Message: fmt.Sprintf("write_u64 offset %d out of bounds (length %d)", offset.Value, len(b.Value))}
				}
				if endian == "le" {
					binary.LittleEndian.PutUint64(b.Value[offset.Value:], uint64(val.Value))
				} else {
					binary.BigEndian.PutUint64(b.Value[offset.Value:], uint64(val.Value))
				}
				return b
			},
		})
	case "slice":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				if len(args) < 1 || len(args) > 2 {
					return &object.Error{Message: "slice expected 1 or 2 arguments (start, [end])"}
				}
				start, ok := args[0].(*object.Integer)
				if !ok {
					return &object.Error{Message: "start must be an INTEGER"}
				}
				b.Mu.RLock()
				defer b.Mu.RUnlock()
				length := int64(len(b.Value))
				s := start.Value
				if s < 0 {
					s = length + s
					if s < 0 {
						s = 0
					}
				}
				if s > length {
					s = length
				}
				e := length
				if len(args) == 2 {
					if end, ok := args[1].(*object.Integer); ok {
						e = end.Value
						if e < 0 {
							e = length + e
							if e < 0 {
								e = 0
							}
						}
						if e > length {
							e = length
						}
						if e < s {
							e = s
						}
					}
				}
				sub := make([]byte, e-s)
				copy(sub, b.Value[s:e])
				return &object.Bytes{Value: sub}
			},
		})
	case "to_string":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				enc := "utf8"
				if len(args) > 0 {
					if e, ok := args[0].(*object.String); ok {
						enc = e.Value
					}
				}
				fn := GetBuiltin("buf_to_string")
				if fn != nil {
					return fn.Fn(b, &object.String{Value: enc})
				}
				b.Mu.RLock()
				defer b.Mu.RUnlock()
				return &object.String{Value: string(b.Value)}
			},
		})
	case "to_hex":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				b.Mu.RLock()
				defer b.Mu.RUnlock()
				return &object.String{Value: fmt.Sprintf("%x", b.Value)}
			},
		})
	case "to_base64":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				fn := GetBuiltin("buf_to_string")
				if fn != nil {
					return fn.Fn(b, &object.String{Value: "base64"})
				}
				b.Mu.RLock()
				defer b.Mu.RUnlock()
				return &object.String{Value: string(b.Value)}
			},
		})
	case "to_array":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				b.Mu.RLock()
				defer b.Mu.RUnlock()
				elements := make([]object.Object, len(b.Value))
				for i, bt := range b.Value {
					elements[i] = &object.Integer{Value: int64(bt)}
				}
				return &object.Array{Elements: elements}
			},
		})
	case "read_uint8":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				if len(args) != 1 {
					return &object.Error{Message: fmt.Sprintf("read_uint8 expected 1 argument (offset), got %d", len(args))}
				}
				fn := GetBuiltin("buf_read_u8")
				return fn.Fn(b, args[0])
			},
		})
	case "write_uint8":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				if len(args) != 2 {
					return &object.Error{Message: fmt.Sprintf("write_uint8 expected 2 arguments (val, offset), got %d", len(args))}
				}
				fn := GetBuiltin("buf_write_u8")
				return fn.Fn(b, args[0], args[1])
			},
		})
	case "read_uint16_be":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				if len(args) != 1 {
					return &object.Error{Message: fmt.Sprintf("read_uint16_be expected 1 argument (offset), got %d", len(args))}
				}
				return GetBuiltin("buf_read_u16_be").Fn(b, args[0])
			},
		})
	case "read_uint16_le":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				if len(args) != 1 {
					return &object.Error{Message: fmt.Sprintf("read_uint16_le expected 1 argument (offset), got %d", len(args))}
				}
				return GetBuiltin("buf_read_u16_le").Fn(b, args[0])
			},
		})
	case "write_uint16_be":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				if len(args) != 2 {
					return &object.Error{Message: fmt.Sprintf("write_uint16_be expected 2 arguments (val, offset), got %d", len(args))}
				}
				return GetBuiltin("buf_write_u16_be").Fn(b, args[0], args[1])
			},
		})
	case "write_uint16_le":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				if len(args) != 2 {
					return &object.Error{Message: fmt.Sprintf("write_uint16_le expected 2 arguments (val, offset), got %d", len(args))}
				}
				return GetBuiltin("buf_write_u16_le").Fn(b, args[0], args[1])
			},
		})
	case "read_uint32_be":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				if len(args) != 1 {
					return &object.Error{Message: fmt.Sprintf("read_uint32_be expected 1 argument (offset), got %d", len(args))}
				}
				return GetBuiltin("buf_read_u32_be").Fn(b, args[0])
			},
		})
	case "read_uint32_le":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				if len(args) != 1 {
					return &object.Error{Message: fmt.Sprintf("read_uint32_le expected 1 argument (offset), got %d", len(args))}
				}
				return GetBuiltin("buf_read_u32_le").Fn(b, args[0])
			},
		})
	case "write_uint32_be":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				if len(args) != 2 {
					return &object.Error{Message: fmt.Sprintf("write_uint32_be expected 2 arguments (val, offset), got %d", len(args))}
				}
				return GetBuiltin("buf_write_u32_be").Fn(b, args[0], args[1])
			},
		})
	case "write_uint32_le":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				if len(args) != 2 {
					return &object.Error{Message: fmt.Sprintf("write_uint32_le expected 2 arguments (val, offset), got %d", len(args))}
				}
				return GetBuiltin("buf_write_u32_le").Fn(b, args[0], args[1])
			},
		})
	case "read_int32_be":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				if len(args) != 1 {
					return &object.Error{Message: fmt.Sprintf("read_int32_be expected 1 argument (offset), got %d", len(args))}
				}
				return GetBuiltin("buf_read_i32_be").Fn(b, args[0])
			},
		})
	case "read_int32_le":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				if len(args) != 1 {
					return &object.Error{Message: fmt.Sprintf("read_int32_le expected 1 argument (offset), got %d", len(args))}
				}
				return GetBuiltin("buf_read_i32_le").Fn(b, args[0])
			},
		})
	case "write_int32_be":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				if len(args) != 2 {
					return &object.Error{Message: fmt.Sprintf("write_int32_be expected 2 arguments (val, offset), got %d", len(args))}
				}
				return GetBuiltin("buf_write_i32_be").Fn(b, args[0], args[1])
			},
		})
	case "write_int32_le":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				if len(args) != 2 {
					return &object.Error{Message: fmt.Sprintf("write_int32_le expected 2 arguments (val, offset), got %d", len(args))}
				}
				return GetBuiltin("buf_write_i32_le").Fn(b, args[0], args[1])
			},
		})
	case "read_float_be":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				if len(args) != 1 {
					return &object.Error{Message: fmt.Sprintf("read_float_be expected 1 argument (offset), got %d", len(args))}
				}
				return GetBuiltin("buf_read_f32_be").Fn(b, args[0])
			},
		})
	case "read_float_le":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				if len(args) != 1 {
					return &object.Error{Message: fmt.Sprintf("read_float_le expected 1 argument (offset), got %d", len(args))}
				}
				return GetBuiltin("buf_read_f32_le").Fn(b, args[0])
			},
		})
	case "write_float_be":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				if len(args) != 2 {
					return &object.Error{Message: fmt.Sprintf("write_float_be expected 2 arguments (val, offset), got %d", len(args))}
				}
				return GetBuiltin("buf_write_f32_be").Fn(b, args[0], args[1])
			},
		})
	case "write_float_le":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				if len(args) != 2 {
					return &object.Error{Message: fmt.Sprintf("write_float_le expected 2 arguments (val, offset), got %d", len(args))}
				}
				return GetBuiltin("buf_write_f32_le").Fn(b, args[0], args[1])
			},
		})
	case "read_double_be":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				if len(args) != 1 {
					return &object.Error{Message: fmt.Sprintf("read_double_be expected 1 argument (offset), got %d", len(args))}
				}
				return GetBuiltin("buf_read_f64_be").Fn(b, args[0])
			},
		})
	case "read_double_le":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				if len(args) != 1 {
					return &object.Error{Message: fmt.Sprintf("read_double_le expected 1 argument (offset), got %d", len(args))}
				}
				return GetBuiltin("buf_read_f64_le").Fn(b, args[0])
			},
		})
	case "write_double_be":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				if len(args) != 2 {
					return &object.Error{Message: fmt.Sprintf("write_double_be expected 2 arguments (val, offset), got %d", len(args))}
				}
				return GetBuiltin("buf_write_f64_be").Fn(b, args[0], args[1])
			},
		})
	case "write_double_le":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				if len(args) != 2 {
					return &object.Error{Message: fmt.Sprintf("write_double_le expected 2 arguments (val, offset), got %d", len(args))}
				}
				return GetBuiltin("buf_write_f64_le").Fn(b, args[0], args[1])
			},
		})
	case "copy":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				if len(args) < 1 {
					return &object.Error{Message: "copy expected at least 1 argument (target)"}
				}
				target := args[0]
				var tgtStart object.Object = &object.Integer{Value: 0}
				var srcStart object.Object = &object.Integer{Value: 0}
				var srcEnd object.Object = Null
				if len(args) >= 2 {
					tgtStart = args[1]
				}
				if len(args) >= 3 {
					srcStart = args[2]
				}
				if len(args) >= 4 {
					srcEnd = args[3]
				}
				return GetBuiltin("buf_copy").Fn(target, tgtStart, b, srcStart, srcEnd)
			},
		})
	case "fill":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				if len(args) < 1 {
					return &object.Error{Message: "fill expected at least 1 argument (val)"}
				}
				callArgs := []object.Object{b, args[0]}
				if len(args) >= 2 {
					callArgs = append(callArgs, args[1])
				}
				if len(args) >= 3 {
					callArgs = append(callArgs, args[2])
				}
				return GetBuiltin("buf_fill").Fn(callArgs...)
			},
		})
	case "index_of":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				if len(args) < 1 {
					return &object.Error{Message: "index_of expected at least 1 argument (needle)"}
				}
				callArgs := []object.Object{b, args[0]}
				if len(args) >= 2 {
					callArgs = append(callArgs, args[1])
				}
				return GetBuiltin("buf_index_of").Fn(callArgs...)
			},
		})
	case "compare":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				if len(args) != 1 {
					return &object.Error{Message: fmt.Sprintf("compare expected 1 argument (other), got %d", len(args))}
				}
				return GetBuiltin("buf_compare").Fn(b, args[0])
			},
		})
	}
	return false, nil
}

func (vm *VM) executeProcessMethod(left, index object.Object) (bool, error) {
	if left.Type() != object.PROCESS_OBJ || index.Type() != object.STRING_OBJ {
		return false, nil
	}
	proc := left.(*object.Process)
	prop := index.(*object.String).Value

	switch prop {
	case "pid":
		return true, vm.push(&object.Integer{Value: int64(proc.PID)})
	case "wait":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				code, pid, _ := proc.Wait()
				pairs := make(map[object.HashKey]object.HashPair)
				kExitCode := &object.String{Value: "exit_code"}
				vExitCode := &object.Integer{Value: int64(code)}
				pairs[kExitCode.HashKey()] = object.HashPair{Key: kExitCode, Value: vExitCode}
				kCode := &object.String{Value: "code"}
				pairs[kCode.HashKey()] = object.HashPair{Key: kCode, Value: vExitCode}
				kPid := &object.String{Value: "pid"}
				vPid := &object.Integer{Value: int64(pid)}
				pairs[kPid.HashKey()] = object.HashPair{Key: kPid, Value: vPid}
				return &object.Hash{Pairs: pairs}
			},
		})
	case "kill":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				var sig os.Signal = syscall.SIGTERM
				if len(args) > 0 {
					sigStr := strings.ToUpper(args[0].Inspect())
					if s, ok := args[0].(*object.String); ok {
						sigStr = strings.ToUpper(s.Value)
					}
					switch sigStr {
					case "SIGKILL", "KILL", "9":
						sig = syscall.SIGKILL
					case "SIGINT", "INT", "2":
						sig = syscall.SIGINT
					case "SIGHUP", "HUP", "1":
						sig = syscall.SIGHUP
					case "SIGTERM", "TERM", "15":
						sig = syscall.SIGTERM
					default:
						sig = syscall.SIGTERM
					}
				}
				if err := proc.Kill(sig); err != nil {
					return &object.Error{Message: fmt.Sprintf("proc.kill failed: %s", err)}
				}
				return True
			},
		})
	case "write", "stdin_write":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				if len(args) < 1 {
					return &object.Error{Message: "stdin_write requires data argument"}
				}
				var b []byte
				switch v := args[0].(type) {
				case *object.String:
					b = []byte(v.Value)
				case *object.Bytes:
					v.Mu.RLock()
					b = make([]byte, len(v.Value))
					copy(b, v.Value)
					v.Mu.RUnlock()
				default:
					b = []byte(v.Inspect())
				}
				n, err := proc.WriteStdin(b)
				if err != nil {
					return &object.Error{Message: err.Error()}
				}
				return &object.Integer{Value: int64(n)}
			},
		})
	case "close_stdin", "stdin_close":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				if err := proc.CloseStdin(); err != nil {
					return &object.Error{Message: err.Error()}
				}
				return True
			},
		})
	case "read_stdout", "stdout_read":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				maxBytes := 4096
				if len(args) > 0 {
					if i, ok := args[0].(*object.Integer); ok {
						maxBytes = int(i.Value)
					}
				}
				data, err := proc.ReadStdout(maxBytes)
				if err == io.EOF && len(data) == 0 {
					return Null
				}
				if err != nil && len(data) == 0 {
					return &object.Error{Message: err.Error()}
				}
				return &object.String{Value: string(data)}
			},
		})
	case "read_stdout_all", "stdout_read_all":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				data, err := proc.ReadStdoutAll()
				if err != nil {
					return &object.Error{Message: err.Error()}
				}
				return &object.String{Value: string(data)}
			},
		})
	case "read_stderr", "stderr_read":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				maxBytes := 4096
				if len(args) > 0 {
					if i, ok := args[0].(*object.Integer); ok {
						maxBytes = int(i.Value)
					}
				}
				data, err := proc.ReadStderr(maxBytes)
				if err == io.EOF && len(data) == 0 {
					return Null
				}
				if err != nil && len(data) == 0 {
					return &object.Error{Message: err.Error()}
				}
				return &object.String{Value: string(data)}
			},
		})
	case "read_stderr_all", "stderr_read_all":
		return true, vm.push(&object.Builtin{
			Fn: func(args ...object.Object) object.Object {
				data, err := proc.ReadStderrAll()
				if err != nil {
					return &object.Error{Message: err.Error()}
				}
				return &object.String{Value: string(data)}
			},
		})
	default:
		return true, fmt.Errorf("unknown property or method '%s' on Process", prop)
	}
}
