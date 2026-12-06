package vm

import (
	"fmt"
	"math"
	"math/big"
	"strings"

	"bramandscript/code"
	"bramandscript/object"
)

const maxBigIntShiftBits = 1000000

func (vm *VM) executeBinaryOperation(op code.Opcode) error {
	if vm.sp < 2 {
		return fmt.Errorf("stack underflow during binary operation")
	}
	right := vm.pop()
	left := vm.pop()

	leftType := left.Type()
	rightType := right.Type()

	switch {
	case leftType == object.INTEGER_OBJ && rightType == object.INTEGER_OBJ:
		return vm.executeBinaryIntegerOperation(op, left, right)
	case (leftType == object.INTEGER_OBJ || leftType == object.FLOAT_OBJ) &&
		(rightType == object.INTEGER_OBJ || rightType == object.FLOAT_OBJ):
		return vm.executeBinaryFloatOperation(op, left, right)
	case leftType == object.STRING_OBJ:
		if op == code.OpAdd {
			return vm.executeStringConcatenation(left, right)
		}
		return fmt.Errorf("unsupported operator %d for strings", op)
	case leftType == object.BYTES_OBJ || rightType == object.BYTES_OBJ:
		if op == code.OpAdd {
			return vm.executeBytesConcatenation(left, right)
		}
		return fmt.Errorf("unsupported operator %d for bytes", op)
	case rightType == object.STRING_OBJ:
		if op == code.OpAdd {
			return vm.executeStringConcatenation(left, right)
		}
		return fmt.Errorf("unsupported operator %d for strings", op)
	case leftType == object.BIG_FLOAT_OBJ || rightType == object.BIG_FLOAT_OBJ ||
		((leftType == object.BIG_INT_OBJ || rightType == object.BIG_INT_OBJ) &&
			(leftType == object.FLOAT_OBJ || rightType == object.FLOAT_OBJ)):
		return vm.executeBinaryBigFloatOperation(op, left, right)
	case leftType == object.BIG_INT_OBJ || rightType == object.BIG_INT_OBJ:
		return vm.executeBinaryBigIntOperation(op, left, right)
	case leftType == object.ARRAY_OBJ && rightType == object.ARRAY_OBJ:
		if op == code.OpAdd {
			return vm.executeArrayConcatenation(left, right)
		}
		return fmt.Errorf("unsupported operator %d for arrays", op)
	case leftType == object.MATRIX_OBJ || rightType == object.MATRIX_OBJ:
		return vm.executeBinaryMatrixOperation(op, left, right)
	case leftType == object.VECTOR_OBJ || rightType == object.VECTOR_OBJ:
		return vm.executeBinaryVectorOperation(op, left, right)
	default:
		return fmt.Errorf("unsupported types for binary operation: %s %d %s",
			leftType, op, rightType)
	}
}

func (vm *VM) executeBinaryMatrixOperation(op code.Opcode, left, right object.Object) error {
	if leftM, ok := left.(*object.Matrix); ok {
		if rightM, ok := right.(*object.Matrix); ok {
			switch op {
			case code.OpMul:
				res, err := leftM.Mul(rightM)
				if err != nil {
					return err
				}
				return vm.push(res)
			case code.OpAdd:
				res, err := leftM.Add(rightM)
				if err != nil {
					return err
				}
				return vm.push(res)
			case code.OpSub:
				res, err := leftM.Sub(rightM)
				if err != nil {
					return err
				}
				return vm.push(res)
			default:
				return fmt.Errorf("unsupported operator %d for Matrix * Matrix", op)
			}
		}
		if rightV, ok := right.(*object.Vector); ok {
			if op == code.OpMul {
				res, err := leftM.MulVec(rightV)
				if err != nil {
					return err
				}
				return vm.push(res)
			}
			return fmt.Errorf("unsupported operator %d for Matrix and Vector", op)
		}
		if s, ok := toFloat(right); ok {
			if op == code.OpMul {
				return vm.push(leftM.Scale(s))
			}
			return fmt.Errorf("unsupported operator %d for Matrix and scalar", op)
		}
	} else if rightM, ok := right.(*object.Matrix); ok {
		if s, ok := toFloat(left); ok {
			if op == code.OpMul {
				return vm.push(rightM.Scale(s))
			}
			return fmt.Errorf("unsupported operator %d for scalar and Matrix", op)
		}
	}
	return fmt.Errorf("unsupported types for matrix operation: %s %d %s", left.Type(), op, right.Type())
}

