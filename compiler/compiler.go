package compiler

import (
	"fmt"
	"io/fs"

	"bramandscript/ast"
	"bramandscript/code"
	"bramandscript/object"
	"bramandscript/pkg"
	"bramandscript/token"
)

type CompilerError struct {
	File    string
	Line    int
	Col     int
	Message string
	Source  string
}

func (ce *CompilerError) Error() string {
	if ce.File != "" {
		return fmt.Sprintf("%s:%d:%d: %s", ce.File, ce.Line, ce.Col, ce.Message)
	}
	return fmt.Sprintf("line %d, col %d: %s", ce.Line, ce.Col, ce.Message)
}

type EmittedInstruction struct {
	Opcode   code.Opcode
	Position int
}

// ComptimeEvaluator is configured by the VM package to execute comptime AST blocks in an isolated sandbox.
var ComptimeEvaluator func(bc *Bytecode) (object.Object, error)

type CompilationScope struct {
	instructions        code.Instructions
	lastInstruction     EmittedInstruction
	previousInstruction EmittedInstruction
	sourceLines         []int
}

type Bytecode struct {
	Instructions code.Instructions
	Constants    []object.Object
	SourceMap    []int
	NumLocals    int
}

type LoopContext struct {
	continuePos   int
	breakJumps    []int
	continueJumps []int
}

type TryContext struct {
	inTryBody    bool
	finallyBlock *ast.BlockStatement
	loopDepth    int
}

type Compiler struct {
	constants        []object.Object
	symbolTable      *SymbolTable
	rootSymTable     *SymbolTable
	scopes           []CompilationScope
	scopeIndex       int
	loops            []LoopContext
	tryStack         []*TryContext
	iterCount        int
	destructCount    int
	currentLine      int
	importedModules     map[string]bool
	importingModules    map[string]bool
	moduleExports       map[string][]string
	moduleExportSymbols map[string]map[string]Symbol
	moduleSingletons    map[string]Symbol
	moduleInitFns       map[string]int
	compileErr          error
	BaseDir          string
	currentFile      string
	currentSource    string
	Optimize         bool
	moduleFS         fs.FS
	moduleFSBase     string

	currentContract         *object.PackageContract
	importedModulePaths     map[string]string
	importedModuleSources   map[string][]byte
	importedModuleManifests map[string]*pkg.Manifest
}

// SetModuleFS configures an embedded or virtual fs.FS for resolving relative module imports
// when BaseDir starts with baseDir (e.g. standalone REPL modules).
func (c *Compiler) SetModuleFS(fsys fs.FS, baseDir string) {
	c.moduleFS = fsys
	c.moduleFSBase = baseDir
}

func (c *Compiler) rootSymbolTable() *SymbolTable {
	if c.rootSymTable != nil {
		return c.rootSymTable
	}
	return c.symbolTable.globalAllocator()
}

func (c *Compiler) ImportedModulePaths() map[string]string {
	return c.importedModulePaths
}

func (c *Compiler) ImportedModuleSources() map[string][]byte {
	return c.importedModuleSources
}

func (c *Compiler) ImportedModuleManifests() map[string]*pkg.Manifest {
	return c.importedModuleManifests
}

func (c *Compiler) SetBaseDir(dir string) {
	c.BaseDir = dir
}

func (c *Compiler) SetCurrentFile(file, source string) {
	c.currentFile = file
	c.currentSource = source
	if c.symbolTable != nil {
		c.symbolTable.CurrentFile = file
	}
}

func (c *Compiler) makeError(line, col int, format string, args ...interface{}) *CompilerError {
	return &CompilerError{
		File:    c.currentFile,
		Line:    line,
		Col:     col,
		Message: fmt.Sprintf(format, args...),
		Source:  c.currentSource,
	}
}

func New() *Compiler {
	mainScope := CompilationScope{
		instructions:        code.Instructions{},
		lastInstruction:     EmittedInstruction{},
		previousInstruction: EmittedInstruction{},
		sourceLines:         []int{},
	}

	symbolTable := NewSymbolTable()
	for i, v := range Builtins {
		symbolTable.DefineBuiltin(i, v.Name)
	}

	return &Compiler{
		constants:               []object.Object{},
		symbolTable:             symbolTable,
		rootSymTable:            symbolTable,
		scopes:                  []CompilationScope{mainScope},
		scopeIndex:              0,
		currentLine:             1,
		importedModules:         make(map[string]bool),
		importingModules:        make(map[string]bool),
		moduleExports:           make(map[string][]string),
		moduleExportSymbols:     make(map[string]map[string]Symbol),
		moduleSingletons:        make(map[string]Symbol),
		moduleInitFns:           make(map[string]int),
		importedModulePaths:     make(map[string]string),
		importedModuleSources:   make(map[string][]byte),
		importedModuleManifests: make(map[string]*pkg.Manifest),
	}
}

func NewWithState(s *SymbolTable, constants []object.Object) *Compiler {
	c := New()
	c.symbolTable = s
	c.rootSymTable = s.globalAllocator()
	c.constants = constants
	return c
}

func (c *Compiler) currentInstructions() code.Instructions {
	return c.scopes[c.scopeIndex].instructions
}

func (c *Compiler) enterScope() {
	scope := CompilationScope{
		instructions:        code.Instructions{},
		lastInstruction:     EmittedInstruction{},
		previousInstruction: EmittedInstruction{},
		sourceLines:         []int{},
	}
	c.scopes = append(c.scopes, scope)
	c.scopeIndex++
	c.symbolTable = NewEnclosedSymbolTable(c.symbolTable)
}

func (c *Compiler) leaveScope() (code.Instructions, []int) {
	instructions := c.currentInstructions()
	sourceLines := c.scopes[c.scopeIndex].sourceLines
	if c.Optimize {
		instructions, sourceLines = OptimizeBytecodeWithSourceMap(instructions, sourceLines)
	}

	c.scopes = c.scopes[:len(c.scopes)-1]
	c.scopeIndex--
	c.symbolTable = c.symbolTable.Outer

	return instructions, sourceLines
}

func (c *Compiler) enterBlockScope() {
	c.symbolTable = NewEnclosedBlockSymbolTable(c.symbolTable)
}

func (c *Compiler) leaveBlockScope() {
	if c.symbolTable.Outer != nil {
		c.symbolTable = c.symbolTable.Outer
	}
}

func (c *Compiler) setLine(tok token.Token) {
	if tok.Line > 0 {
		c.currentLine = tok.Line
	}
}

