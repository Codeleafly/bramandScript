package compiler

import (
	"encoding/binary"
	"math"
	"math/big"

	"bramandscript/ast"
	"bramandscript/code"
	"bramandscript/token"
)

func makeFoldedInt(tok token.Token, val *big.Int) *ast.IntegerLiteral {
	if val.IsInt64() {
		return &ast.IntegerLiteral{Token: tok, Value: val.Int64()}
	}
	return &ast.IntegerLiteral{Token: tok, BigValue: new(big.Int).Set(val)}
}

func intLitToBig(lit *ast.IntegerLiteral) *big.Int {
	if lit.BigValue != nil {
		return new(big.Int).Set(lit.BigValue)
	}
	return big.NewInt(lit.Value)
}

func foldIntegerInfix(tok token.Token, op string, intLeft, intRight *ast.IntegerLiteral) ast.Expression {
	// Use arbitrary-precision arithmetic whenever either operand is a BigInt or overflow may occur.
	if intLeft.BigValue != nil || intRight.BigValue != nil {
		b1 := intLitToBig(intLeft)
		b2 := intLitToBig(intRight)
		switch op {
		case "+":
			return makeFoldedInt(tok, new(big.Int).Add(b1, b2))
		case "-":
			return makeFoldedInt(tok, new(big.Int).Sub(b1, b2))
		case "*":
			return makeFoldedInt(tok, new(big.Int).Mul(b1, b2))
		case "/":
			if b2.Sign() == 0 {
				return nil
			}
			return makeFoldedInt(tok, new(big.Int).Quo(b1, b2))
		case "%":
			if b2.Sign() == 0 {
				return nil
			}
			return makeFoldedInt(tok, new(big.Int).Rem(b1, b2))
		case "**":
			if b2.Sign() < 0 || b2.Cmp(big.NewInt(100)) > 0 {
				return nil
			}
			if b1.BitLen()*int(b2.Int64()) > 4096 {
				return nil
			}
			return makeFoldedInt(tok, new(big.Int).Exp(b1, b2, nil))
		case "&":
			return makeFoldedInt(tok, new(big.Int).And(b1, b2))
		case "|":
			return makeFoldedInt(tok, new(big.Int).Or(b1, b2))
		case "^":
			return makeFoldedInt(tok, new(big.Int).Xor(b1, b2))
		case "<<":
			if !b2.IsInt64() || b2.Int64() < 0 || b2.Int64() > 4096 {
				return nil
			}
			return makeFoldedInt(tok, new(big.Int).Lsh(b1, uint(b2.Int64())))
		case ">>":
			if !b2.IsInt64() || b2.Int64() < 0 || b2.Int64() > 4096 {
				return nil
			}
			return makeFoldedInt(tok, new(big.Int).Rsh(b1, uint(b2.Int64())))
		case "==":
			return &ast.BooleanLiteral{Token: tok, Value: b1.Cmp(b2) == 0}
		case "!=":
			return &ast.BooleanLiteral{Token: tok, Value: b1.Cmp(b2) != 0}
		case "<":
			return &ast.BooleanLiteral{Token: tok, Value: b1.Cmp(b2) < 0}
		case ">":
			return &ast.BooleanLiteral{Token: tok, Value: b1.Cmp(b2) > 0}
		case "<=":
			return &ast.BooleanLiteral{Token: tok, Value: b1.Cmp(b2) <= 0}
		case ">=":
			return &ast.BooleanLiteral{Token: tok, Value: b1.Cmp(b2) >= 0}
		}
		return nil
	}

	v1 := intLeft.Value
	v2 := intRight.Value
	switch op {
	case "+":
		if (v2 > 0 && v1 > math.MaxInt64-v2) || (v2 < 0 && v1 < math.MinInt64-v2) {
			return makeFoldedInt(tok, new(big.Int).Add(big.NewInt(v1), big.NewInt(v2)))
		}
		return &ast.IntegerLiteral{Token: tok, Value: v1 + v2}
	case "-":
		if (v2 < 0 && v1 > math.MaxInt64+v2) || (v2 > 0 && v1 < math.MinInt64+v2) {
			return makeFoldedInt(tok, new(big.Int).Sub(big.NewInt(v1), big.NewInt(v2)))
		}
		return &ast.IntegerLiteral{Token: tok, Value: v1 - v2}
	case "*":
		if v1 != 0 && v2 != 0 {
			if (v1 == math.MinInt64 && v2 == -1) || (v2 == math.MinInt64 && v1 == -1) {
				return makeFoldedInt(tok, new(big.Int).Mul(big.NewInt(v1), big.NewInt(v2)))
			}
			res := v1 * v2
			if res/v1 != v2 {
				return makeFoldedInt(tok, new(big.Int).Mul(big.NewInt(v1), big.NewInt(v2)))
			}
			return &ast.IntegerLiteral{Token: tok, Value: res}
		}
		return &ast.IntegerLiteral{Token: tok, Value: 0}
	case "/":
		if v2 == 0 {
			return nil
		}
		if v1 == math.MinInt64 && v2 == -1 {
			return makeFoldedInt(tok, new(big.Int).Neg(big.NewInt(math.MinInt64)))
		}
		return &ast.IntegerLiteral{Token: tok, Value: v1 / v2}
	case "%":
		if v2 == 0 {
			return nil
		}
		if v1 == math.MinInt64 && v2 == -1 {
			return &ast.IntegerLiteral{Token: tok, Value: 0}
		}
		return &ast.IntegerLiteral{Token: tok, Value: v1 % v2}
	case "**":
		if v2 < 0 || v2 > 100 {
			return nil
		}
		b1 := big.NewInt(v1)
		if b1.BitLen()*int(v2) > 4096 {
			return nil
		}
		return makeFoldedInt(tok, new(big.Int).Exp(b1, big.NewInt(v2), nil))
	case "&":
		return &ast.IntegerLiteral{Token: tok, Value: v1 & v2}
	case "|":
		return &ast.IntegerLiteral{Token: tok, Value: v1 | v2}
	case "^":
		return &ast.IntegerLiteral{Token: tok, Value: v1 ^ v2}
	case "<<":
		if v2 < 0 || v2 > 1024 {
			return nil
		}
		if v2 >= 64 || (v1 != 0 && (v1 > (math.MaxInt64>>uint(v2)) || v1 < (math.MinInt64>>uint(v2)))) {
			return makeFoldedInt(tok, new(big.Int).Lsh(big.NewInt(v1), uint(v2)))
		}
		return &ast.IntegerLiteral{Token: tok, Value: v1 << uint(v2)}
	case ">>":
		if v2 >= 0 && v2 < 64 {
			return &ast.IntegerLiteral{Token: tok, Value: v1 >> uint(v2)}
		}
	case "==":
		return &ast.BooleanLiteral{Token: tok, Value: v1 == v2}
	case "!=":
		return &ast.BooleanLiteral{Token: tok, Value: v1 != v2}
	case "<":
		return &ast.BooleanLiteral{Token: tok, Value: v1 < v2}
	case ">":
		return &ast.BooleanLiteral{Token: tok, Value: v1 > v2}
	case "<=":
		return &ast.BooleanLiteral{Token: tok, Value: v1 <= v2}
	case ">=":
		return &ast.BooleanLiteral{Token: tok, Value: v1 >= v2}
	}
	return nil
}