func (vm *VM) executeBinaryVectorOperation(op code.Opcode, left, right object.Object) error {
	if leftV, ok := left.(*object.Vector); ok {
		if rightV, ok := right.(*object.Vector); ok {
			switch op {
			case code.OpAdd:
				res, err := leftV.Add(rightV)
				if err != nil {
					return err
				}
				return vm.push(res)
			case code.OpSub:
				res, err := leftV.Sub(rightV)
				if err != nil {
					return err
				}
				return vm.push(res)
			case code.OpMul:
				d, err := leftV.Dot(rightV)
				if err != nil {
					return err
				}
				return vm.push(&object.Float{Value: d})
			default:
				return fmt.Errorf("unsupported operator %d for Vector and Vector", op)
			}
		}
		if s, ok := toFloat(right); ok {
			if op == code.OpMul {
				return vm.push(leftV.Scale(s))
			}
			return fmt.Errorf("unsupported operator %d for Vector and scalar", op)
		}
	} else if rightV, ok := right.(*object.Vector); ok {
		if s, ok := toFloat(left); ok {
			if op == code.OpMul {
				return vm.push(rightV.Scale(s))
			}
			return fmt.Errorf("unsupported operator %d for scalar and Vector", op)
		}
	}
	return fmt.Errorf("unsupported types for vector operation: %s %d %s", left.Type(), op, right.Type())
}

func (vm *VM) executeBinaryIntegerOperation(op code.Opcode, left, right object.Object) error {
	leftVal := left.(*object.Integer).Value
	rightVal := right.(*object.Integer).Value

	var result int64

	switch op {
	case code.OpAdd:
		if (rightVal > 0 && leftVal > math.MaxInt64-rightVal) || (rightVal < 0 && leftVal < math.MinInt64-rightVal) {
			b := new(big.Int).Add(big.NewInt(leftVal), big.NewInt(rightVal))
			return vm.push(&object.BigInt{Value: b})
		}
		result = leftVal + rightVal

	case code.OpSub:
		if (rightVal < 0 && leftVal > math.MaxInt64+rightVal) || (rightVal > 0 && leftVal < math.MinInt64+rightVal) {
			b := new(big.Int).Sub(big.NewInt(leftVal), big.NewInt(rightVal))
			return vm.push(&object.BigInt{Value: b})
		}
		result = leftVal - rightVal

	case code.OpMul:
		if leftVal != 0 && rightVal != 0 {
			if (leftVal == math.MinInt64 && rightVal == -1) || (rightVal == math.MinInt64 && leftVal == -1) {
				b := new(big.Int).Mul(big.NewInt(leftVal), big.NewInt(rightVal))
				return vm.push(&object.BigInt{Value: b})
			}
			res := leftVal * rightVal
			if res/leftVal != rightVal {
				b := new(big.Int).Mul(big.NewInt(leftVal), big.NewInt(rightVal))
				return vm.push(&object.BigInt{Value: b})
			}
			result = res
		} else {
			result = 0
		}

	case code.OpDiv:
		if rightVal == 0 {
			return fmt.Errorf("division by zero")
		}
		if leftVal == math.MinInt64 && rightVal == -1 {
			b := new(big.Int).Neg(big.NewInt(math.MinInt64))
			return vm.push(&object.BigInt{Value: b})
		}
		result = leftVal / rightVal

	case code.OpMod:
		if rightVal == 0 {
			return fmt.Errorf("modulo by zero")
		}
		if leftVal == math.MinInt64 && rightVal == -1 {
			result = 0
			break
		}
		result = leftVal % rightVal

	case code.OpPow:
		if rightVal < 0 {
			if leftVal == 0 {
				return fmt.Errorf("division by zero")
			}
			if leftVal == 1 {
				return vm.push(&object.Integer{Value: 1})
			}
			if leftVal == -1 {
				if rightVal%2 == 0 {
					return vm.push(&object.Integer{Value: 1})
				}
				return vm.push(&object.Integer{Value: -1})
			}
			return vm.push(&object.Float{Value: math.Pow(float64(leftVal), float64(rightVal))})
		}
		if rightVal == 0 {
			return vm.push(&object.Integer{Value: 1})
		}
		if leftVal == 0 {
			return vm.push(&object.Integer{Value: 0})
		}
		if leftVal == 1 {
			return vm.push(&object.Integer{Value: 1})
		}
		if leftVal == -1 {
			if rightVal%2 == 0 {
				return vm.push(&object.Integer{Value: 1})
			}
			return vm.push(&object.Integer{Value: -1})
		}
		if rightVal > 1000000 {
			return fmt.Errorf("exponent too large for integer pow (maximum exponent is 1000000)")
		}
		b := new(big.Int).Exp(big.NewInt(leftVal), big.NewInt(rightVal), nil)
		if b.IsInt64() {
			return vm.push(&object.Integer{Value: b.Int64()})
		}
		return vm.push(&object.BigInt{Value: b})

	case code.OpBitAnd:
		result = leftVal & rightVal
	case code.OpBitOr:
		result = leftVal | rightVal
	case code.OpBitXor:
		result = leftVal ^ rightVal
	case code.OpShiftLeft:
		if rightVal < 0 || rightVal > maxBigIntShiftBits {
			return fmt.Errorf("shift count out of range: %d (must be 0..%d)", rightVal, maxBigIntShiftBits)
		}
		if leftVal == 0 {
			result = 0
			break
		}
		if rightVal >= 64 || leftVal > (math.MaxInt64>>uint(rightVal)) || leftVal < (math.MinInt64>>uint(rightVal)) {
			b := new(big.Int).Lsh(big.NewInt(leftVal), uint(rightVal))
			if b.IsInt64() {
				return vm.push(&object.Integer{Value: b.Int64()})
			}
			return vm.push(&object.BigInt{Value: b})
		}
		result = leftVal << uint(rightVal)

	case code.OpShiftRight:
		if rightVal < 0 || rightVal > maxBigIntShiftBits {
			return fmt.Errorf("shift count out of range: %d (must be 0..%d)", rightVal, maxBigIntShiftBits)
		}
		if rightVal >= 64 {
			if leftVal < 0 {
				result = -1
			} else {
				result = 0
			}
		} else {
			result = leftVal >> uint(rightVal)
		}
	default:
		return fmt.Errorf("unknown integer operator: %d", op)
	}

	return vm.push(&object.Integer{Value: result})
}

