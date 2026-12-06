package code

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
)

type Instructions []byte

type Opcode byte

const (
	OpConstant Opcode = iota
	OpPop

	// Arithmetic
	OpAdd
	OpSub
	OpMul
	OpDiv
	OpMod
	OpPow

	// Booleans & Null
	OpTrue
	OpFalse
	OpNull

	// Comparisons
	OpEqual
	OpNotEqual
	OpGreaterThan
	OpGreaterThanEqual

	// Logical / Unary
	OpMinus
	OpBang
	OpAnd
	OpOr

	// Jumps
	OpJumpNotTruthy
	OpJump

	// Variables
	OpSetGlobal
	OpGetGlobal
	OpSetLocal
	OpGetLocal

	// Data Structures
	OpArray
	OpHash
	OpIndex
	OpSetIndex

	// Functions & Builtins
	OpCall
	OpReturnValue
	OpReturn
	OpGetBuiltin
	OpClosure
	OpGetFree
	OpSetFree

	// Concurrency & Channels
	OpSpawn
	OpSend
	OpReceive

	// Bitwise Operators
	OpBitAnd
	OpBitOr
	OpBitXor
	OpShiftLeft
	OpShiftRight
	OpBitNot

	// Stack & Control Flow
	OpDup
	OpJumpTruthy
	OpCurrentClosure
	OpGetLocalCell
	OpGetFreeCell

	// Exception Handling
	OpPushHandler
	OpPopHandler
	OpThrow

	// Enterprise Null-Coalescing & Optional Jumps
	OpJumpNotNull
	OpJumpNull

	// Enterprise Defer & Spread Opcodes
	OpDefer
	OpSpread

	// Centralized Package & Module Engine Opcodes
	OpModule
	OpEnterPackage
	OpLeavePackage

	// Day 30 & Day 31 Advanced Opcodes
	OpTryPropagate
	OpTuple
	OpAwait

	// Loop-variable per-iteration local definition & spread calls
	OpDefLocal
	OpCallSpread
	OpSpawnSpread
)

type Definition struct {
	Name          string
	OperandWidths []int
}

var definitions = map[Opcode]*Definition{
	OpConstant:         {"OpConstant", []int{8}},
	OpPop:              {"OpPop", []int{}},
	OpAdd:              {"OpAdd", []int{}},
	OpSub:              {"OpSub", []int{}},
	OpMul:              {"OpMul", []int{}},
	OpDiv:              {"OpDiv", []int{}},
	OpMod:              {"OpMod", []int{}},
	OpPow:              {"OpPow", []int{}},
	OpTrue:             {"OpTrue", []int{}},
	OpFalse:            {"OpFalse", []int{}},
	OpNull:             {"OpNull", []int{}},
	OpEqual:            {"OpEqual", []int{}},
	OpNotEqual:         {"OpNotEqual", []int{}},
	OpGreaterThan:      {"OpGreaterThan", []int{}},
	OpGreaterThanEqual: {"OpGreaterThanEqual", []int{}},
	OpMinus:            {"OpMinus", []int{}},
	OpBang:             {"OpBang", []int{}},
	OpAnd:              {"OpAnd", []int{}},
	OpOr:               {"OpOr", []int{}},
	OpJumpNotTruthy:    {"OpJumpNotTruthy", []int{8}},
	OpJump:             {"OpJump", []int{8}},
	OpSetGlobal:        {"OpSetGlobal", []int{8}},
	OpGetGlobal:        {"OpGetGlobal", []int{8}},
	OpSetLocal:         {"OpSetLocal", []int{2}},
	OpGetLocal:         {"OpGetLocal", []int{2}},
	OpArray:            {"OpArray", []int{2}},
	OpHash:             {"OpHash", []int{2}},
	OpIndex:            {"OpIndex", []int{}},
	OpSetIndex:         {"OpSetIndex", []int{}},
	OpCall:             {"OpCall", []int{1}},
	OpReturnValue:      {"OpReturnValue", []int{}},
	OpReturn:           {"OpReturn", []int{}},
	OpGetBuiltin:       {"OpGetBuiltin", []int{2}},
	OpClosure:          {"OpClosure", []int{8, 1}},
	OpGetFree:          {"OpGetFree", []int{1}},
	OpSetFree:          {"OpSetFree", []int{1}},
	OpSpawn:            {"OpSpawn", []int{1}},
	OpSend:             {"OpSend", []int{}},
	OpReceive:          {"OpReceive", []int{}},
	OpBitAnd:           {"OpBitAnd", []int{}},
	OpBitOr:            {"OpBitOr", []int{}},
	OpBitXor:           {"OpBitXor", []int{}},
	OpShiftLeft:        {"OpShiftLeft", []int{}},
	OpShiftRight:       {"OpShiftRight", []int{}},
	OpBitNot:           {"OpBitNot", []int{}},
	OpDup:              {"OpDup", []int{}},
	OpJumpTruthy:       {"OpJumpTruthy", []int{8}},
	OpCurrentClosure:   {"OpCurrentClosure", []int{}},
	OpGetLocalCell:     {"OpGetLocalCell", []int{2}},
	OpGetFreeCell:      {"OpGetFreeCell", []int{1}},
	OpPushHandler:      {"OpPushHandler", []int{8}},
	OpPopHandler:       {"OpPopHandler", []int{}},
	OpThrow:            {"OpThrow", []int{}},
	OpJumpNotNull:      {"OpJumpNotNull", []int{8}},
	OpJumpNull:         {"OpJumpNull", []int{8}},
	OpDefer:            {"OpDefer", []int{2}},
	OpSpread:           {"OpSpread", []int{}},
	OpModule:           {"OpModule", []int{8}},
	OpEnterPackage:     {"OpEnterPackage", []int{8}},
	OpLeavePackage:     {"OpLeavePackage", []int{}},
	OpTryPropagate:     {"OpTryPropagate", []int{}},
	OpTuple:            {"OpTuple", []int{2}},
	OpAwait:            {"OpAwait", []int{}},
	OpDefLocal:         {"OpDefLocal", []int{2}},
	OpCallSpread:       {"OpCallSpread", []int{}},
	OpSpawnSpread:      {"OpSpawnSpread", []int{}},
}