func (c *Compiler) resolveBuiltinSymbol(name string) (Symbol, error) {
	if root := c.rootSymbolTable(); root != nil {
		if sym, ok := root.store[name]; ok && sym.Scope == BuiltinScope {
			return sym, nil
		}
	}
	for i, b := range Builtins {
		if b.Name == name {
			return Symbol{Name: name, Scope: BuiltinScope, Index: i}, nil
		}
	}
	return Symbol{}, fmt.Errorf("undefined builtin '%s'", name)
}

func (c *Compiler) emitBuiltin(name string) error {
	sym, err := c.resolveBuiltinSymbol(name)
	if err != nil {
		return err
	}
	c.emit(code.OpGetBuiltin, sym.Index)
	return nil
}

func (c *Compiler) defineScopedVar(name string, isConst bool) Symbol {
	if len(c.loops) > 0 {
		return c.symbolTable.DefineLocal(name, isConst)
	}
	return c.symbolTable.Define(name, isConst)
}

func (c *Compiler) emitDefineVar(sym Symbol) {
	if sym.Scope == GlobalScope {
		c.emit(code.OpSetGlobal, sym.Index)
	} else if len(c.loops) > 0 {
		c.emit(code.OpDefLocal, sym.Index)
	} else {
		c.emit(code.OpSetLocal, sym.Index)
	}
}

func (c *Compiler) checkNotConstRedecl(name string, line, col int) error {
	if existing, ok := c.symbolTable.store[name]; ok && existing.IsConst {
		return c.makeError(line, col, "cannot re-declare constant '%s'", name)
	}
	return nil
}

func hasSpreadArg(args []ast.Expression) bool {
	for _, a := range args {
		if _, ok := a.(*ast.SpreadExpression); ok {
			return true
		}
	}
	return false
}

func (c *Compiler) compileCallArgsAndEmit(args []ast.Expression, line, col int) error {
	if hasSpreadArg(args) || len(args) > 255 {
		if len(args) > 65535 {
			return c.makeError(line, col, "call exceeds maximum of 65535 arguments")
		}
		for _, a := range args {
			if err := c.Compile(a); err != nil {
				return err
			}
		}
		c.emit(code.OpArray, len(args))
		c.emit(code.OpCallSpread)
		return nil
	}
	for _, a := range args {
		if err := c.Compile(a); err != nil {
			return err
		}
	}
	c.emit(code.OpCall, len(args))
	return nil
}