func (vm *VM) executeBinaryFloatOperation(op code.Opcode, left, right object.Object) error {
	var leftVal, rightVal float64

	if l, ok := left.(*object.Integer); ok {
		leftVal = float64(l.Value)
	} else {
		leftVal = left.(*object.Float).Value
	}

	if r, ok := right.(*object.Integer); ok {
		rightVal = float64(r.Value)
	} else {
		rightVal = right.(*object.Float).Value
	}

	var result float64

	switch op {
	case code.OpAdd:
		result = leftVal + rightVal
	case code.OpSub:
		result = leftVal - rightVal
	case code.OpMul:
		result = leftVal * rightVal
	case code.OpDiv:
		if rightVal == 0 {
			return fmt.Errorf("division by zero")
		}
		result = leftVal / rightVal
	case code.OpMod:
		if rightVal == 0 {
			return fmt.Errorf("modulo by zero")
		}
		result = math.Mod(leftVal, rightVal)
	case code.OpPow:
		result = math.Pow(leftVal, rightVal)
	default:
		return fmt.Errorf("unknown float operator: %d", op)
	}

	return vm.push(&object.Float{Value: result})
}

func toBigInt(obj object.Object) (*big.Int, bool) {
	switch o := obj.(type) {
	case *object.BigInt:
		if o.Value == nil {
			return nil, false
		}
		return new(big.Int).Set(o.Value), true
	case *object.Integer:
		return big.NewInt(o.Value), true
	case *object.String:
		s := strings.TrimSpace(o.Value)
		base := 10
		clean := s
		if strings.HasPrefix(clean, "+") || strings.HasPrefix(clean, "-") {
			clean = clean[1:]
		}
		if strings.HasPrefix(clean, "0x") || strings.HasPrefix(clean, "0X") ||
			strings.HasPrefix(clean, "0b") || strings.HasPrefix(clean, "0B") ||
			strings.HasPrefix(clean, "0o") || strings.HasPrefix(clean, "0O") {
			base = 0
		}
		bi := new(big.Int)
		if _, ok := bi.SetString(s, base); ok {
			return bi, true
		}
		return nil, false
	default:
		return nil, false
	}
}

