package compiler

import (
	"bramandscript/code"
	"bramandscript/object"
	"bytes"
	"fmt"
	"strings"
)

// FormatBytecode renders a complete disassembled representation of Bytecode,
// including instructions, constant values, and nested functions.
func FormatBytecode(bc *Bytecode) string {
	if bc == nil {
		return ""
	}
	var out bytes.Buffer
	out.WriteString("\n✦ BramandScript Bytecode Disassembly\n")
	out.WriteString("────────────────────────────────────────────────────────────────────────────\n")
	out.WriteString(FormatInstructions(bc.Instructions, bc.Constants, ""))
	out.WriteString("────────────────────────────────────────────────────────────────────────────\n")
	out.WriteString("✦ Constant Pool:\n")
	if len(bc.Constants) == 0 {
		out.WriteString("  (empty)\n")
	} else {
		for i, c := range bc.Constants {
			if c == nil {
				out.WriteString(fmt.Sprintf("  [%03d] %-18s %s\n", i, "NULL", "null"))
				continue
			}
			out.WriteString(fmt.Sprintf("  [%03d] %-18s %s\n", i, c.Type(), c.Inspect()))
			if fn, ok := c.(*object.CompiledFunction); ok && fn != nil {
				out.WriteString(fmt.Sprintf("        Parameters: %d, Locals: %d\n", fn.NumParameters, fn.NumLocals))
				out.WriteString("        Instructions:\n")
				out.WriteString(FormatInstructions(fn.Instructions, bc.Constants, "        "))
			}
		}
	}
	out.WriteString("────────────────────────────────────────────────────────────────────────────\n\n")
	return out.String()
}

// FormatInstructions disassembles bytecode instructions line-by-line with annotations.
func FormatInstructions(ins code.Instructions, constants []object.Object, indent string) string {
	var out bytes.Buffer
	i := 0
	for i < len(ins) {
		def, err := code.Lookup(ins[i])
		if err != nil {
			fmt.Fprintf(&out, "%s%04d ERROR: %s\n", indent, i, err)
			i++
			continue
		}

		operands, read := code.ReadOperands(def, ins[i+1:])
		if len(operands) != len(def.OperandWidths) {
			fmt.Fprintf(&out, "%s%04d %-22s ERROR: truncated operands (got %d, want %d)\n",
				indent, i, def.Name, len(operands), len(def.OperandWidths))
			break
		}

		extra := ""
		switch def.Name {
		case "OpConstant":
			if len(operands) > 0 {
				cIdx := operands[0]
				if cIdx >= 0 && cIdx < len(constants) {
					if constants[cIdx] == nil {
						extra = " ; constant: null"
					} else {
						extra = fmt.Sprintf(" ; constant: %s", constants[cIdx].Inspect())
					}
				}
			}
		case "OpClosure":
			if len(operands) >= 2 {
				cIdx := operands[0]
				numFree := operands[1]
				if cIdx >= 0 && cIdx < len(constants) {
					if fn, ok := constants[cIdx].(*object.CompiledFunction); ok && fn != nil {
						extra = fmt.Sprintf(" ; fn: %s (free: %d)", fn.Name, numFree)
					} else if constants[cIdx] != nil {
						extra = fmt.Sprintf(" ; closure: %s (free: %d)", constants[cIdx].Inspect(), numFree)
					}
				}
			}
		case "OpGetBuiltin":
			if len(operands) > 0 {
				bIdx := operands[0]
				if bIdx >= 0 && bIdx < len(Builtins) {
					extra = fmt.Sprintf(" ; builtin: %s", Builtins[bIdx].Name)
				}
			}
		case "OpSpawnSpread":
			extra = " ; spread-expanded spawn"
		}

		var operandStrs []string
		for _, op := range operands {
			operandStrs = append(operandStrs, fmt.Sprintf("%d", op))
		}
		opStr := strings.Join(operandStrs, " ")

		fmt.Fprintf(&out, "%s%04d %-22s %-12s%s\n", indent, i, def.Name, opStr, extra)
		i += 1 + read
	}
	return out.String()
}