func (c *Compiler) Compile(node ast.Node) error {
	if c.compileErr != nil {
		return c.compileErr
	}
	if node == nil {
		return fmt.Errorf("compile error: unexpected nil AST node")
	}
	if c.Optimize {
		node = FoldConstants(node)
	}
	if handled, err := c.compileStatement(node); handled {
		if err != nil {
			return err
		}
		return c.compileErr
	}
	switch node := node.(type) {
	case *ast.InfixExpression:
		c.setLine(node.Token)
		if node.Operator == "<" {
			err := c.Compile(node.Right)
			if err != nil {
				return err
			}
			err = c.Compile(node.Left)
			if err != nil {
				return err
			}
			c.emit(code.OpGreaterThan)
			return nil
		}

		if node.Operator == "<=" {
			err := c.Compile(node.Right)
			if err != nil {
				return err
			}
			err = c.Compile(node.Left)
			if err != nil {
				return err
			}
			c.emit(code.OpGreaterThanEqual)
			return nil
		}

		if node.Operator == "&&" {
			err := c.Compile(node.Left)
			if err != nil {
				return err
			}
			c.emit(code.OpDup)
			jumpNotTruthyPos := c.emit(code.OpJumpNotTruthy, 9999)
			c.emit(code.OpPop)

			err = c.Compile(node.Right)
			if err != nil {
				return err
			}

			afterRightPos := len(c.currentInstructions())
			c.changeOperand(jumpNotTruthyPos, afterRightPos)
			return nil
		}

		if node.Operator == "||" {
			err := c.Compile(node.Left)
			if err != nil {
				return err
			}
			c.emit(code.OpDup)
			jumpTruthyPos := c.emit(code.OpJumpTruthy, 9999)
			c.emit(code.OpPop)

			err = c.Compile(node.Right)
			if err != nil {
				return err
			}

			afterRightPos := len(c.currentInstructions())
			c.changeOperand(jumpTruthyPos, afterRightPos)
			return nil
		}

		err := c.Compile(node.Left)
		if err != nil {
			return err
		}
		err = c.Compile(node.Right)
		if err != nil {
			return err
		}

		switch node.Operator {
		case "+":
			c.emit(code.OpAdd)
		case "-":
			c.emit(code.OpSub)
		case "*":
			c.emit(code.OpMul)
		case "/":
			c.emit(code.OpDiv)
		case "%":
			c.emit(code.OpMod)
		case "**":
			c.emit(code.OpPow)
		case "&":
			c.emit(code.OpBitAnd)
		case "|":
			c.emit(code.OpBitOr)
		case "^":
			c.emit(code.OpBitXor)
		case "<<":
			c.emit(code.OpShiftLeft)
		case ">>":
			c.emit(code.OpShiftRight)
		case ">":
			c.emit(code.OpGreaterThan)
		case ">=":
			c.emit(code.OpGreaterThanEqual)
		case "==":
			c.emit(code.OpEqual)
		case "!=":
			c.emit(code.OpNotEqual)
		case "<-":
			c.emit(code.OpSend)
		default:
			return fmt.Errorf("unknown operator %s", node.Operator)
		}

	case *ast.PrefixExpression:
		c.setLine(node.Token)
		err := c.Compile(node.Right)
		if err != nil {
			return err
		}

		switch node.Operator {
		case "!":
			c.emit(code.OpBang)
		case "-":
			c.emit(code.OpMinus)
		case "~":
			c.emit(code.OpBitNot)
		case "<-":
			c.emit(code.OpReceive)
		default:
			return fmt.Errorf("unknown operator %s", node.Operator)
		}

	case *ast.IfExpression:
		c.setLine(node.Token)
		err := c.Compile(node.Condition)
		if err != nil {
			return err
		}

		jumpNotTruthyPos := c.emit(code.OpJumpNotTruthy, 9999)

		err = c.Compile(node.Consequence)
		if err != nil {
			return err
		}

		if c.lastInstructionIs(code.OpPop) {
			c.removeLastPop()
		} else if !c.lastInstructionIs(code.OpReturnValue) && !c.lastInstructionIs(code.OpReturn) {
			c.emit(code.OpNull)
		}

		jumpPos := c.emit(code.OpJump, 9999)

		afterConsequencePos := len(c.currentInstructions())
		c.changeOperand(jumpNotTruthyPos, afterConsequencePos)

		if node.Alternative == nil {
			c.emit(code.OpNull)
		} else {
			err := c.Compile(node.Alternative)
			if err != nil {
				return err
			}
			if c.lastInstructionIs(code.OpPop) {
				c.removeLastPop()
			} else if !c.lastInstructionIs(code.OpReturnValue) && !c.lastInstructionIs(code.OpReturn) {
				c.emit(code.OpNull)
			}
		}

		afterAlternativePos := len(c.currentInstructions())
		c.changeOperand(jumpPos, afterAlternativePos)

	case *ast.TernaryExpression:
		c.currentLine = node.Token.Line
		err := c.Compile(node.Condition)
		if err != nil {
			return err
		}

		jumpNotTruthyPos := c.emit(code.OpJumpNotTruthy, 9999)

		err = c.Compile(node.Consequence)
		if err != nil {
			return err
		}

		jumpPos := c.emit(code.OpJump, 9999)

		afterConsequencePos := len(c.currentInstructions())
		c.changeOperand(jumpNotTruthyPos, afterConsequencePos)

		err = c.Compile(node.Alternative)
		if err != nil {
			return err
		}

		afterAlternativePos := len(c.currentInstructions())
		c.changeOperand(jumpPos, afterAlternativePos)

	case *ast.NullCoalesceExpression:
		c.currentLine = node.Token.Line
		err := c.Compile(node.Left)
		if err != nil {
			return err
		}
		c.emit(code.OpDup)
		jumpNotNullPos := c.emit(code.OpJumpNotNull, 9999)
		c.emit(code.OpPop)

		err = c.Compile(node.Right)
		if err != nil {
			return err
		}

		afterRightPos := len(c.currentInstructions())
		c.changeOperand(jumpNotNullPos, afterRightPos)


	case *ast.IntegerLiteral:
		c.currentLine = node.Token.Line
		if node.BigValue != nil {
			c.emit(code.OpConstant, c.addConstant(&object.BigInt{Value: node.BigValue}))
		} else {
			integer := &object.Integer{Value: node.Value}
			c.emit(code.OpConstant, c.addConstant(integer))
		}

	case *ast.FloatLiteral:
		c.currentLine = node.Token.Line
		floatVal := &object.Float{Value: node.Value}
		c.emit(code.OpConstant, c.addConstant(floatVal))

	case *ast.StringLiteral:
		c.currentLine = node.Token.Line
		str := &object.String{Value: node.Value}
		c.emit(code.OpConstant, c.addConstant(str))

	case *ast.InterpolatedStringLiteral:
		c.currentLine = node.Token.Line
		if len(node.Parts) == 0 {
			c.emit(code.OpConstant, c.addConstant(&object.String{Value: ""}))
			return nil
		}
		if len(node.Parts) == 1 {
			if strLit, ok := node.Parts[0].(*ast.StringLiteral); ok {
				c.emit(code.OpConstant, c.addConstant(&object.String{Value: strLit.Value}))
				return nil
			}
			c.emit(code.OpConstant, c.addConstant(&object.String{Value: ""}))
			err := c.Compile(node.Parts[0])
			if err != nil {
				return err
			}
			c.emit(code.OpAdd)
			return nil
		}

		startIdx := 0
		if strLit, ok := node.Parts[0].(*ast.StringLiteral); ok {
			c.emit(code.OpConstant, c.addConstant(&object.String{Value: strLit.Value}))
			startIdx = 1
		} else {
			c.emit(code.OpConstant, c.addConstant(&object.String{Value: ""}))
			startIdx = 0
		}

		for i := startIdx; i < len(node.Parts); i++ {
			if node.Parts[i] == nil {
				continue
			}
			err := c.Compile(node.Parts[i])
			if err != nil {
				return err
			}
			c.emit(code.OpAdd)
		}

	case *ast.BooleanLiteral:
		c.currentLine = node.Token.Line
		if node.Value {
			c.emit(code.OpTrue)
		} else {
			c.emit(code.OpFalse)
		}

	case *ast.NullLiteral:
		c.currentLine = node.Token.Line
		c.emit(code.OpNull)

	case *ast.Identifier:
		c.currentLine = node.Token.Line
		symbol, ok := c.symbolTable.Resolve(node.Value)
		if !ok {
			return c.makeError(node.Token.Line, node.Token.Col, "undefined variable '%s'", node.Value)
		}
		c.loadSymbol(symbol)

	case *ast.ArrayLiteral:
		c.setLine(node.Token)
		if len(node.Elements) > 65535 {
			return c.makeError(node.Token.Line, node.Token.Col, "array literal exceeds maximum size of 65535 elements")
		}
		for _, el := range node.Elements {
			err := c.Compile(el)
			if err != nil {
				return err
			}
		}
		c.emit(code.OpArray, len(node.Elements))

	case *ast.TupleLiteral:
		c.setLine(node.Token)
		if len(node.Elements) > 65535 {
			return c.makeError(node.Token.Line, node.Token.Col, "tuple literal exceeds maximum size of 65535 elements")
		}
		for _, el := range node.Elements {
			err := c.Compile(el)
			if err != nil {
				return err
			}
		}
		c.emit(code.OpTuple, len(node.Elements))

	case *ast.SpreadExpression:
		c.setLine(node.Token)
		err := c.Compile(node.Value)
		if err != nil {
			return err
		}
		c.emit(code.OpSpread)

	case *ast.HashLiteral:
		c.setLine(node.Token)
		if len(node.Entries) > 0 {
			if len(node.Entries)*2 > 65535 {
				return c.makeError(node.Token.Line, node.Token.Col, "hash literal exceeds maximum size of 32767 entries")
			}
			for _, entry := range node.Entries {
				err := c.Compile(entry.Key)
				if err != nil {
					return err
				}
				if entry.Value != nil {
					err = c.Compile(entry.Value)
					if err != nil {
						return err
					}
				} else {
					c.emit(code.OpNull)
				}
			}
			c.emit(code.OpHash, len(node.Entries)*2)
		} else {
			if len(node.Pairs)*2 > 65535 {
				return c.makeError(node.Token.Line, node.Token.Col, "hash literal exceeds maximum size of 32767 pairs")
			}
			for k, v := range node.Pairs {
				err := c.Compile(k)
				if err != nil {
					return err
				}
				if v != nil {
					err = c.Compile(v)
					if err != nil {
						return err
					}
				} else {
					c.emit(code.OpNull)
				}
			}
			c.emit(code.OpHash, len(node.Pairs)*2)
		}

	case *ast.IndexExpression:
		if handled, err := c.tryCompileOptionalChain(node); handled {
			return err
		}
		c.setLine(node.Token)
		err := c.Compile(node.Left)
		if err != nil {
			return err
		}
		err = c.Compile(node.Index)
		if err != nil {
			return err
		}
		c.emit(code.OpIndex)

	case *ast.SliceExpression:
		if handled, err := c.tryCompileOptionalChain(node); handled {
			return err
		}
		c.setLine(node.Token)
		if err := c.emitBuiltin("slice"); err != nil {
			return err
		}

		err := c.Compile(node.Left)
		if err != nil {
			return err
		}

		if node.Start != nil {
			err = c.Compile(node.Start)
			if err != nil {
				return err
			}
		} else {
			c.emit(code.OpNull)
		}

		if node.End != nil {
			err = c.Compile(node.End)
			if err != nil {
				return err
			}
		} else {
			c.emit(code.OpNull)
		}

		if node.Step != nil {
			err = c.Compile(node.Step)
			if err != nil {
				return err
			}
			c.emit(code.OpCall, 4)
		} else {
			c.emit(code.OpCall, 3)
		}

	case *ast.DotExpression:
		if handled, err := c.tryCompileOptionalChain(node); handled {
			return err
		}
		c.setLine(node.Token)
		err := c.Compile(node.Left)
		if err != nil {
			return err
		}
		key := &object.String{Value: node.Field.Value}
		c.emit(code.OpConstant, c.addConstant(key))
		c.emit(code.OpIndex)

	case *ast.OptionalDotExpression:
		if handled, err := c.tryCompileOptionalChain(node); handled {
			return err
		}
		c.setLine(node.Token)
		err := c.Compile(node.Left)
		if err != nil {
			return err
		}
		c.emit(code.OpDup)
		jumpNullPos := c.emit(code.OpJumpNull, 9999)

		key := &object.String{Value: node.Field.Value}
		c.emit(code.OpConstant, c.addConstant(key))
		c.emit(code.OpIndex)

		afterChainPos := len(c.currentInstructions())
		c.changeOperand(jumpNullPos, afterChainPos)

	case *ast.OptionalIndexExpression:
		if handled, err := c.tryCompileOptionalChain(node); handled {
			return err
		}
		c.setLine(node.Token)
		err := c.Compile(node.Left)
		if err != nil {
			return err
		}
		c.emit(code.OpDup)
		jumpNullPos := c.emit(code.OpJumpNull, 9999)

		err = c.Compile(node.Index)
		if err != nil {
			return err
		}
		c.emit(code.OpIndex)

		afterChainPos := len(c.currentInstructions())
		c.changeOperand(jumpNullPos, afterChainPos)

	case *ast.OptionalCallExpression:
		if handled, err := c.tryCompileOptionalChain(node); handled {
			return err
		}
		c.setLine(node.Token)
		err := c.Compile(node.Function)
		if err != nil {
			return err
		}
		c.emit(code.OpDup)
		jumpNullPos := c.emit(code.OpJumpNull, 9999)

		if err := c.compileCallArgsAndEmit(node.Arguments, node.Token.Line, node.Token.Col); err != nil {
			return err
		}

		afterCallPos := len(c.currentInstructions())
		c.changeOperand(jumpNullPos, afterCallPos)

	case *ast.PipeExpression:
		c.currentLine = node.Token.Line
		var call *ast.CallExpression
		switch right := node.Right.(type) {
		case *ast.CallExpression:
			newArgs := make([]ast.Expression, 0, len(right.Arguments)+1)
			newArgs = append(newArgs, node.Left)
			newArgs = append(newArgs, right.Arguments...)
			call = &ast.CallExpression{
				Token:     right.Token,
				Function:  right.Function,
				Arguments: newArgs,
			}
		default:
			call = &ast.CallExpression{
				Token:     node.Token,
				Function:  right,
				Arguments: []ast.Expression{node.Left},
			}
		}
		return c.Compile(call)

	case *ast.YieldExpression:
		c.currentLine = node.Token.Line
		var args []ast.Expression
		if node.Value != nil {
			args = []ast.Expression{node.Value}
		}
		call := &ast.CallExpression{
			Token:     node.Token,
			Function:  &ast.Identifier{Token: node.Token, Value: "yield"},
			Arguments: args,
		}
		return c.Compile(call)

	case *ast.MatchExpression:
		return c.compileMatchExpression(node)

	case *ast.FunctionLiteral:
		return c.compileFunctionLiteral(node)

	case *ast.CallExpression:
		if handled, err := c.tryCompileOptionalChain(node); handled {
			return err
		}
		c.setLine(node.Token)
		err := c.Compile(node.Function)
		if err != nil {
			return err
		}
		c.setLine(node.Token)
		if err := c.compileCallArgsAndEmit(node.Arguments, node.Token.Line, node.Token.Col); err != nil {
			return err
		}

	case *ast.SpawnExpression:
		c.setLine(node.Token)
		if call, ok := node.Call.(*ast.CallExpression); ok {
			err := c.Compile(call.Function)
			if err != nil {
				return err
			}
			if hasSpreadArg(call.Arguments) || len(call.Arguments) > 255 {
				if len(call.Arguments) > 65535 {
					return c.makeError(node.Token.Line, node.Token.Col, "spawn call exceeds maximum of 65535 arguments")
				}
				for _, a := range call.Arguments {
					if err := c.Compile(a); err != nil {
						return err
					}
				}
				c.emit(code.OpArray, len(call.Arguments))
				c.emit(code.OpSpawnSpread)
			} else {
				for _, a := range call.Arguments {
					err := c.Compile(a)
					if err != nil {
						return err
					}
				}
				c.emit(code.OpSpawn, len(call.Arguments))
			}
		} else {
			err := c.Compile(node.Call)
			if err != nil {
				return err
			}
			c.emit(code.OpSpawn, 0)
		}

	case *ast.ActorExpression:
		c.setLine(node.Token)
		if err := c.emitBuiltin("actor_spawn"); err != nil {
			return err
		}

		err := c.Compile(node.Handler)
		if err != nil {
			return err
		}

		if node.InitialState != nil {
			err = c.Compile(node.InitialState)
			if err != nil {
				return err
			}
		} else {
			c.emit(code.OpNull)
		}

		numArgs := 2
		if node.Name != nil {
			err = c.Compile(node.Name)
			if err != nil {
				return err
			}
			numArgs = 3
		}

		c.emit(code.OpCall, numArgs)

	case *ast.TryExpression:
		c.currentLine = node.Token.Line
		err := c.Compile(node.Value)
		if err != nil {
			return err
		}
		c.emit(code.OpTryPropagate)

	case *ast.AwaitExpression:
		c.currentLine = node.Token.Line
		err := c.Compile(node.Value)
		if err != nil {
			return err
		}
		c.emit(code.OpAwait)

	case *ast.ComptimeExpression:
		c.currentLine = node.Token.Line
		if ComptimeEvaluator == nil {
			return fmt.Errorf("comptime evaluator not initialized")
		}

		subCompiler := New()
		var compileErr error
		if node.Body != nil {
			compileErr = subCompiler.Compile(&ast.Program{Statements: node.Body.Statements})
		} else if node.Value != nil {
			compileErr = subCompiler.Compile(&ast.Program{
				Statements: []ast.Statement{
					&ast.ExpressionStatement{Expression: node.Value},
				},
			})
		}

		if compileErr != nil {
			return fmt.Errorf("comptime compilation error: %s", compileErr)
		}

		resultObj, err := ComptimeEvaluator(subCompiler.Bytecode())
		if err != nil {
			return fmt.Errorf("comptime evaluation error: %s", err)
		}

		c.emit(code.OpConstant, c.addConstant(resultObj))
	}

	return c.compileErr
}