func toBigFloat(obj object.Object) (*big.Float, bool) {
	switch o := obj.(type) {
	case *object.BigFloat:
		if o.Value == nil {
			return nil, false
		}
		return new(big.Float).Set(o.Value), true
	case *object.BigInt:
		if o.Value == nil {
			return nil, false
		}
		return new(big.Float).SetInt(o.Value), true
	case *object.Integer:
		return new(big.Float).SetInt64(o.Value), true
	case *object.Float:
		if math.IsNaN(o.Value) {
			return nil, false
		}
		return new(big.Float).SetFloat64(o.Value), true
	case *object.String:
		bf := new(big.Float)
		if _, ok := bf.SetString(strings.TrimSpace(o.Value)); ok {
			return bf, true
		}
		return nil, false
	default:
		return nil, false
	}
}

func (vm *VM) executeBinaryBigIntOperation(op code.Opcode, left, right object.Object) error {
	leftVal, ok1 := toBigInt(left)
	rightVal, ok2 := toBigInt(right)
	if !ok1 || !ok2 {
		return fmt.Errorf("type mismatch: %s and %s for BigInt operation", left.Type(), right.Type())
	}

	result := new(big.Int)
	switch op {
	case code.OpAdd:
		result.Add(leftVal, rightVal)
	case code.OpSub:
		result.Sub(leftVal, rightVal)
	case code.OpMul:
		result.Mul(leftVal, rightVal)
	case code.OpDiv:
		if rightVal.Sign() == 0 {
			return fmt.Errorf("division by zero")
		}
		result.Quo(leftVal, rightVal)
	case code.OpMod:
		if rightVal.Sign() == 0 {
			return fmt.Errorf("division by zero")
		}
		result.Rem(leftVal, rightVal)
	case code.OpPow:
		if rightVal.Sign() < 0 {
			return fmt.Errorf("negative exponent not supported for BigInt pow")
		}
		if rightVal.BitLen() > 24 || rightVal.Cmp(big.NewInt(1000000)) > 0 {
			return fmt.Errorf("exponent too large for BigInt pow (maximum exponent is 1000000)")
		}
		result.Exp(leftVal, rightVal, nil)
	case code.OpBitAnd:
		result.And(leftVal, rightVal)
	case code.OpBitOr:
		result.Or(leftVal, rightVal)
	case code.OpBitXor:
		result.Xor(leftVal, rightVal)
	case code.OpShiftLeft:
		if !rightVal.IsInt64() || rightVal.Int64() < 0 || rightVal.Int64() > maxBigIntShiftBits {
			return fmt.Errorf("invalid shift count: %s (must be 0..%d)", rightVal.String(), maxBigIntShiftBits)
		}
		result.Lsh(leftVal, uint(rightVal.Int64()))
	case code.OpShiftRight:
		if !rightVal.IsInt64() || rightVal.Int64() < 0 || rightVal.Int64() > maxBigIntShiftBits {
			return fmt.Errorf("invalid shift count: %s (must be 0..%d)", rightVal.String(), maxBigIntShiftBits)
		}
		result.Rsh(leftVal, uint(rightVal.Int64()))
	default:
		return fmt.Errorf("unknown big int operator: %d", op)
	}

	if result.IsInt64() {
		return vm.push(&object.Integer{Value: result.Int64()})
	}
	return vm.push(&object.BigInt{Value: result})
}