// FoldConstants performs compile-time evaluation of constant expressions in the AST.
func FoldConstants(node ast.Node) ast.Node {
	if node == nil {
		return nil
	}

	switch n := node.(type) {
	case *ast.InfixExpression:
		if n.Left == nil || n.Right == nil {
			return n
		}
		leftExpr, ok := FoldConstants(n.Left).(ast.Expression)
		if !ok {
			return n
		}
		rightExpr, ok := FoldConstants(n.Right).(ast.Expression)
		if !ok {
			return n
		}
		foldedNode := n
		if leftExpr != n.Left || rightExpr != n.Right {
			foldedNode = &ast.InfixExpression{
				Token:    n.Token,
				Left:     leftExpr,
				Operator: n.Operator,
				Right:    rightExpr,
			}
		}

		// Integer op Integer (including BigInt & int64 overflow promotion)
		intLeft, okLeft := leftExpr.(*ast.IntegerLiteral)
		intRight, okRight := rightExpr.(*ast.IntegerLiteral)
		if okLeft && okRight {
			if folded := foldIntegerInfix(n.Token, n.Operator, intLeft, intRight); folded != nil {
				return folded
			}
		}

		// Float op Float
		floatLeft, okFLeft := leftExpr.(*ast.FloatLiteral)
		floatRight, okFRight := rightExpr.(*ast.FloatLiteral)
		if okFLeft && okFRight {
			v1 := floatLeft.Value
			v2 := floatRight.Value
			if !math.IsNaN(v1) && !math.IsNaN(v2) && !math.IsInf(v1, 0) && !math.IsInf(v2, 0) {
				switch n.Operator {
				case "+":
					if res := v1 + v2; !math.IsNaN(res) && !math.IsInf(res, 0) {
						return &ast.FloatLiteral{Token: n.Token, Value: res}
					}
				case "-":
					if res := v1 - v2; !math.IsNaN(res) && !math.IsInf(res, 0) {
						return &ast.FloatLiteral{Token: n.Token, Value: res}
					}
				case "*":
					if res := v1 * v2; !math.IsNaN(res) && !math.IsInf(res, 0) {
						return &ast.FloatLiteral{Token: n.Token, Value: res}
					}
				case "/":
					if v2 != 0.0 {
						if res := v1 / v2; !math.IsNaN(res) && !math.IsInf(res, 0) {
							return &ast.FloatLiteral{Token: n.Token, Value: res}
						}
					}
				case "**":
					if res := math.Pow(v1, v2); !math.IsNaN(res) && !math.IsInf(res, 0) {
						return &ast.FloatLiteral{Token: n.Token, Value: res}
					}
				case "==":
					return &ast.BooleanLiteral{Token: n.Token, Value: v1 == v2}
				case "!=":
					return &ast.BooleanLiteral{Token: n.Token, Value: v1 != v2}
				case "<":
					return &ast.BooleanLiteral{Token: n.Token, Value: v1 < v2}
				case ">":
					return &ast.BooleanLiteral{Token: n.Token, Value: v1 > v2}
				case "<=":
					return &ast.BooleanLiteral{Token: n.Token, Value: v1 <= v2}
				case ">=":
					return &ast.BooleanLiteral{Token: n.Token, Value: v1 >= v2}
				}
			}
		}

		// String concatenation
		strLeft, okSLeft := leftExpr.(*ast.StringLiteral)
		strRight, okSRight := rightExpr.(*ast.StringLiteral)
		if okSLeft && okSRight {
			switch n.Operator {
			case "+":
				return &ast.StringLiteral{Token: n.Token, Value: strLeft.Value + strRight.Value}
			case "==":
				return &ast.BooleanLiteral{Token: n.Token, Value: strLeft.Value == strRight.Value}
			case "!=":
				return &ast.BooleanLiteral{Token: n.Token, Value: strLeft.Value != strRight.Value}
			}
		}

		// Boolean equality
		boolLeft, okBLeft := leftExpr.(*ast.BooleanLiteral)
		boolRight, okBRight := rightExpr.(*ast.BooleanLiteral)
		if okBLeft && okBRight {
			switch n.Operator {
			case "==":
				return &ast.BooleanLiteral{Token: n.Token, Value: boolLeft.Value == boolRight.Value}
			case "!=":
				return &ast.BooleanLiteral{Token: n.Token, Value: boolLeft.Value != boolRight.Value}
			}
		}

		return foldedNode

	case *ast.PrefixExpression:
		if n.Right == nil {
			return n
		}
		rightExpr, ok := FoldConstants(n.Right).(ast.Expression)
		if !ok {
			return n
		}
		foldedNode := n
		if rightExpr != n.Right {
			foldedNode = &ast.PrefixExpression{
				Token:    n.Token,
				Operator: n.Operator,
				Right:    rightExpr,
			}
		}

		switch n.Operator {
		case "!":
			if b, ok := rightExpr.(*ast.BooleanLiteral); ok {
				return &ast.BooleanLiteral{Token: n.Token, Value: !b.Value}
			}
		case "-":
			if i, ok := rightExpr.(*ast.IntegerLiteral); ok {
				if i.BigValue != nil {
					return makeFoldedInt(n.Token, new(big.Int).Neg(i.BigValue))
				}
				if i.Value == math.MinInt64 {
					return makeFoldedInt(n.Token, new(big.Int).Neg(big.NewInt(math.MinInt64)))
				}
				return &ast.IntegerLiteral{Token: n.Token, Value: -i.Value}
			}
			if f, ok := rightExpr.(*ast.FloatLiteral); ok {
				if !math.IsNaN(f.Value) && !math.IsInf(f.Value, 0) {
					return &ast.FloatLiteral{Token: n.Token, Value: -f.Value}
				}
			}
		case "~":
			if i, ok := rightExpr.(*ast.IntegerLiteral); ok {
				if i.BigValue != nil {
					return makeFoldedInt(n.Token, new(big.Int).Not(i.BigValue))
				}
				return &ast.IntegerLiteral{Token: n.Token, Value: ^i.Value}
			}
		}
		return foldedNode

	default:
		return node
	}
}