func (c *Compiler) loadSymbol(s Symbol) {
	switch s.Scope {
	case GlobalScope:
		c.emit(code.OpGetGlobal, s.Index)
	case LocalScope:
		c.emit(code.OpGetLocal, s.Index)
	case BuiltinScope:
		c.emit(code.OpGetBuiltin, s.Index)
	case FreeScope:
		c.emit(code.OpGetFree, s.Index)
	case FunctionScope:
		c.emit(code.OpCurrentClosure)
	}
}

func (c *Compiler) addConstant(obj object.Object) int {
	c.constants = append(c.constants, obj)
	return len(c.constants) - 1
}

func (c *Compiler) emit(op code.Opcode, operands ...int) int {
	if c.compileErr == nil {
		if def, err := code.Lookup(byte(op)); err == nil {
			for i, o := range operands {
				if i < len(def.OperandWidths) {
					w := def.OperandWidths[i]
					if w == 1 && (o < 0 || o > 255) {
						c.compileErr = fmt.Errorf("operand %d for opcode %s overflows 8-bit limit", o, def.Name)
					} else if w == 2 && (o < 0 || o > 65535) {
						c.compileErr = fmt.Errorf("operand %d for opcode %s overflows 16-bit limit", o, def.Name)
					}
				}
			}
		}
	}
	ins := code.Make(op, operands...)
	pos := c.addInstruction(ins)
	c.setLastInstruction(op, pos)
	line := c.currentLine
	if line < 1 {
		line = 1
	}
	for i := 0; i < len(ins); i++ {
		c.scopes[c.scopeIndex].sourceLines = append(c.scopes[c.scopeIndex].sourceLines, line)
	}
	return pos
}