func (vm *VM) executeBinaryBigFloatOperation(op code.Opcode, left, right object.Object) (err error) {
	if lf, ok := left.(*object.Float); ok && math.IsNaN(lf.Value) {
		return fmt.Errorf("cannot perform BigFloat operation with NaN")
	}
	if rf, ok := right.(*object.Float); ok && math.IsNaN(rf.Value) {
		return fmt.Errorf("cannot perform BigFloat operation with NaN")
	}
	leftVal, ok1 := toBigFloat(left)
	rightVal, ok2 := toBigFloat(right)
	if !ok1 || !ok2 {
		return fmt.Errorf("type mismatch: %s and %s for BigFloat operation", left.Type(), right.Type())
	}

	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("invalid BigFloat arithmetic: %v", r)
		}
	}()

	result := new(big.Float)
	switch op {
	case code.OpAdd:
		if leftVal.IsInf() && rightVal.IsInf() && leftVal.Sign() != rightVal.Sign() {
			return fmt.Errorf("indeterminate Inf + (-Inf) in BigFloat")
		}
		result.Add(leftVal, rightVal)
	case code.OpSub:
		if leftVal.IsInf() && rightVal.IsInf() && leftVal.Sign() == rightVal.Sign() {
			return fmt.Errorf("indeterminate Inf - Inf in BigFloat")
		}
		result.Sub(leftVal, rightVal)
	case code.OpMul:
		if (leftVal.IsInf() && rightVal.Sign() == 0) || (rightVal.IsInf() && leftVal.Sign() == 0) {
			return fmt.Errorf("indeterminate Inf * 0 in BigFloat")
		}
		result.Mul(leftVal, rightVal)
	case code.OpDiv:
		if rightVal.Sign() == 0 {
			return fmt.Errorf("division by zero")
		}
		if leftVal.IsInf() && rightVal.IsInf() {
			return fmt.Errorf("indeterminate Inf / Inf in BigFloat")
		}
		result.Quo(leftVal, rightVal)
	default:
		return fmt.Errorf("unknown big float operator: %d", op)
	}

	return vm.push(&object.BigFloat{Value: result})
}

func (vm *VM) executeBytesConcatenation(left, right object.Object) error {
	var leftBytes, rightBytes []byte
	switch l := left.(type) {
	case *object.Bytes:
		l.Mu.RLock()
		leftBytes = make([]byte, len(l.Value))
		copy(leftBytes, l.Value)
		l.Mu.RUnlock()
	case *object.String:
		leftBytes = []byte(l.Value)
	default:
		return fmt.Errorf("unsupported types for bytes concatenation: %s + %s", left.Type(), right.Type())
	}

	switch r := right.(type) {
	case *object.Bytes:
		r.Mu.RLock()
		rightBytes = make([]byte, len(r.Value))
		copy(rightBytes, r.Value)
		r.Mu.RUnlock()
	case *object.String:
		rightBytes = []byte(r.Value)
	default:
		return fmt.Errorf("unsupported types for bytes concatenation: %s + %s", left.Type(), right.Type())
	}

	combined := make([]byte, len(leftBytes)+len(rightBytes))
	copy(combined, leftBytes)
	copy(combined[len(leftBytes):], rightBytes)
	return vm.push(&object.Bytes{Value: combined})
}

func (vm *VM) executeStringConcatenation(left, right object.Object) error {
	return vm.push(&object.String{Value: left.Inspect() + right.Inspect()})
}

func (vm *VM) executeArrayConcatenation(left, right object.Object) error {
	leftArr := left.(*object.Array)
	rightArr := right.(*object.Array)

	leftArr.Mu.RLock()
	leftElems := make([]object.Object, len(leftArr.Elements))
	copy(leftElems, leftArr.Elements)
	leftArr.Mu.RUnlock()

	var rightElems []object.Object
	if leftArr == rightArr {
		rightElems = leftElems
	} else {
		rightArr.Mu.RLock()
		rightElems = make([]object.Object, len(rightArr.Elements))
		copy(rightElems, rightArr.Elements)
		rightArr.Mu.RUnlock()
	}

	elements := make([]object.Object, len(leftElems)+len(rightElems))
	copy(elements, leftElems)
	copy(elements[len(leftElems):], rightElems)
	return vm.push(&object.Array{Elements: elements})
}

func isNumericType(t object.ObjectType) bool {
	return t == object.INTEGER_OBJ || t == object.FLOAT_OBJ || t == object.BIG_INT_OBJ || t == object.BIG_FLOAT_OBJ
}