// OptimizeBytecode performs a peephole optimization pass over bytecode instructions.
func OptimizeBytecode(ins code.Instructions) code.Instructions {
	out, _ := OptimizeBytecodeWithSourceMap(ins, nil)
	return out
}

func isJumpOpcode(op code.Opcode) bool {
	return op == code.OpJump || op == code.OpJumpNotTruthy || op == code.OpJumpTruthy ||
		op == code.OpPushHandler || op == code.OpJumpNotNull || op == code.OpJumpNull
}

// OptimizeBytecodeWithSourceMap performs peephole optimization and remaps source line metadata.
func OptimizeBytecodeWithSourceMap(ins code.Instructions, src []int) (code.Instructions, []int) {
	if len(ins) < 2 {
		return ins, src
	}

	// Collect all existing jump targets so we never eliminate an OpPop that a jump lands on.
	jumpTargets := make(map[int]bool)
	for pos := 0; pos < len(ins); {
		op := code.Opcode(ins[pos])
		def, err := code.Lookup(ins[pos])
		if err != nil {
			pos++
			continue
		}
		insLen := 1
		for _, w := range def.OperandWidths {
			insLen += w
		}
		if pos+insLen > len(ins) {
			break
		}
		if isJumpOpcode(op) && pos+9 <= len(ins) {
			u := binary.BigEndian.Uint64(ins[pos+1:])
			if u <= uint64(len(ins)) {
				jumpTargets[int(u)] = true
			}
		}
		pos += insLen
	}

	out := make(code.Instructions, 0, len(ins))
	var outSrc []int
	if src != nil {
		outSrc = make([]int, 0, len(src))
	}
	offsetMap := make([]int, len(ins)+1)
	appendSrc := func(start, end int) {
		if outSrc == nil {
			return
		}
		for k := start; k < end; k++ {
			if k < len(src) {
				outSrc = append(outSrc, src[k])
			} else if len(src) > 0 {
				outSrc = append(outSrc, src[len(src)-1])
			} else {
				outSrc = append(outSrc, 1)
			}
		}
	}
	i := 0
	for i < len(ins) {
		op := code.Opcode(ins[i])
		def, err := code.Lookup(ins[i])
		if err != nil {
			offsetMap[i] = len(out)
			out = append(out, ins[i])
			appendSrc(i, i+1)
			i++
			continue
		}
		insLen := 1
		for _, w := range def.OperandWidths {
			insLen += w
		}
		if i+insLen > len(ins) {
			for k := i; k < len(ins); k++ {
				offsetMap[k] = len(out)
				out = append(out, ins[k])
				appendSrc(k, k+1)
			}
			break
		}

		// Peephole: OpDup followed immediately by OpPop -> cancel both out unless OpPop is a jump target.
		if op == code.OpDup && i+insLen < len(ins) && code.Opcode(ins[i+insLen]) == code.OpPop && !jumpTargets[i+insLen] {
			for k := 0; k < insLen+1; k++ {
				offsetMap[i+k] = len(out)
			}
			i += insLen + 1
			continue
		}

		for k := 0; k < insLen; k++ {
			offsetMap[i+k] = len(out) + k
		}
		out = append(out, ins[i:i+insLen]...)
		appendSrc(i, i+insLen)
		i += insLen
	}
	offsetMap[len(ins)] = len(out)

	// Pass 2: Re-target all jumps according to offsetMap
	j := 0
	for j < len(out) {
		op := code.Opcode(out[j])
		def, err := code.Lookup(out[j])
		if err != nil {
			j++
			continue
		}
		insLen := 1
		for _, w := range def.OperandWidths {
			insLen += w
		}
		if j+insLen > len(out) {
			break
		}
		if isJumpOpcode(op) && j+9 <= len(out) {
			u := binary.BigEndian.Uint64(out[j+1:])
			if u <= uint64(len(ins)) {
				newTarget := offsetMap[int(u)]
				if newTarget >= 0 && newTarget <= len(out) {
					binary.BigEndian.PutUint64(out[j+1:], uint64(newTarget))
				}
			}
		}
		j += insLen
	}
	return out, outSrc
}