func (c *Compiler) addInstruction(ins []byte) int {
	posNewInstruction := len(c.currentInstructions())
	updatedInstructions := append(c.currentInstructions(), ins...)
	c.scopes[c.scopeIndex].instructions = updatedInstructions
	return posNewInstruction
}

func (c *Compiler) setLastInstruction(op code.Opcode, pos int) {
	previous := c.scopes[c.scopeIndex].lastInstruction
	last := EmittedInstruction{Opcode: op, Position: pos}
	c.scopes[c.scopeIndex].previousInstruction = previous
	c.scopes[c.scopeIndex].lastInstruction = last
}

func (c *Compiler) lastInstructionIs(op code.Opcode) bool {
	if len(c.currentInstructions()) == 0 {
		return false
	}
	return c.scopes[c.scopeIndex].lastInstruction.Opcode == op
}

func (c *Compiler) removeLastPop() {
	last := c.scopes[c.scopeIndex].lastInstruction
	c.scopes[c.scopeIndex].instructions = c.scopes[c.scopeIndex].instructions[:last.Position]
	if len(c.scopes[c.scopeIndex].sourceLines) >= last.Position {
		c.scopes[c.scopeIndex].sourceLines = c.scopes[c.scopeIndex].sourceLines[:last.Position]
	}
	c.scopes[c.scopeIndex].lastInstruction = c.scopes[c.scopeIndex].previousInstruction
}

func (c *Compiler) replaceLastPopWithReturn() {
	lastPos := c.scopes[c.scopeIndex].lastInstruction.Position
	c.replaceInstruction(lastPos, code.Make(code.OpReturnValue))
	c.scopes[c.scopeIndex].lastInstruction.Opcode = code.OpReturnValue
}

func (c *Compiler) replaceInstruction(pos int, newInstruction []byte) {
	ins := c.currentInstructions()
	for i := 0; i < len(newInstruction); i++ {
		ins[pos+i] = newInstruction[i]
	}
}

func (c *Compiler) changeOperand(opPos int, operand int) {
	op := code.Opcode(c.currentInstructions()[opPos])
	newInstruction := code.Make(op, operand)
	c.replaceInstruction(opPos, newInstruction)
}

func NewOptimizingCompiler() *Compiler {
	c := New()
	c.Optimize = true
	return c
}

func (c *Compiler) compileBlockAsExpression(block *ast.BlockStatement) error {
	if err := c.Compile(block); err != nil {
		return err
	}
	if c.lastInstructionIs(code.OpPop) {
		c.removeLastPop()
	} else if !c.lastInstructionIs(code.OpReturnValue) && !c.lastInstructionIs(code.OpReturn) {
		c.emit(code.OpNull)
	}
	return nil
}

func (c *Compiler) Bytecode() *Bytecode {
	instructions := c.currentInstructions()
	sourceLines := c.scopes[c.scopeIndex].sourceLines
	if c.Optimize {
		instructions, sourceLines = OptimizeBytecodeWithSourceMap(instructions, sourceLines)
	}
	numLocals := 0
	if root := c.rootSymbolTable(); root != nil {
		numLocals = root.NumLocals()
		if numLocals > 65535 && c.compileErr == nil {
			c.compileErr = fmt.Errorf("top-level scope exceeds maximum of 65535 local variables")
		}
	}
	return &Bytecode{
		Instructions: instructions,
		Constants:    c.constants,
		SourceMap:    sourceLines,
		NumLocals:    numLocals,
	}
}

type optionalChainStep struct {
	node     ast.Expression
	optional bool
}