func (vm *VM) executeComparison(op code.Opcode) error {
	right := vm.pop()
	left := vm.pop()

	if left.Type() == object.NULL_OBJ || right.Type() == object.NULL_OBJ {
		switch op {
		case code.OpEqual:
			return vm.push(nativeBoolToBooleanObject(left.Type() == object.NULL_OBJ && right.Type() == object.NULL_OBJ))
		case code.OpNotEqual:
			return vm.push(nativeBoolToBooleanObject(!(left.Type() == object.NULL_OBJ && right.Type() == object.NULL_OBJ)))
		default:
			return vm.push(False)
		}
	}

	leftType := left.Type()
	rightType := right.Type()

	if leftType == object.INTEGER_OBJ && rightType == object.INTEGER_OBJ {
		return vm.executeIntegerComparison(op, left, right)
	}
	if (leftType == object.INTEGER_OBJ || leftType == object.FLOAT_OBJ) &&
		(rightType == object.INTEGER_OBJ || rightType == object.FLOAT_OBJ) {
		return vm.executeFloatComparison(op, left, right)
	}
	if isNumericType(leftType) && isNumericType(rightType) {
		if leftType == object.BIG_FLOAT_OBJ || rightType == object.BIG_FLOAT_OBJ ||
			((leftType == object.BIG_INT_OBJ || rightType == object.BIG_INT_OBJ) &&
				(leftType == object.FLOAT_OBJ || rightType == object.FLOAT_OBJ)) {
			return vm.executeBigFloatComparison(op, left, right)
		}
		if leftType == object.BIG_INT_OBJ || rightType == object.BIG_INT_OBJ {
			return vm.executeBigIntComparison(op, left, right)
		}
	}
	if leftType == object.STRING_OBJ && rightType == object.STRING_OBJ {
		return vm.executeStringComparison(op, left, right)
	}

	switch op {
	case code.OpEqual:
		return vm.push(nativeBoolToBooleanObject(ObjectsEqual(left, right)))
	case code.OpNotEqual:
		return vm.push(nativeBoolToBooleanObject(!ObjectsEqual(left, right)))
	default:
		return fmt.Errorf("unknown comparison operator: %d (%s %s)", op, left.Type(), right.Type())
	}
}

func (vm *VM) executeStringComparison(op code.Opcode, left, right object.Object) error {
	leftVal := left.(*object.String).Value
	rightVal := right.(*object.String).Value

	switch op {
	case code.OpEqual:
		return vm.push(nativeBoolToBooleanObject(leftVal == rightVal))
	case code.OpNotEqual:
		return vm.push(nativeBoolToBooleanObject(leftVal != rightVal))
	case code.OpGreaterThan:
		return vm.push(nativeBoolToBooleanObject(leftVal > rightVal))
	case code.OpGreaterThanEqual:
		return vm.push(nativeBoolToBooleanObject(leftVal >= rightVal))
	default:
		return fmt.Errorf("unknown string comparison operator: %d", op)
	}
}

func (vm *VM) executeIntegerComparison(op code.Opcode, left, right object.Object) error {
	leftVal := left.(*object.Integer).Value
	rightVal := right.(*object.Integer).Value

	switch op {
	case code.OpEqual:
		return vm.push(nativeBoolToBooleanObject(leftVal == rightVal))
	case code.OpNotEqual:
		return vm.push(nativeBoolToBooleanObject(leftVal != rightVal))
	case code.OpGreaterThan:
		return vm.push(nativeBoolToBooleanObject(leftVal > rightVal))
	case code.OpGreaterThanEqual:
		return vm.push(nativeBoolToBooleanObject(leftVal >= rightVal))
	default:
		return fmt.Errorf("unknown integer comparison operator: %d", op)
	}
}

func (vm *VM) executeFloatComparison(op code.Opcode, left, right object.Object) error {
	var leftVal, rightVal float64
	if l, ok := left.(*object.Integer); ok {
		leftVal = float64(l.Value)
	} else {
		leftVal = left.(*object.Float).Value
	}
	if r, ok := right.(*object.Integer); ok {
		rightVal = float64(r.Value)
	} else {
		rightVal = right.(*object.Float).Value
	}

	switch op {
	case code.OpEqual:
		return vm.push(nativeBoolToBooleanObject(leftVal == rightVal))
	case code.OpNotEqual:
		return vm.push(nativeBoolToBooleanObject(leftVal != rightVal))
	case code.OpGreaterThan:
		return vm.push(nativeBoolToBooleanObject(leftVal > rightVal))
	case code.OpGreaterThanEqual:
		return vm.push(nativeBoolToBooleanObject(leftVal >= rightVal))
	default:
		return fmt.Errorf("unknown float comparison operator: %d", op)
	}
}