func Lookup(op byte) (*Definition, error) {
	def, ok := definitions[Opcode(op)]
	if !ok {
		return nil, fmt.Errorf("opcode %d undefined", op)
	}
	return def, nil
}

func Make(op Opcode, operands ...int) []byte {
	def, ok := definitions[op]
	if !ok {
		return []byte{}
	}
	if len(operands) != len(def.OperandWidths) {
		return []byte{}
	}

	instructionLen := 1
	for _, w := range def.OperandWidths {
		instructionLen += w
	}

	instruction := make([]byte, instructionLen)
	instruction[0] = byte(op)

	offset := 1
	for i, o := range operands {
		width := def.OperandWidths[i]
		if o < 0 {
			return []byte{}
		}
		switch width {
		case 8:
			binary.BigEndian.PutUint64(instruction[offset:], uint64(o))
		case 4:
			if int64(o) > math.MaxUint32 {
				return []byte{}
			}
			binary.BigEndian.PutUint32(instruction[offset:], uint32(o))
		case 2:
			if o > math.MaxUint16 {
				return []byte{}
			}
			binary.BigEndian.PutUint16(instruction[offset:], uint16(o))
		case 1:
			if o > math.MaxUint8 {
				return []byte{}
			}
			instruction[offset] = byte(o)
		default:
			return []byte{}
		}
		offset += width
	}

	return instruction
}

func ReadOperands(def *Definition, ins Instructions) ([]int, int) {
	if def == nil {
		return nil, 0
	}

	operands := make([]int, 0, len(def.OperandWidths))
	offset := 0

	for _, width := range def.OperandWidths {
		if offset+width > len(ins) {
			return operands, offset
		}
		var val int
		switch width {
		case 8:
			u := binary.BigEndian.Uint64(ins[offset:])
			if u > uint64(math.MaxInt) {
				val = math.MaxInt
			} else {
				val = int(u)
			}
		case 4:
			u := binary.BigEndian.Uint32(ins[offset:])
			if uint64(u) > uint64(math.MaxInt) {
				val = math.MaxInt
			} else {
				val = int(u)
			}
		case 2:
			val = int(binary.BigEndian.Uint16(ins[offset:]))
		case 1:
			val = int(ins[offset])
		default:
			return operands, offset
		}
		operands = append(operands, val)
		offset += width
	}

	return operands, offset
}

func (ins Instructions) String() string {
	var out bytes.Buffer

	i := 0
	for i < len(ins) {
		def, err := Lookup(ins[i])
		if err != nil {
			fmt.Fprintf(&out, "ERROR: %s\n", err)
			i++
			continue
		}

		operands, read := ReadOperands(def, ins[i+1:])
		fmt.Fprintf(&out, "%04d %s\n", i, ins.fmtInstruction(def, operands))
		i += 1 + read
	}

	return out.String()
}

func (ins Instructions) fmtInstruction(def *Definition, operands []int) string {
	operandCount := len(def.OperandWidths)

	if len(operands) != operandCount {
		return fmt.Sprintf("ERROR: operand len %d does not match defined %d",
			len(operands), operandCount)
	}

	switch operandCount {
	case 0:
		return def.Name
	case 1:
		return fmt.Sprintf("%s %d", def.Name, operands[0])
	case 2:
		return fmt.Sprintf("%s %d %d", def.Name, operands[0], operands[1])
	}

	return fmt.Sprintf("ERROR: unhandled operandCount for %s\n", def.Name)
}