func (c *Compiler) tryCompileOptionalChain(node ast.Expression) (bool, error) {
	var steps []optionalChainStep
	hasOptional := false
	curr := node

	for curr != nil {
		switch e := curr.(type) {
		case *ast.DotExpression:
			steps = append(steps, optionalChainStep{node: e, optional: false})
			curr = e.Left
		case *ast.OptionalDotExpression:
			hasOptional = true
			steps = append(steps, optionalChainStep{node: e, optional: true})
			curr = e.Left
		case *ast.IndexExpression:
			steps = append(steps, optionalChainStep{node: e, optional: false})
			curr = e.Left
		case *ast.OptionalIndexExpression:
			hasOptional = true
			steps = append(steps, optionalChainStep{node: e, optional: true})
			curr = e.Left
		case *ast.CallExpression:
			steps = append(steps, optionalChainStep{node: e, optional: false})
			curr = e.Function
		case *ast.OptionalCallExpression:
			hasOptional = true
			steps = append(steps, optionalChainStep{node: e, optional: true})
			curr = e.Function
		case *ast.SliceExpression:
			steps = append(steps, optionalChainStep{node: e, optional: false})
			curr = e.Left
		default:
			goto doneCollect
		}
	}
doneCollect:
	if !hasOptional {
		return false, nil
	}

	if err := c.Compile(curr); err != nil {
		return true, err
	}

	var jumpNullPositions []int
	for i := len(steps) - 1; i >= 0; i-- {
		step := steps[i]
		if step.optional {
			c.emit(code.OpDup)
			jumpNullPositions = append(jumpNullPositions, c.emit(code.OpJumpNull, 9999))
		}
		switch s := step.node.(type) {
		case *ast.DotExpression:
			c.setLine(s.Token)
			key := &object.String{Value: s.Field.Value}
			c.emit(code.OpConstant, c.addConstant(key))
			c.emit(code.OpIndex)
		case *ast.OptionalDotExpression:
			c.setLine(s.Token)
			key := &object.String{Value: s.Field.Value}
			c.emit(code.OpConstant, c.addConstant(key))
			c.emit(code.OpIndex)
		case *ast.IndexExpression:
			c.setLine(s.Token)
			if err := c.Compile(s.Index); err != nil {
				return true, err
			}
			c.emit(code.OpIndex)
		case *ast.OptionalIndexExpression:
			c.setLine(s.Token)
			if err := c.Compile(s.Index); err != nil {
				return true, err
			}
			c.emit(code.OpIndex)
		case *ast.CallExpression:
			c.setLine(s.Token)
			if err := c.compileCallArgsAndEmit(s.Arguments, s.Token.Line, s.Token.Col); err != nil {
				return true, err
			}
		case *ast.OptionalCallExpression:
			c.setLine(s.Token)
			if err := c.compileCallArgsAndEmit(s.Arguments, s.Token.Line, s.Token.Col); err != nil {
				return true, err
			}
		case *ast.SliceExpression:
			c.setLine(s.Token)
			c.iterCount++
			tmpName := fmt.Sprintf("__opt_slice_%d", c.iterCount)
			tmpSym := c.defineScopedVar(tmpName, false)
			c.emitDefineVar(tmpSym)
			if err := c.emitBuiltin("slice"); err != nil {
				return true, err
			}
			c.loadSymbol(tmpSym)
			if s.Start != nil {
				if err := c.Compile(s.Start); err != nil {
					return true, err
				}
			} else {
				c.emit(code.OpNull)
			}
			if s.End != nil {
				if err := c.Compile(s.End); err != nil {
					return true, err
				}
			} else {
				c.emit(code.OpNull)
			}
			if s.Step != nil {
				if err := c.Compile(s.Step); err != nil {
					return true, err
				}
				c.emit(code.OpCall, 4)
			} else {
				c.emit(code.OpCall, 3)
			}
		}
	}

	endPos := len(c.currentInstructions())
	for _, j := range jumpNullPositions {
		c.changeOperand(j, endPos)
	}
	return true, nil
}

func (c *Compiler) compileFunctionLiteral(node *ast.FunctionLiteral) error {
	c.setLine(node.Token)
	outerLoops := c.loops
	outerTryStack := c.tryStack
	savedScopeIdx := c.scopeIndex
	savedSymTable := c.symbolTable
	c.loops = []LoopContext{}
	c.tryStack = nil

	c.enterScope()
	cleaned := false
	defer func() {
		if !cleaned {
			c.scopes = c.scopes[:savedScopeIdx+1]
			c.scopeIndex = savedScopeIdx
			c.symbolTable = savedSymTable
		}
		c.loops = outerLoops
		c.tryStack = outerTryStack
	}()

	if node.Name != "" {
		c.symbolTable.DefineFunctionName(node.Name)
	}

	for _, p := range node.Parameters {
		c.symbolTable.Define(p.Value, false)
	}

	err := c.Compile(node.Body)
	if err != nil {
		return err
	}

	if c.lastInstructionIs(code.OpPop) {
		c.replaceLastPopWithReturn()
	}
	if !c.lastInstructionIs(code.OpReturnValue) {
		c.emit(code.OpReturn)
	}

	freeSymbols := c.symbolTable.FreeSymbols
	numLocals := c.symbolTable.numDefinitions
	if numLocals > 65535 {
		return c.makeError(node.Token.Line, node.Token.Col, "function scope exceeds maximum of 65535 local variables")
	}
	instructions, sourceLines := c.leaveScope()
	cleaned = true
	c.loops = outerLoops
	c.tryStack = outerTryStack

	for _, s := range freeSymbols {
		switch s.Scope {
		case LocalScope:
			c.emit(code.OpGetLocalCell, s.Index)
		case FreeScope:
			c.emit(code.OpGetFreeCell, s.Index)
		case FunctionScope:
			c.emit(code.OpCurrentClosure)
		default:
			c.loadSymbol(s)
		}
	}

	freeNames := make([]string, len(freeSymbols))
	for i, s := range freeSymbols {
		freeNames[i] = s.Name
	}

	fnName := node.Name
	if fnName == "" {
		fnName = "<anonymous>"
	}

	compiledFn := &object.CompiledFunction{
		Name:          fnName,
		Instructions:  instructions,
		NumLocals:     numLocals,
		NumParameters: len(node.Parameters),
		SourceMap:     sourceLines,
		FreeNames:     freeNames,
		Contract:      c.currentContract,
		IsAsync:       node.IsAsync,
	}

	fnIndex := c.addConstant(compiledFn)
	c.emit(code.OpClosure, fnIndex, len(freeSymbols))
	return c.compileErr
}

