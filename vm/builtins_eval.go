package vm

import (
	"fmt"
	"sync"
	"time"

	"bramandscript/compiler"
	"bramandscript/lexer"
	"bramandscript/object"
	"bramandscript/parser"
)

// EvalSession maintains state across dynamic eval calls.
type EvalSession struct {
	mu            sync.Mutex
	SymbolTable   *compiler.SymbolTable
	Constants     []object.Object
	Globals       []object.Object
	Contracts     []*object.PackageContract
	Perms         *Permissions
	PermsExplicit bool
	MaxSteps      uint64
	Timeout       time.Duration
	StartTime     time.Time
}

func (s *EvalSession) Type() object.ObjectType { return object.ObjectType("EVAL_SESSION") }
func (s *EvalSession) Inspect() string         { return "eval_session()" }

func collectVMContracts(v *VM) []*object.PackageContract {
	if v == nil {
		return nil
	}
	var out []*object.PackageContract
	if len(v.activeContracts) > 0 {
		out = append(out, v.activeContracts...)
	}
	for i := 0; i < v.framesIndex && i < len(v.frames); i++ {
		if f := v.frames[i]; f != nil && f.contract != nil {
			out = append(out, f.contract)
		}
	}
	return out
}

func init() {
	RegisterBuiltins(map[string]*object.Builtin{
		"eval": newVMBuiltin(func(vmCtx any, args ...object.Object) object.Object {
			if len(args) < 1 || len(args) > 2 {
				return &object.Error{Message: fmt.Sprintf("eval expected 1 or 2 arguments (code string, [session]), got %d", len(args))}
			}
			str, ok := args[0].(*object.String)
			if !ok {
				return &object.Error{Message: fmt.Sprintf("eval argument must be STRING, got %s", args[0].Type())}
			}
			l := lexer.New(str.Value)
			p := parser.New(l)
			program := p.ParseProgram()
			if len(p.Errors()) > 0 {
				return &object.Error{Message: fmt.Sprintf("eval syntax error: %s", p.Errors()[0])}
			}

			var comp *compiler.Compiler
			var sess *EvalSession
			if len(args) == 2 {
				var okSess bool
				sess, okSess = args[1].(*EvalSession)
				if !okSess {
					return &object.Error{Message: fmt.Sprintf("eval session must be EVAL_SESSION, got %s", args[1].Type())}
				}
				sess.mu.Lock()
				defer sess.mu.Unlock()
				comp = compiler.NewWithState(sess.SymbolTable, sess.Constants)
			} else {
				comp = compiler.New()
			}

			err := comp.Compile(program)
			if err != nil {
				return &object.Error{Message: fmt.Sprintf("eval compile error: %s", err)}
			}

			bytecode := comp.Bytecode()
			var childVM *VM
			if sess != nil {
				sess.Constants = bytecode.Constants
				childVM = NewWithGlobalsStore(bytecode, sess.Globals)
			} else {
				childVM = New(bytecode)
			}

			// [SEC-02] Inherit package contracts, permissions, step limits, and timeouts
			var parentVM *VM
			if v, ok := vmCtx.(*VM); ok && v != nil {
				parentVM = v
			}

			var inheritedContracts []*object.PackageContract
			if sess != nil && len(sess.Contracts) > 0 {
				inheritedContracts = append(inheritedContracts, sess.Contracts...)
			}
			if parentVM != nil {
				inheritedContracts = append(inheritedContracts, collectVMContracts(parentVM)...)
				if parentVM.perms != nil {
					childVM.perms = parentVM.perms.clone()
					childVM.permsExplicit = parentVM.permsExplicit
				}
				if parentVM.MaxSteps > 0 {
					if parentVM.StepCount >= parentVM.MaxSteps {
						return &object.Error{Message: fmt.Sprintf("eval runtime error: execution step limit exceeded (%d steps)", parentVM.MaxSteps)}
					}
					childVM.MaxSteps = parentVM.MaxSteps - parentVM.StepCount
				}
				if parentVM.Timeout > 0 {
					childVM.Timeout = parentVM.Timeout
					childVM.StartTime = parentVM.StartTime
				}
			} else if sess != nil {
				if sess.Perms != nil {
					childVM.perms = sess.Perms.clone()
					childVM.permsExplicit = sess.PermsExplicit
				}
				if sess.MaxSteps > 0 {
					childVM.MaxSteps = sess.MaxSteps
				}
				if sess.Timeout > 0 {
					childVM.Timeout = sess.Timeout
					childVM.StartTime = sess.StartTime
				}
			}
			childVM.activeContracts = inheritedContracts

			err = childVM.Run()
			if parentVM != nil && parentVM.MaxSteps > 0 {
				parentVM.StepCount += childVM.StepCount
			}
			if sess != nil && childVM.globalsStore != nil {
				sess.Globals = childVM.globalsStore.data
			}
			if err != nil {
				return &object.Error{Message: fmt.Sprintf("eval runtime error: %s", err)}
			}

			res := childVM.LastPoppedStackElem()
			if res == nil {
				return Null
			}
			return res
		}),
		"create_session": newVMBuiltin(func(vmCtx any, args ...object.Object) object.Object {
			symTable := compiler.NewSymbolTable()
			for i, v := range compiler.Builtins {
				symTable.DefineBuiltin(i, v.Name)
			}
			sess := &EvalSession{
				SymbolTable: symTable,
				Constants:   []object.Object{},
				Globals:     make([]object.Object, GlobalsSize),
			}
			if parentVM, ok := vmCtx.(*VM); ok && parentVM != nil {
				sess.Contracts = collectVMContracts(parentVM)
				if parentVM.perms != nil {
					sess.Perms = parentVM.perms.clone()
					sess.PermsExplicit = parentVM.permsExplicit
				}
				sess.MaxSteps = parentVM.MaxSteps
				sess.Timeout = parentVM.Timeout
				sess.StartTime = parentVM.StartTime
			}
			return sess
		}),
		"session_vars": {
			Fn: func(args ...object.Object) object.Object {
				if len(args) != 1 {
					return &object.Error{Message: fmt.Sprintf("session_vars requires 1 argument, got %d", len(args))}
				}
				sess, ok := args[0].(*EvalSession)
				if !ok {
					return &object.Error{Message: fmt.Sprintf("argument must be EVAL_SESSION, got %s", args[0].Type())}
				}
				sess.mu.Lock()
				defer sess.mu.Unlock()
				pairs := make(map[object.HashKey]object.HashPair)
				for name, sym := range sess.SymbolTable.Store() {
					if sym.Scope == compiler.GlobalScope && sym.Index < len(sess.Globals) {
						val := sess.Globals[sym.Index]
						if val != nil {
							key := &object.String{Value: name}
							pairs[key.HashKey()] = object.HashPair{Key: key, Value: val}
						}
					}
				}
				return &object.Hash{Pairs: pairs}
			},
		},
		"disasm": {
			Fn: func(args ...object.Object) object.Object {
				if len(args) != 1 {
					return &object.Error{Message: fmt.Sprintf("disasm requires 1 argument, got %d", len(args))}
				}
				switch target := args[0].(type) {
				case *object.String:
					l := lexer.New(target.Value)
					p := parser.New(l)
					prog := p.ParseProgram()
					if len(p.Errors()) > 0 {
						return &object.Error{Message: fmt.Sprintf("syntax error: %s", p.Errors()[0])}
					}
					comp := compiler.New()
					if err := comp.Compile(prog); err != nil {
						return &object.Error{Message: fmt.Sprintf("compile error: %s", err)}
					}
					return &object.String{Value: compiler.FormatBytecode(comp.Bytecode())}
				case *object.Closure:
					if target.Fn != nil {
						bc := &compiler.Bytecode{
							Instructions: target.Fn.Instructions,
							Constants:    nil,
						}
						return &object.String{Value: compiler.FormatInstructions(bc.Instructions, nil, "")}
					}
					return &object.String{Value: "closure(empty)"}
				default:
					return &object.Error{Message: fmt.Sprintf("disasm requires STRING or CLOSURE, got %s", target.Type())}
				}
			},
		},
		"implements": {
			Fn: func(args ...object.Object) object.Object {
				if len(args) != 2 {
					return &object.Error{Message: fmt.Sprintf("implements expected 2 arguments (object, required_methods), got %d", len(args))}
				}
				hash, ok := args[0].(*object.Hash)
				if !ok {
					return False
				}
				var requiredMethods []string
				switch req := args[1].(type) {
				case *object.String:
					requiredMethods = append(requiredMethods, req.Value)
				case *object.Array:
					req.Mu.RLock()
					for _, elem := range req.Elements {
						if s, ok := elem.(*object.String); ok {
							requiredMethods = append(requiredMethods, s.Value)
						} else {
							req.Mu.RUnlock()
							return &object.Error{Message: fmt.Sprintf("implements required_methods array element must be STRING, got %s", elem.Type())}
						}
					}
					req.Mu.RUnlock()
				default:
					return &object.Error{Message: fmt.Sprintf("implements second argument must be STRING or ARRAY of strings, got %s", args[1].Type())}
				}

				hash.Mu.RLock()
				defer hash.Mu.RUnlock()
				for _, method := range requiredMethods {
					mKey := (&object.String{Value: method}).HashKey()
					if _, found := hash.Pairs[mKey]; found {
						continue
					}
					foundInEmbed := false
					if embedPair, hasEmbeds := hash.Pairs[(&object.String{Value: "__embeds__"}).HashKey()]; hasEmbeds {
						if embedArr, isArr := embedPair.Value.(*object.Array); isArr {
							embedArr.Mu.RLock()
							for _, embObj := range embedArr.Elements {
								if embHash, isH := embObj.(*object.Hash); isH {
									embHash.Mu.RLock()
									if _, hasM := embHash.Pairs[mKey]; hasM {
										foundInEmbed = true
										embHash.Mu.RUnlock()
										break
									}
									embHash.Mu.RUnlock()
								}
							}
							embedArr.Mu.RUnlock()
						}
					}
					if !foundInEmbed {
						return False
					}
				}
				return True
			},
		},
	})
}