func (vm *VM) executeBigIntComparison(op code.Opcode, left, right object.Object) error {
	leftVal, ok1 := toBigInt(left)
	rightVal, ok2 := toBigInt(right)
	if !ok1 || !ok2 {
		return fmt.Errorf("type mismatch: cannot compare %s with %s", left.Type(), right.Type())
	}

	cmp := leftVal.Cmp(rightVal)
	switch op {
	case code.OpEqual:
		return vm.push(nativeBoolToBooleanObject(cmp == 0))
	case code.OpNotEqual:
		return vm.push(nativeBoolToBooleanObject(cmp != 0))
	case code.OpGreaterThan:
		return vm.push(nativeBoolToBooleanObject(cmp > 0))
	case code.OpGreaterThanEqual:
		return vm.push(nativeBoolToBooleanObject(cmp >= 0))
	default:
		return fmt.Errorf("unknown comparison operator: %d", op)
	}
}

func (vm *VM) executeBigFloatComparison(op code.Opcode, left, right object.Object) (err error) {
	if lf, ok := left.(*object.Float); ok && math.IsNaN(lf.Value) {
		switch op {
		case code.OpNotEqual:
			return vm.push(True)
		case code.OpEqual, code.OpGreaterThan, code.OpGreaterThanEqual:
			return vm.push(False)
		default:
			return fmt.Errorf("unknown comparison operator: %d", op)
		}
	}
	if rf, ok := right.(*object.Float); ok && math.IsNaN(rf.Value) {
		switch op {
		case code.OpNotEqual:
			return vm.push(True)
		case code.OpEqual, code.OpGreaterThan, code.OpGreaterThanEqual:
			return vm.push(False)
		default:
			return fmt.Errorf("unknown comparison operator: %d", op)
		}
	}

	leftVal, ok1 := toBigFloat(left)
	rightVal, ok2 := toBigFloat(right)
	if !ok1 || !ok2 {
		return fmt.Errorf("type mismatch: cannot compare %s with %s", left.Type(), right.Type())
	}

	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("invalid BigFloat comparison: %v", r)
		}
	}()

	cmp := leftVal.Cmp(rightVal)
	switch op {
	case code.OpEqual:
		return vm.push(nativeBoolToBooleanObject(cmp == 0))
	case code.OpNotEqual:
		return vm.push(nativeBoolToBooleanObject(cmp != 0))
	case code.OpGreaterThan:
		return vm.push(nativeBoolToBooleanObject(cmp > 0))
	case code.OpGreaterThanEqual:
		return vm.push(nativeBoolToBooleanObject(cmp >= 0))
	default:
		return fmt.Errorf("unknown comparison operator: %d", op)
	}
}

func (vm *VM) executeMinusOperator() error {
	operand := vm.pop()

	switch operand := operand.(type) {
	case *object.Integer:
		if operand.Value == math.MinInt64 {
			b := new(big.Int).Neg(big.NewInt(math.MinInt64))
			return vm.push(&object.BigInt{Value: b})
		}
		return vm.push(&object.Integer{Value: -operand.Value})
	case *object.Float:
		return vm.push(&object.Float{Value: -operand.Value})
	case *object.BigInt:
		res := operand.Neg()
		if res.Value.IsInt64() {
			return vm.push(&object.Integer{Value: res.Value.Int64()})
		}
		return vm.push(res)
	case *object.BigFloat:
		return vm.push(operand.Neg())
	default:
		return fmt.Errorf("unsupported type for negation: %s", operand.Type())
	}
}

func (vm *VM) executeBangOperator() error {
	operand := vm.pop()
	if isTruthy(operand) {
		return vm.push(False)
	}
	return vm.push(True)
}

func (vm *VM) executeBitNotOperator() error {
	operand := vm.pop()
	switch operand := operand.(type) {
	case *object.Integer:
		return vm.push(&object.Integer{Value: ^operand.Value})
	case *object.BigInt:
		res := new(big.Int).Not(operand.Value)
		return vm.push(&object.BigInt{Value: res})
	default:
		return fmt.Errorf("unsupported type for bitwise NOT: %s", operand.Type())
	}
}