func (c *Compiler) compileMatchExpression(node *ast.MatchExpression) error {
	savedSymTable := c.symbolTable
	defer func() {
		c.symbolTable = savedSymTable
	}()

	c.enterBlockScope()
	c.setLine(node.Token)
	c.iterCount++
	subjName := fmt.Sprintf("__match_subj_%d", c.iterCount)

	if err := c.Compile(node.Subject); err != nil {
		return err
	}
	subjSym := c.defineScopedVar(subjName, false)
	c.emitDefineVar(subjSym)

	endJumps := []int{}
	var defaultClause *ast.MatchClause

	for _, clause := range node.Clauses {
		if len(clause.Values) == 0 {
			defaultClause = clause
			continue
		}

		var nextCaseJumps []int

		if len(clause.Values) == 1 {
			val := clause.Values[0]
			if ident, ok := val.(*ast.Identifier); ok && ident.Value == "_" && clause.Guard == nil {
				defaultClause = clause
				continue
			}

			if isPatternWithBindings(val) {
				clauseSavedSym := c.symbolTable
				c.enterBlockScope()

				if err := c.compileMatchPattern(subjSym, val, &nextCaseJumps); err != nil {
					c.symbolTable = clauseSavedSym
					return err
				}

				if clause.Guard != nil {
					if err := c.Compile(clause.Guard); err != nil {
						c.symbolTable = clauseSavedSym
						return err
					}
					nextCaseJumps = append(nextCaseJumps, c.emit(code.OpJumpNotTruthy, 9999))
				}

				if err := c.compileBlockAsExpression(clause.Body); err != nil {
					c.symbolTable = clauseSavedSym
					return err
				}
				c.symbolTable = clauseSavedSym

				endJumps = append(endJumps, c.emit(code.OpJump, 9999))
				for _, j := range nextCaseJumps {
					c.changeOperand(j, len(c.currentInstructions()))
				}
				if _, isIdent := val.(*ast.Identifier); isIdent && clause.Guard == nil {
					break
				}
				continue
			}

			if ident, ok := val.(*ast.Identifier); ok {
				clauseSavedSym := c.symbolTable
				c.enterBlockScope()
				if ident.Value != "_" {
					c.loadSymbol(subjSym)
					sym := c.defineScopedVar(ident.Value, false)
					c.emitDefineVar(sym)
				}
				if clause.Guard != nil {
					if err := c.Compile(clause.Guard); err != nil {
						c.symbolTable = clauseSavedSym
						return err
					}
					nextCaseJumps = append(nextCaseJumps, c.emit(code.OpJumpNotTruthy, 9999))
				}
				if err := c.compileBlockAsExpression(clause.Body); err != nil {
					c.symbolTable = clauseSavedSym
					return err
				}
				c.symbolTable = clauseSavedSym

				endJumps = append(endJumps, c.emit(code.OpJump, 9999))
				for _, j := range nextCaseJumps {
					c.changeOperand(j, len(c.currentInstructions()))
				}
				if clause.Guard == nil {
					break
				}
				continue
			}
		}

		if len(clause.Values) == 1 {
			c.loadSymbol(subjSym)
			if err := c.Compile(clause.Values[0]); err != nil {
				return err
			}
			c.emit(code.OpEqual)
			nextCaseJumps = append(nextCaseJumps, c.emit(code.OpJumpNotTruthy, 9999))
		} else {
			var matchSuccessJumps []int
			for _, val := range clause.Values {
				c.loadSymbol(subjSym)
				if err := c.Compile(val); err != nil {
					return err
				}
				c.emit(code.OpEqual)
				matchSuccessJumps = append(matchSuccessJumps, c.emit(code.OpJumpTruthy, 9999))
			}
			nextCaseJumps = append(nextCaseJumps, c.emit(code.OpJump, 9999))
			matchBodyPos := len(c.currentInstructions())
			for _, mj := range matchSuccessJumps {
				c.changeOperand(mj, matchBodyPos)
			}
		}

		if clause.Guard != nil {
			if err := c.Compile(clause.Guard); err != nil {
				return err
			}
			nextCaseJumps = append(nextCaseJumps, c.emit(code.OpJumpNotTruthy, 9999))
		}

		if err := c.compileBlockAsExpression(clause.Body); err != nil {
			return err
		}

		endJumps = append(endJumps, c.emit(code.OpJump, 9999))
		for _, j := range nextCaseJumps {
			c.changeOperand(j, len(c.currentInstructions()))
		}
	}

	if defaultClause != nil {
		if err := c.compileBlockAsExpression(defaultClause.Body); err != nil {
			return err
		}
	} else {
		c.emit(code.OpNull)
	}

	afterMatchPos := len(c.currentInstructions())
	for _, ej := range endJumps {
		c.changeOperand(ej, afterMatchPos)
	}
	return c.compileErr
}

func (c *Compiler) compileMatchPattern(subjSym Symbol, pattern ast.Expression, failJumps *[]int) error {
	switch p := pattern.(type) {
	case *ast.Identifier:
		if p.Value == "_" {
			return nil
		}
		c.loadSymbol(subjSym)
		sym := c.defineScopedVar(p.Value, false)
		c.emitDefineVar(sym)
		return nil

	case *ast.TupleLiteral:
		return c.compileSeqMatchPattern(subjSym, "TUPLE", p.Elements, p.Token, failJumps)

	case *ast.ArrayLiteral:
		return c.compileSeqMatchPattern(subjSym, "ARRAY", p.Elements, p.Token, failJumps)

	case *ast.HashLiteral:
		if err := c.emitBuiltin("type"); err != nil {
			return err
		}
		c.loadSymbol(subjSym)
		c.emit(code.OpCall, 1)
		c.emit(code.OpConstant, c.addConstant(&object.String{Value: "HASH"}))
		c.emit(code.OpEqual)
		*failJumps = append(*failJumps, c.emit(code.OpJumpNotTruthy, 9999))

		entries := p.Entries
		if len(entries) == 0 && len(p.Pairs) > 0 {
			for k, v := range p.Pairs {
				entries = append(entries, ast.HashEntry{Key: k, Value: v})
			}
		}

		for _, entry := range entries {
			keyExpr := entry.Key
			valExpr := entry.Value
			if valExpr == nil {
				valExpr = keyExpr
			}

			c.iterCount++
			kSym := c.defineScopedVar(fmt.Sprintf("__match_hk_%d", c.iterCount), false)
			if err := c.Compile(keyExpr); err != nil {
				return err
			}
			c.emitDefineVar(kSym)

			if err := c.emitBuiltin("contains"); err != nil {
				return err
			}
			c.loadSymbol(subjSym)
			c.loadSymbol(kSym)
			c.emit(code.OpCall, 2)
			*failJumps = append(*failJumps, c.emit(code.OpJumpNotTruthy, 9999))

			if ident, ok := valExpr.(*ast.Identifier); ok {
				if ident.Value != "_" {
					c.loadSymbol(subjSym)
					c.loadSymbol(kSym)
					c.emit(code.OpIndex)
					sym := c.defineScopedVar(ident.Value, false)
					c.emitDefineVar(sym)
				}
			} else {
				c.loadSymbol(subjSym)
				c.loadSymbol(kSym)
				c.emit(code.OpIndex)
				c.iterCount++
				vSym := c.defineScopedVar(fmt.Sprintf("__match_hv_%d", c.iterCount), false)
				c.emitDefineVar(vSym)
				if err := c.compileMatchPattern(vSym, valExpr, failJumps); err != nil {
					return err
				}
			}
		}
		return nil

	default:
		c.loadSymbol(subjSym)
		if err := c.Compile(pattern); err != nil {
			return err
		}
		c.emit(code.OpEqual)
		*failJumps = append(*failJumps, c.emit(code.OpJumpNotTruthy, 9999))
		return nil
	}
}

func (c *Compiler) compileSeqMatchPattern(subjSym Symbol, typeName string, elements []ast.Expression, tok token.Token, failJumps *[]int) error {
	if err := c.emitBuiltin("type"); err != nil {
		return err
	}
	c.loadSymbol(subjSym)
	c.emit(code.OpCall, 1)
	c.emit(code.OpConstant, c.addConstant(&object.String{Value: typeName}))
	c.emit(code.OpEqual)
	*failJumps = append(*failJumps, c.emit(code.OpJumpNotTruthy, 9999))

	spreadIdx := -1
	for i, el := range elements {
		if _, ok := el.(*ast.SpreadExpression); ok {
			if spreadIdx != -1 {
				return c.makeError(tok.Line, tok.Col, "multiple spread patterns are not allowed in a single sequence pattern")
			}
			spreadIdx = i
		}
	}

	if err := c.emitBuiltin("len"); err != nil {
		return err
	}
	c.loadSymbol(subjSym)
	c.emit(code.OpCall, 1)
	if spreadIdx == -1 {
		c.emit(code.OpConstant, c.addConstant(&object.Integer{Value: int64(len(elements))}))
		c.emit(code.OpEqual)
	} else {
		minLen := len(elements) - 1
		c.emit(code.OpConstant, c.addConstant(&object.Integer{Value: int64(minLen)}))
		c.emit(code.OpGreaterThanEqual)
	}
	*failJumps = append(*failJumps, c.emit(code.OpJumpNotTruthy, 9999))

	for i, el := range elements {
		if spreadIdx == -1 || i < spreadIdx {
			if ident, ok := el.(*ast.Identifier); ok && ident.Value == "_" {
				continue
			}
			c.loadSymbol(subjSym)
			c.emit(code.OpConstant, c.addConstant(&object.Integer{Value: int64(i)}))
			c.emit(code.OpIndex)
			if ident, ok := el.(*ast.Identifier); ok {
				sym := c.defineScopedVar(ident.Value, false)
				c.emitDefineVar(sym)
			} else {
				c.iterCount++
				elSym := c.defineScopedVar(fmt.Sprintf("__match_el_%d", c.iterCount), false)
				c.emitDefineVar(elSym)
				if err := c.compileMatchPattern(elSym, el, failJumps); err != nil {
					return err
				}
			}
		} else if i == spreadIdx {
			sp := el.(*ast.SpreadExpression)
			if ident, ok := sp.Value.(*ast.Identifier); ok && ident.Value == "_" {
				continue
			}
			tailCount := len(elements) - 1 - spreadIdx
			if err := c.emitBuiltin("slice"); err != nil {
				return err
			}
			c.loadSymbol(subjSym)
			c.emit(code.OpConstant, c.addConstant(&object.Integer{Value: int64(spreadIdx)}))
			if tailCount == 0 {
				c.emit(code.OpNull)
			} else {
				if err := c.emitBuiltin("len"); err != nil {
					return err
				}
				c.loadSymbol(subjSym)
				c.emit(code.OpCall, 1)
				c.emit(code.OpConstant, c.addConstant(&object.Integer{Value: int64(tailCount)}))
				c.emit(code.OpSub)
			}
			c.emit(code.OpNull)
			c.emit(code.OpCall, 4)

			if ident, ok := sp.Value.(*ast.Identifier); ok {
				sym := c.defineScopedVar(ident.Value, false)
				c.emitDefineVar(sym)
			} else if sp.Value != nil {
				c.iterCount++
				spSym := c.defineScopedVar(fmt.Sprintf("__match_sp_%d", c.iterCount), false)
				c.emitDefineVar(spSym)
				if err := c.compileMatchPattern(spSym, sp.Value, failJumps); err != nil {
					return err
				}
			} else {
				c.emit(code.OpPop)
			}
		} else {
			if ident, ok := el.(*ast.Identifier); ok && ident.Value == "_" {
				continue
			}
			fromEnd := len(elements) - i
			c.loadSymbol(subjSym)
			if err := c.emitBuiltin("len"); err != nil {
				return err
			}
			c.loadSymbol(subjSym)
			c.emit(code.OpCall, 1)
			c.emit(code.OpConstant, c.addConstant(&object.Integer{Value: int64(fromEnd)}))
			c.emit(code.OpSub)
			c.emit(code.OpIndex)

			if ident, ok := el.(*ast.Identifier); ok {
				sym := c.defineScopedVar(ident.Value, false)
				c.emitDefineVar(sym)
			} else {
				c.iterCount++
				elSym := c.defineScopedVar(fmt.Sprintf("__match_el_%d", c.iterCount), false)
				c.emitDefineVar(elSym)
				if err := c.compileMatchPattern(elSym, el, failJumps); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func isPatternWithBindings(expr ast.Expression) bool {
	switch e := expr.(type) {
	case *ast.TupleLiteral:
		for _, el := range e.Elements {
			switch el.(type) {
			case *ast.Identifier, *ast.SpreadExpression, *ast.HashLiteral:
				return true
			}
			if isPatternWithBindings(el) {
				return true
			}
		}
	case *ast.ArrayLiteral:
		for _, el := range e.Elements {
			switch el.(type) {
			case *ast.Identifier, *ast.SpreadExpression, *ast.HashLiteral:
				return true
			}
			if isPatternWithBindings(el) {
				return true
			}
		}
	case *ast.HashLiteral:
		return len(e.Entries) > 0 || len(e.Pairs) > 0
	}
	return false
}
