package compiler

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"bramandscript/ast"
	"bramandscript/code"
	"bramandscript/lexer"
	"bramandscript/object"
	"bramandscript/parser"
	"bramandscript/pkg"
	"bramandscript/stdlib"
	"bramandscript/token"
)

func (c *Compiler) compileStatement(node ast.Node) (bool, error) {
	switch node := node.(type) {
	case *ast.Program:
		for _, s := range node.Statements {
			err := c.Compile(s)
			if err != nil {
				return true, err
			}
		}

	case *ast.ExpressionStatement:
		c.setLine(node.Token)
		if fnLit, ok := node.Expression.(*ast.FunctionLiteral); ok && fnLit.Name != "" {
			if err := c.checkNotConstRedecl(fnLit.Name, node.Token.Line, node.Token.Col); err != nil {
				return true, err
			}
			symbol := c.defineScopedVar(fnLit.Name, false)
			err := c.Compile(node.Expression)
			if err != nil {
				return true, err
			}
			c.emitDefineVar(symbol)
			c.emit(code.OpNull)
			c.emit(code.OpPop)
			return true, nil
		}
		err := c.Compile(node.Expression)
		if err != nil {
			return true, err
		}
		c.emit(code.OpPop)

	case *ast.BlockStatement:
		c.setLine(node.Token)
		savedSym := c.symbolTable
		c.enterBlockScope()
		defer func() {
			c.symbolTable = savedSym
		}()
		for _, s := range node.Statements {
			err := c.Compile(s)
			if err != nil {
				return true, err
			}
		}

	case *ast.LetStatement:
		c.setLine(node.Token)
		if node.Pattern != nil {
			return true, c.compileDestructuring(node.Pattern, node.Value, false, node.Token)
		}
		if err := c.checkNotConstRedecl(node.Name.Value, node.Token.Line, node.Token.Col); err != nil {
			return true, err
		}
		if fnLit, ok := node.Value.(*ast.FunctionLiteral); ok && fnLit.Name == "" {
			fnLit.Name = node.Name.Value
		}
		symbol := c.defineScopedVar(node.Name.Value, false)
		err := c.Compile(node.Value)
		if err != nil {
			return true, err
		}
		c.emitDefineVar(symbol)

	case *ast.ConstStatement:
		c.setLine(node.Token)
		if node.Pattern != nil {
			return true, c.compileDestructuring(node.Pattern, node.Value, true, node.Token)
		}
		if _, ok := c.symbolTable.store[node.Name.Value]; ok {
			return true, c.makeError(node.Token.Line, node.Token.Col, "cannot re-declare constant '%s'", node.Name.Value)
		}
		if fnLit, ok := node.Value.(*ast.FunctionLiteral); ok && fnLit.Name == "" {
			fnLit.Name = node.Name.Value
		}
		symbol := c.defineScopedVar(node.Name.Value, true)
		err := c.Compile(node.Value)
		if err != nil {
			return true, err
		}
		c.emitDefineVar(symbol)

	case *ast.ReassignStatement:
		c.setLine(node.Token)
		symbol, ok := c.symbolTable.Resolve(node.Name.Value)
		if !ok {
			return true, c.makeError(node.Token.Line, node.Token.Col, "cannot assign to undefined variable '%s'", node.Name.Value)
		}
		if symbol.IsConst {
			return true, c.makeError(node.Token.Line, node.Token.Col, "cannot reassign to constant variable '%s'", node.Name.Value)
		}
		if symbol.Scope != GlobalScope && symbol.Scope != LocalScope && symbol.Scope != FreeScope {
			return true, c.makeError(node.Token.Line, node.Token.Col, "cannot assign to %s variable '%s'", symbol.Scope, node.Name.Value)
		}

		if node.Operator == "=" {
			err := c.Compile(node.Value)
			if err != nil {
				return true, err
			}
		} else if node.Operator == "??=" {
			c.loadSymbol(symbol)
			c.emit(code.OpDup)
			jumpNotNullPos := c.emit(code.OpJumpNotNull, 9999)
			c.emit(code.OpPop)

			err := c.Compile(node.Value)
			if err != nil {
				return true, err
			}
			if symbol.Scope == GlobalScope {
				c.emit(code.OpSetGlobal, symbol.Index)
			} else if symbol.Scope == LocalScope {
				c.emit(code.OpSetLocal, symbol.Index)
			} else if symbol.Scope == FreeScope {
				c.emit(code.OpSetFree, symbol.Index)
			}
			jumpEndPos := c.emit(code.OpJump, 9999)

			afterNotNullPos := len(c.currentInstructions())
			c.changeOperand(jumpNotNullPos, afterNotNullPos)
			c.emit(code.OpPop)

			afterAllPos := len(c.currentInstructions())
			c.changeOperand(jumpEndPos, afterAllPos)
			return true, nil
		} else {
			c.loadSymbol(symbol)
			err := c.Compile(node.Value)
			if err != nil {
				return true, err
			}
			switch node.Operator {
			case "+=":
				c.emit(code.OpAdd)
			case "-=":
				c.emit(code.OpSub)
			case "*=":
				c.emit(code.OpMul)
			case "/=":
				c.emit(code.OpDiv)
			default:
				return true, fmt.Errorf("unsupported compound operator %s", node.Operator)
			}
		}

		if symbol.Scope == GlobalScope {
			c.emit(code.OpSetGlobal, symbol.Index)
		} else if symbol.Scope == LocalScope {
			c.emit(code.OpSetLocal, symbol.Index)
		} else if symbol.Scope == FreeScope {
			c.emit(code.OpSetFree, symbol.Index)
		}

	case *ast.IndexAssignStatement:
		c.setLine(node.Token)
		if node.Operator == "=" || node.Operator == "" {
			err := c.Compile(node.Left)
			if err != nil {
				return true, err
			}
			err = c.Compile(node.Index)
			if err != nil {
				return true, err
			}
			err = c.Compile(node.Value)
			if err != nil {
				return true, err
			}
			c.emit(code.OpSetIndex)
		} else if node.Operator == "??=" {
			// Compound nullish assignment on index/dot: target[index] ??= value
			c.iterCount++
			targetTemp := fmt.Sprintf("__cassign_t_%d", c.iterCount)
			idxTemp := fmt.Sprintf("__cassign_i_%d", c.iterCount)

			// 1. Evaluate target once and save in temp
			err := c.Compile(node.Left)
			if err != nil {
				return true, err
			}
			tSym := c.defineScopedVar(targetTemp, false)
			c.emitDefineVar(tSym)

			// 2. Evaluate index once and save in temp
			err = c.Compile(node.Index)
			if err != nil {
				return true, err
			}
			iSym := c.defineScopedVar(idxTemp, false)
			c.emitDefineVar(iSym)

			// 3. Load target[index]
			c.loadSymbol(tSym)
			c.loadSymbol(iSym)
			c.emit(code.OpIndex)
			c.emit(code.OpDup)
			jumpNotNullPos := c.emit(code.OpJumpNotNull, 9999)
			c.emit(code.OpPop)

			// 4. If null: evaluate value and set target[index] = value
			c.loadSymbol(tSym)
			c.loadSymbol(iSym)
			err = c.Compile(node.Value)
			if err != nil {
				return true, err
			}
			c.emit(code.OpSetIndex)
			jumpEndPos := c.emit(code.OpJump, 9999)

			// 5. If not null: skip evaluation and assignment
			afterNotNullPos := len(c.currentInstructions())
			c.changeOperand(jumpNotNullPos, afterNotNullPos)
			c.emit(code.OpPop)

			afterAllPos := len(c.currentInstructions())
			c.changeOperand(jumpEndPos, afterAllPos)
		} else {
			// Compound assignment on index/dot: target[index] op= value
			c.iterCount++
			targetTemp := fmt.Sprintf("__cassign_t_%d", c.iterCount)
			idxTemp := fmt.Sprintf("__cassign_i_%d", c.iterCount)

			// 1. Evaluate target once and save in temp
			err := c.Compile(node.Left)
			if err != nil {
				return true, err
			}
			tSym := c.defineScopedVar(targetTemp, false)
			c.emitDefineVar(tSym)

			// 2. Evaluate index once and save in temp
			err = c.Compile(node.Index)
			if err != nil {
				return true, err
			}
			iSym := c.defineScopedVar(idxTemp, false)
			c.emitDefineVar(iSym)

			// 3. For OpSetIndex, stack requires: left, index, new_value
			c.loadSymbol(tSym)
			c.loadSymbol(iSym)

			// 4. Compute new_value = target[index] <op> value
			c.loadSymbol(tSym)
			c.loadSymbol(iSym)
			c.emit(code.OpIndex)

			err = c.Compile(node.Value)
			if err != nil {
				return true, err
			}

			switch node.Operator {
			case "+=":
				c.emit(code.OpAdd)
			case "-=":
				c.emit(code.OpSub)
			case "*=":
				c.emit(code.OpMul)
			case "/=":
				c.emit(code.OpDiv)
			default:
				return true, fmt.Errorf("unsupported compound operator %s for index assignment", node.Operator)
			}

			// 5. OpSetIndex stores new_value into left[index]
			c.emit(code.OpSetIndex)
		}

	case *ast.ForInStatement:
		return true, c.compileForInStatement(node)

	case *ast.StructStatement:
		return true, c.compileStructStatement(node)

	case *ast.EnumStatement:
		c.setLine(node.Token)
		if err := c.checkNotConstRedecl(node.Name.Value, node.Token.Line, node.Token.Col); err != nil {
			return true, err
		}
		enumSym := c.defineScopedVar(node.Name.Value, false)

		currentVal := int64(0)
		numPairs := 0

		for _, entry := range node.Entries {
			c.emit(code.OpConstant, c.addConstant(&object.String{Value: entry.Name.Value}))
			if entry.Value != nil {
				if intLit, ok := entry.Value.(*ast.IntegerLiteral); ok {
					currentVal = intLit.Value
					c.emit(code.OpConstant, c.addConstant(&object.Integer{Value: currentVal}))
					currentVal++
				} else {
					err := c.Compile(entry.Value)
					if err != nil {
						return true, err
					}
				}
			} else {
				c.emit(code.OpConstant, c.addConstant(&object.Integer{Value: currentVal}))
				currentVal++
			}
			numPairs++
		}

		c.emit(code.OpConstant, c.addConstant(&object.String{Value: "__enum__"}))
		c.emit(code.OpTrue)
		numPairs++

		c.emit(code.OpConstant, c.addConstant(&object.String{Value: "__name__"}))
		c.emit(code.OpConstant, c.addConstant(&object.String{Value: node.Name.Value}))
		numPairs++

		c.emit(code.OpHash, numPairs*2)
		c.emitDefineVar(enumSym)

	case *ast.ImportStatement:
		return true, c.compileImportStatement(node)

	case *ast.WhileStatement:
		c.setLine(node.Token)
		outerLoops := c.loops
		defer func() {
			c.loops = outerLoops
		}()
		loopStart := len(c.currentInstructions())
		c.loops = append(c.loops, LoopContext{continuePos: loopStart, breakJumps: []int{}, continueJumps: []int{}})

		err := c.Compile(node.Condition)
		if err != nil {
			return true, err
		}

		jumpNotTruthyPos := c.emit(code.OpJumpNotTruthy, 9999)

		err = c.Compile(node.Body)
		if err != nil {
			return true, err
		}

		c.emit(code.OpJump, loopStart)

		afterBodyPos := len(c.currentInstructions())
		c.changeOperand(jumpNotTruthyPos, afterBodyPos)

		currentLoop := c.loops[len(c.loops)-1]
		c.loops = outerLoops
		for _, breakPos := range currentLoop.breakJumps {
			c.changeOperand(breakPos, afterBodyPos)
		}

	case *ast.BreakStatement:
		c.setLine(node.Token)
		if len(c.loops) == 0 {
			return true, c.makeError(node.Token.Line, node.Token.Col, "'break' statement outside of loop")
		}
		if err := c.emitEarlyExitCleanup(len(c.loops)); err != nil {
			return true, err
		}
		breakPos := c.emit(code.OpJump, 9999)
		c.loops[len(c.loops)-1].breakJumps = append(c.loops[len(c.loops)-1].breakJumps, breakPos)

	case *ast.ContinueStatement:
		c.setLine(node.Token)
		if len(c.loops) == 0 {
			return true, c.makeError(node.Token.Line, node.Token.Col, "'continue' statement outside of loop")
		}
		if err := c.emitEarlyExitCleanup(len(c.loops)); err != nil {
			return true, err
		}
		curr := &c.loops[len(c.loops)-1]
		if curr.continuePos != -1 {
			c.emit(code.OpJump, curr.continuePos)
		} else {
			pos := c.emit(code.OpJump, 9999)
			curr.continueJumps = append(curr.continueJumps, pos)
		}

	case *ast.ReturnStatement:
		c.setLine(node.Token)
		hasFinally := false
		for _, t := range c.tryStack {
			if t.finallyBlock != nil {
				hasFinally = true
				break
			}
		}
		if node.ReturnValue == nil {
			if err := c.emitEarlyExitCleanup(0); err != nil {
				return true, err
			}
			c.emit(code.OpReturn)
		} else if !hasFinally {
			err := c.Compile(node.ReturnValue)
			if err != nil {
				return true, err
			}
			if err := c.emitEarlyExitCleanup(0); err != nil {
				return true, err
			}
			c.emit(code.OpReturnValue)
		} else {
			err := c.Compile(node.ReturnValue)
			if err != nil {
				return true, err
			}
			c.destructCount++
			retName := fmt.Sprintf("__ret_tmp_%d", c.destructCount)
			retSym := c.defineScopedVar(retName, false)
			c.emitDefineVar(retSym)
			if err := c.emitEarlyExitCleanup(0); err != nil {
				return true, err
			}
			c.loadSymbol(retSym)
			c.emit(code.OpReturnValue)
		}

	case *ast.TryCatchStatement:
		return true, c.compileTryCatchStatement(node)

	case *ast.ThrowStatement:
		c.currentLine = node.Token.Line
		if node.Value != nil {
			err := c.Compile(node.Value)
			if err != nil {
				return true, err
			}
		} else {
			c.emit(code.OpNull)
		}
		c.emit(code.OpThrow)

	case *ast.DeferStatement:
		c.currentLine = node.Token.Line
		if node.Call == nil {
			return true, c.makeError(node.Token.Line, node.Token.Col, "defer statement requires an expression or function call")
		}
		if call, ok := node.Call.(*ast.CallExpression); ok {
			err := c.Compile(call.Function)
			if err != nil {
				return true, err
			}
			for _, arg := range call.Arguments {
				err := c.Compile(arg)
				if err != nil {
					return true, err
				}
			}
			c.emit(code.OpDefer, len(call.Arguments))
		} else {
			err := c.Compile(node.Call)
			if err != nil {
				return true, err
			}
			c.emit(code.OpDefer, 0)
		}

	default:
		return false, nil
	}

	return true, nil
}

func (c *Compiler) emitEarlyExitCleanup(minLoopDepth int) error {
	savedStack := append([]*TryContext(nil), c.tryStack...)
	defer func() { c.tryStack = savedStack }()

	for len(c.tryStack) > 0 {
		top := c.tryStack[len(c.tryStack)-1]
		if top.loopDepth < minLoopDepth {
			break
		}
		c.tryStack = c.tryStack[:len(c.tryStack)-1]
		if top.inTryBody {
			c.emit(code.OpPopHandler)
		}
		if top.finallyBlock != nil {
			if err := c.Compile(top.finallyBlock); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c *Compiler) resolveModulePath(importPath string) (string, error) {
	// Stage -1: Embedded local module FS (used by self-contained REPL / embedded tools)
	normBase := strings.ReplaceAll(c.BaseDir, "\\", "/")
	if c.moduleFS != nil && (normBase == c.moduleFSBase || strings.HasPrefix(normBase, "embed:modulefs")) {
		baseSub := strings.TrimPrefix(normBase, "embed:modulefs/")
		baseSub = strings.TrimPrefix(baseSub, "embed:modulefs")
		if baseSub == c.moduleFSBase && !strings.HasPrefix(normBase, "embed:modulefs") {
			baseSub = ""
		}
		rel := path.Clean(path.Join(baseSub, importPath))
		rel = strings.TrimPrefix(rel, "./")
		cands := []string{rel, rel + ".bmd", path.Join(rel, "index.bmd"), path.Join(rel, "main.bmd")}
		for _, cand := range cands {
			cand = strings.TrimPrefix(cand, "./")
			if data, err := fs.ReadFile(c.moduleFS, cand); err == nil && len(data) >= 0 {
				return "embed:modulefs/" + cand, nil
			}
		}
	}

	// Stage 0: Standalone Embedded Bundle (zero-dependency self-contained executables)
	if pkg.HasActiveBundle() {
		if bundlePath, _, ok := pkg.ResolveBundleModule(importPath, c.BaseDir); ok {
			return bundlePath, nil
		}
	}
	normBundleDir := strings.ReplaceAll(c.BaseDir, "\\", "/")
	if strings.HasPrefix(normBundleDir, "embed:bundle/") || strings.HasPrefix(normBundleDir, "embed:/bundle/") {
		if bundlePath, _, ok := pkg.ResolveBundleModule(importPath, c.BaseDir); ok {
			return bundlePath, nil
		}
	}

	// Stage 1: Embedded Standard Library ("std/...", "stdlib/...")
	var stdSubpath string
	if strings.HasPrefix(importPath, "std/") {
		stdSubpath = strings.TrimPrefix(importPath, "std/")
	} else if strings.HasPrefix(importPath, "stdlib/") {
		stdSubpath = strings.TrimPrefix(importPath, "stdlib/")
	}

	if stdSubpath != "" {
		// If currently compiling an embedded stdlib module (and no explicit BRAMAND_STDLIB override),
		// keep transitive std/... imports within the embedded stdlib.
		if os.Getenv("BRAMAND_STDLIB") == "" && (strings.HasPrefix(normBase, "embed:stdlib/") || strings.HasPrefix(normBase, "embed:/stdlib/")) {
			if embeddedPath, ok := stdlib.ResolveEmbeddedPath(stdSubpath); ok {
				return "embed:stdlib/" + embeddedPath, nil
			}
		}

		stdlibRoots := []string{}
		if env := os.Getenv("BRAMAND_STDLIB"); env != "" {
			stdlibRoots = append(stdlibRoots, env)
		}
		if execPath, err := os.Executable(); err == nil {
			execDir := filepath.Dir(execPath)
			stdlibRoots = append(stdlibRoots,
				filepath.Join(execDir, "stdlib"),
				filepath.Join(execDir, "..", "stdlib"),
			)
		}
		stdlibRoots = append(stdlibRoots, "stdlib", filepath.Join(".", "stdlib"))
		if c.BaseDir != "" && !strings.HasPrefix(normBase, "embed:") {
			stdlibRoots = append(stdlibRoots,
				filepath.Join(c.BaseDir, "stdlib"),
				filepath.Join(c.BaseDir, "..", "stdlib"),
				filepath.Join(c.BaseDir, "..", "..", "stdlib"),
			)
		}

		for _, root := range stdlibRoots {
			candidates := []string{
				filepath.Join(root, "bmd_std", stdSubpath, "index.bmd"),
				filepath.Join(root, "bmd_std", stdSubpath+".bmd"),
				filepath.Join(root, "bmd_std", stdSubpath),
				filepath.Join(root, stdSubpath, "index.bmd"),
				filepath.Join(root, stdSubpath+".bmd"),
				filepath.Join(root, stdSubpath),
			}
			for _, cand := range candidates {
				if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
					if abs, err := filepath.Abs(cand); err == nil {
						return abs, nil
					}
					return cand, nil
				}
			}
		}

		// Embedded standard library bundled in the binary takes priority over legacy ~/.bramand/stdlib
		if embeddedPath, ok := stdlib.ResolveEmbeddedPath(stdSubpath); ok {
			return "embed:stdlib/" + embeddedPath, nil
		}

		if homeDir, err := os.UserHomeDir(); err == nil {
			legacyRoots := []string{
				filepath.Join(homeDir, ".bramand", "stdlib"),
				filepath.Join(homeDir, ".bramand_libs", "stdlib"),
				filepath.Join(homeDir, ".bmd_libs", "stdlib"),
			}
			for _, root := range legacyRoots {
				candidates := []string{
					filepath.Join(root, "bmd_std", stdSubpath, "index.bmd"),
					filepath.Join(root, "bmd_std", stdSubpath+".bmd"),
					filepath.Join(root, "bmd_std", stdSubpath),
					filepath.Join(root, stdSubpath, "index.bmd"),
					filepath.Join(root, stdSubpath+".bmd"),
					filepath.Join(root, stdSubpath),
				}
				for _, cand := range candidates {
					if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
						if abs, err := filepath.Abs(cand); err == nil {
							return abs, nil
						}
						return cand, nil
					}
				}
			}
		}
	}

	// If current module being compiled is an embedded stdlib module, resolve relative imports
	normBaseDir := strings.ReplaceAll(c.BaseDir, "\\", "/")
	if strings.HasPrefix(normBaseDir, "embed:stdlib/") || strings.HasPrefix(normBaseDir, "embed:/stdlib/") {
		base := strings.TrimPrefix(normBaseDir, "embed:stdlib/")
		base = strings.TrimPrefix(base, "embed:/stdlib/")
		rel := path.Clean(path.Join(base, importPath))
		if embeddedPath, ok := stdlib.ResolveEmbeddedPath(rel); ok {
			return "embed:stdlib/" + embeddedPath, nil
		}
	}

	// Also check if bare name matches embedded stdlib (e.g. import "math" or import "json") unless explicit relative path
	isExplicitRel := strings.HasPrefix(importPath, "./") || strings.HasPrefix(importPath, "../")
	if !isExplicitRel && !filepath.IsAbs(importPath) {
		if embeddedPath, ok := stdlib.ResolveEmbeddedPath(importPath); ok {
			return "embed:stdlib/" + embeddedPath, nil
		}
	}

	// Stage 2: Relative Local Paths (starts with "./" or "../") or local file

	// Helper to resolve directory entrypoint using Three-Tier Fallback Engine
	checkDirEntrypoint := func(dir string) (string, bool, error) {
		fi, err := os.Stat(dir)
		if err == nil && fi.IsDir() {
			entry, err := pkg.ResolvePackageEntrypoint(dir)
			if err != nil {
				return "", true, err
			}
			return entry, true, nil
		}
		return "", false, nil
	}

	// Helper to check file candidates
	checkFileCandidate := func(cand string) (string, bool) {
		if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
			abs, err := filepath.Abs(cand)
			if err == nil {
				return abs, true
			}
			return cand, true
		}
		return "", false
	}

	// If BaseDir is set:
	if c.BaseDir != "" {
		target := filepath.Join(c.BaseDir, importPath)
		// Check if it's a directory package with Three-Tier fallback
		if entry, isDir, err := checkDirEntrypoint(target); isDir {
			if err != nil {
				return "", err
			}
			return entry, nil
		}
		// Check file candidates
		if strings.HasSuffix(target, ".bmd") {
			if resolved, ok := checkFileCandidate(target); ok {
				return resolved, nil
			}
		} else {
			if resolved, ok := checkFileCandidate(target + ".bmd"); ok {
				return resolved, nil
			}
			if resolved, ok := checkFileCandidate(filepath.Join(target, "main.bmd")); ok {
				return resolved, nil
			}
			if resolved, ok := checkFileCandidate(filepath.Join(target, "index.bmd")); ok {
				return resolved, nil
			}
		}
	}

	// Check relative to current working directory:
	if isExplicitRel || c.BaseDir == "" || !filepath.IsAbs(importPath) {
		target := importPath
		if entry, isDir, err := checkDirEntrypoint(target); isDir {
			if err != nil {
				return "", err
			}
			return entry, nil
		}
		if strings.HasSuffix(target, ".bmd") {
			if resolved, ok := checkFileCandidate(target); ok {
				return resolved, nil
			}
		} else {
			if resolved, ok := checkFileCandidate(target + ".bmd"); ok {
				return resolved, nil
			}
			if resolved, ok := checkFileCandidate(filepath.Join(target, "main.bmd")); ok {
				return resolved, nil
			}
			if resolved, ok := checkFileCandidate(filepath.Join(target, "index.bmd")); ok {
				return resolved, nil
			}
		}
	}

	// Stage 3: Global Centralized Cache ($HOME/.bmd_libs/)
	// Check centralized registry using Three-Tier Fallback Engine
	if !isExplicitRel {
		if regEntry, err := pkg.ResolveRegistryPackage(importPath); err == nil {
			return regEntry, nil
		} else if _, isBroken := err.(*pkg.BrokenManifestError); isBroken {
			return "", err
		}

		// Check transitive dependencies from enclosing package manifest
		if c.currentFile != "" {
			if manifest, _ := pkg.FindPackageManifest(c.currentFile); manifest != nil && manifest.Dependencies != nil {
				if depTarget, ok := manifest.Dependencies[importPath]; ok {
					// depTarget can be a version (e.g. "1.0.0") or full spec (e.g. "github.com/user/pkg@1.0.0")
					candidates := []string{
						depTarget,
						importPath + "@" + depTarget,
						importPath + "/" + depTarget,
					}
					for _, cand := range candidates {
						if regEntry, err := pkg.ResolveRegistryPackage(cand); err == nil {
							return regEntry, nil
						}
					}
				}
			}
		}

		// Legacy cache check ($HOME/.bmd_libs and $HOME/.bramand_libs)
		homeDir, err := os.UserHomeDir()
		if err == nil {
			legacyRoots := []string{
				filepath.Join(homeDir, ".bmd_libs"),
				filepath.Join(homeDir, ".bramand_libs"),
			}
			for _, libsDir := range legacyRoots {
				targetDir := filepath.Join(libsDir, importPath)
				if entry, isDir, err := checkDirEntrypoint(targetDir); isDir && err == nil {
					return entry, nil
				}
				libCandidates := []string{
					filepath.Join(libsDir, importPath, "main.bmd"),
					filepath.Join(libsDir, importPath, "index.bmd"),
					filepath.Join(libsDir, importPath+".bmd"),
					filepath.Join(libsDir, importPath),
				}
				for _, cand := range libCandidates {
					if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
						if abs, err := filepath.Abs(cand); err == nil {
							return abs, nil
						}
						return cand, nil
					}
				}
			}
		}
	}

	return "", fmt.Errorf("module '%s' not found locally or in ~/.bmd_libs", importPath)
}

func (c *Compiler) compileForInStatement(node *ast.ForInStatement) error {
	c.setLine(node.Token)
	savedSym := c.symbolTable
	outerLoops := c.loops
	c.enterBlockScope()
	defer func() {
		c.symbolTable = savedSym
		c.loops = outerLoops
	}()

	c.iterCount++
	iterID := c.iterCount
	iterName := fmt.Sprintf("__iter_%d", iterID)
	snapName := fmt.Sprintf("__iter_snap_%d", iterID)
	isHashName := fmt.Sprintf("__iter_ishash_%d", iterID)
	idxName := fmt.Sprintf("__idx_%d", iterID)

	// 1. Evaluate iterable once and store in local iterSym
	if err := c.Compile(node.Iterable); err != nil {
		return err
	}
	iterSym := c.symbolTable.DefineLocal(iterName, false)
	c.emit(code.OpDefLocal, iterSym.Index)

	// 2. Snapshot Hash keys once (O(N log N) total) or String runes once (O(N) total)
	snapSym := c.symbolTable.DefineLocal(snapName, false)
	isHashSym := c.symbolTable.DefineLocal(isHashName, false)

	// Check type(iter) == "HASH"
	if err := c.emitBuiltin("type"); err != nil {
		return err
	}
	c.loadSymbol(iterSym)
	c.emit(code.OpCall, 1)
	c.emit(code.OpConstant, c.addConstant(&object.String{Value: "HASH"}))
	c.emit(code.OpEqual)
	jumpNotHashPos := c.emit(code.OpJumpNotTruthy, 9999)

	c.emit(code.OpTrue)
	c.emit(code.OpDefLocal, isHashSym.Index)
	if err := c.emitBuiltin("keys"); err != nil {
		return err
	}
	c.loadSymbol(iterSym)
	c.emit(code.OpCall, 1)
	c.emit(code.OpDefLocal, snapSym.Index)
	jumpAfterSnapPos1 := c.emit(code.OpJump, 9999)

	// Not HASH: check type(iter) == "STRING"
	notHashPos := len(c.currentInstructions())
	c.changeOperand(jumpNotHashPos, notHashPos)
	c.emit(code.OpFalse)
	c.emit(code.OpDefLocal, isHashSym.Index)

	if err := c.emitBuiltin("type"); err != nil {
		return err
	}
	c.loadSymbol(iterSym)
	c.emit(code.OpCall, 1)
	c.emit(code.OpConstant, c.addConstant(&object.String{Value: "STRING"}))
	c.emit(code.OpEqual)
	jumpNotStrPos := c.emit(code.OpJumpNotTruthy, 9999)

	if err := c.emitBuiltin("split"); err != nil {
		return err
	}
	c.loadSymbol(iterSym)
	c.emit(code.OpConstant, c.addConstant(&object.String{Value: ""}))
	c.emit(code.OpCall, 2)
	c.emit(code.OpDefLocal, snapSym.Index)
	jumpAfterSnapPos2 := c.emit(code.OpJump, 9999)

	// Direct Array / Tuple / Bytes / fallback
	notStrPos := len(c.currentInstructions())
	c.changeOperand(jumpNotStrPos, notStrPos)
	c.loadSymbol(iterSym)
	c.emit(code.OpDefLocal, snapSym.Index)

	afterSnapPos := len(c.currentInstructions())
	c.changeOperand(jumpAfterSnapPos1, afterSnapPos)
	c.changeOperand(jumpAfterSnapPos2, afterSnapPos)

	// 3. Initialize idx = 0
	c.emit(code.OpConstant, c.addConstant(&object.Integer{Value: 0}))
	idxSym := c.symbolTable.DefineLocal(idxName, false)
	c.emit(code.OpDefLocal, idxSym.Index)

	// 4. Define loop variable(s) in LocalScope so each iteration detaches its Cell via OpDefLocal
	itemSym := c.symbolTable.DefineLocal(node.Item.Value, false)
	var userIdxSym Symbol
	if node.Index != nil {
		userIdxSym = c.symbolTable.DefineLocal(node.Index.Value, false)
	}

	// 5. Loop start condition: __iter_len(snap) > idx
	loopStart := len(c.currentInstructions())
	c.loops = append(c.loops, LoopContext{continuePos: -1, breakJumps: []int{}, continueJumps: []int{}})

	if err := c.emitBuiltin("__iter_len"); err != nil {
		return err
	}
	c.loadSymbol(snapSym)
	c.emit(code.OpCall, 1)

	c.loadSymbol(idxSym)
	c.emit(code.OpGreaterThan)

	jumpNotTruthyPos := c.emit(code.OpJumpNotTruthy, 9999)

	// 6. Fetch loop variables per iteration with OpDefLocal
	if node.Index != nil {
		c.loadSymbol(isHashSym)
		jumpNotHashFetch := c.emit(code.OpJumpNotTruthy, 9999)

		// Hash 2-var: k = snap[idx], v = iter[k]
		c.loadSymbol(snapSym)
		c.loadSymbol(idxSym)
		c.emit(code.OpIndex)
		c.emit(code.OpDefLocal, userIdxSym.Index)

		c.loadSymbol(iterSym)
		c.loadSymbol(userIdxSym)
		c.emit(code.OpIndex)
		c.emit(code.OpDefLocal, itemSym.Index)
		jumpAfterFetch := c.emit(code.OpJump, 9999)

		// Sequence 2-var: k = idx, v = __iter_item(snap, idx)
		seqFetchPos := len(c.currentInstructions())
		c.changeOperand(jumpNotHashFetch, seqFetchPos)
		c.loadSymbol(idxSym)
		c.emit(code.OpDefLocal, userIdxSym.Index)

		if err := c.emitBuiltin("__iter_item"); err != nil {
			return err
		}
		c.loadSymbol(snapSym)
		c.loadSymbol(idxSym)
		c.emit(code.OpCall, 2)
		c.emit(code.OpDefLocal, itemSym.Index)

		afterFetchPos := len(c.currentInstructions())
		c.changeOperand(jumpAfterFetch, afterFetchPos)
	} else {
		// 1-var: x = __iter_item(snap, idx)
		if err := c.emitBuiltin("__iter_item"); err != nil {
			return err
		}
		c.loadSymbol(snapSym)
		c.loadSymbol(idxSym)
		c.emit(code.OpCall, 2)
		c.emit(code.OpDefLocal, itemSym.Index)
	}

	// 7. Compile body
	if err := c.Compile(node.Body); err != nil {
		return err
	}

	// 8. Increment idx (continue jump target)
	continuePos := len(c.currentInstructions())
	c.loadSymbol(idxSym)
	c.emit(code.OpConstant, c.addConstant(&object.Integer{Value: 1}))
	c.emit(code.OpAdd)
	c.emit(code.OpSetLocal, idxSym.Index)

	c.emit(code.OpJump, loopStart)

	// 9. Backpatch break, continue, and loop-exit jumps
	afterLoopPos := len(c.currentInstructions())
	c.changeOperand(jumpNotTruthyPos, afterLoopPos)

	currentLoop := c.loops[len(c.loops)-1]
	c.loops = outerLoops

	for _, bPos := range currentLoop.breakJumps {
		c.changeOperand(bPos, afterLoopPos)
	}
	for _, cPos := range currentLoop.continueJumps {
		c.changeOperand(cPos, continuePos)
	}
	return c.compileErr
}

func (c *Compiler) compileStructStatement(node *ast.StructStatement) error {
	c.setLine(node.Token)
	if err := c.checkNotConstRedecl(node.Name.Value, node.Token.Line, node.Token.Col); err != nil {
		return err
	}
	structSym := c.defineScopedVar(node.Name.Value, false)

	outerLoops := c.loops
	outerTryStack := c.tryStack
	savedScopeIdx := c.scopeIndex
	savedSym := c.symbolTable
	c.loops = []LoopContext{}
	c.tryStack = nil

	c.enterScope()
	cleaned := false
	defer func() {
		if !cleaned {
			c.scopes = c.scopes[:savedScopeIdx+1]
			c.scopeIndex = savedScopeIdx
			c.symbolTable = savedSym
		}
		c.loops = outerLoops
		c.tryStack = outerTryStack
	}()

	for _, e := range node.Embeds {
		c.symbolTable.Define(e.Value, false)
	}
	for _, f := range node.Fields {
		c.symbolTable.Define(f.Value, false)
	}

	for _, m := range node.Methods {
		if err := c.Compile(m); err != nil {
			return err
		}
		for i := len(c.constants) - 1; i >= 0; i-- {
			if cf, ok := c.constants[i].(*object.CompiledFunction); ok {
				cf.IsMethod = true
				break
			}
		}
		fnSym := c.symbolTable.Define(m.Name, false)
		c.emit(code.OpSetLocal, fnSym.Index)
	}

	numPairs := 1 + len(node.Fields) + len(node.Methods) + len(node.Embeds)
	if len(node.Embeds) > 0 {
		numPairs++ // for __embeds__ array
	}

	c.emit(code.OpConstant, c.addConstant(&object.String{Value: "__struct__"}))
	c.emit(code.OpConstant, c.addConstant(&object.String{Value: node.Name.Value}))

	for _, e := range node.Embeds {
		c.emit(code.OpConstant, c.addConstant(&object.String{Value: e.Value}))
		sym, _ := c.symbolTable.Resolve(e.Value)
		c.loadSymbol(sym)
	}

	if len(node.Embeds) > 0 {
		c.emit(code.OpConstant, c.addConstant(&object.String{Value: "__embeds__"}))
		for _, e := range node.Embeds {
			sym, _ := c.symbolTable.Resolve(e.Value)
			c.loadSymbol(sym)
		}
		c.emit(code.OpArray, len(node.Embeds))
	}

	for _, f := range node.Fields {
		c.emit(code.OpConstant, c.addConstant(&object.String{Value: f.Value}))
		sym, _ := c.symbolTable.Resolve(f.Value)
		c.loadSymbol(sym)
	}

	for _, m := range node.Methods {
		c.emit(code.OpConstant, c.addConstant(&object.String{Value: m.Name}))
		sym, _ := c.symbolTable.Resolve(m.Name)
		c.loadSymbol(sym)
	}

	c.emit(code.OpHash, numPairs*2)
	c.emit(code.OpReturnValue)

	freeSymbols := c.symbolTable.FreeSymbols
	numLocals := c.symbolTable.numDefinitions
	if numLocals > 65535 {
		return c.makeError(node.Token.Line, node.Token.Col, "struct constructor exceeds maximum of 65535 local variables")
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

	compiledFn := &object.CompiledFunction{
		Name:          node.Name.Value,
		Instructions:  instructions,
		NumLocals:     numLocals,
		NumParameters: len(node.Embeds) + len(node.Fields),
		SourceMap:     sourceLines,
		FreeNames:     freeNames,
		Contract:      c.currentContract,
	}

	fnIndex := c.addConstant(compiledFn)
	c.emit(code.OpClosure, fnIndex, len(freeSymbols))
	c.emitDefineVar(structSym)
	return c.compileErr
}

func (c *Compiler) compileImportStatement(node *ast.ImportStatement) error {
	c.setLine(node.Token)
	if node.Alias == "" && (c.symbolTable.Outer != nil || c.symbolTable.isBlock) {
		return c.makeError(node.Token.Line, node.Token.Col, "bare import without 'as' alias is only allowed at top-level")
	}
	if node.Alias != "" {
		if err := c.checkNotConstRedecl(node.Alias, node.Token.Line, node.Token.Col); err != nil {
			return err
		}
	}

	filePath, err := c.resolveModulePath(node.Path)
	if err != nil {
		return c.makeError(node.Token.Line, node.Token.Col, "cannot import module '%s': %s", node.Path, err)
	}

	if strings.HasPrefix(filePath, "embed:/") {
		filePath = "embed:" + strings.TrimPrefix(filePath, "embed:/")
	}
	canonicalKey := filePath
	if !strings.HasPrefix(filePath, "embed:") {
		if abs, err := filepath.Abs(filePath); err == nil {
			canonicalKey = filepath.Clean(abs)
		} else {
			canonicalKey = filepath.Clean(filePath)
		}
	}

	if c.importingModules[canonicalKey] {
		return c.makeError(node.Token.Line, node.Token.Col, "circular import detected: module '%s' is already being imported", node.Path)
	}

	singletonSym, isCached := c.moduleSingletons[canonicalKey]
	if !isCached {
		c.importingModules[canonicalKey] = true
		defer func() {
			delete(c.importingModules, canonicalKey)
		}()
		c.importedModules[canonicalKey] = true

		var data []byte
		if strings.HasPrefix(filePath, "embed:modulefs/") && c.moduleFS != nil {
			relPath := strings.TrimPrefix(filePath, "embed:modulefs/")
			data, err = fs.ReadFile(c.moduleFS, relPath)
		} else if strings.HasPrefix(filePath, "embed:stdlib/") || strings.HasPrefix(filePath, "embed:/stdlib/") {
			data, err = stdlib.ReadFile(filePath)
		} else if strings.HasPrefix(filePath, "embed:bundle/") || strings.HasPrefix(filePath, "embed:/bundle/") {
			data, err = pkg.ReadActiveBundleFile(filePath)
		} else {
			data, err = os.ReadFile(filePath)
		}
		if err != nil {
			return c.makeError(node.Token.Line, node.Token.Col, "cannot import module '%s': %s", node.Path, err)
		}

		if c.importedModulePaths != nil {
			if existing, exists := c.importedModulePaths[node.Path]; !exists || existing == canonicalKey {
				c.importedModulePaths[node.Path] = canonicalKey
			} else {
				c.importedModulePaths[canonicalKey] = canonicalKey
			}
		}
		if c.importedModuleSources != nil {
			c.importedModuleSources[canonicalKey] = data
		}

		manifest, _ := pkg.FindPackageManifest(filePath)
		if manifest != nil && c.importedModuleManifests != nil {
			c.importedModuleManifests[canonicalKey] = manifest
		}

		var contract *object.PackageContract
		if manifest != nil {
			contract = &object.PackageContract{
				PackageName:     manifest.Name,
				Network:         manifest.Permissions.Network,
				FilesystemRead:  manifest.Permissions.FilesystemRead,
				FilesystemWrite: manifest.Permissions.FilesystemWrite,
				Subprocess:      manifest.Permissions.Subprocess,
				Declared:        true,
			}
		}

		l := lexer.New(string(data))
		p := parser.New(l)
		moduleProgram := p.ParseProgram()
		if len(p.SyntaxErrors) > 0 {
			return c.makeError(node.Token.Line, node.Token.Col, "syntax error in module '%s': %s", node.Path, p.SyntaxErrors[0].Message)
		} else if len(p.Errors()) > 0 {
			return c.makeError(node.Token.Line, node.Token.Col, "syntax error in module '%s': %s", node.Path, p.Errors()[0])
		}

		prevBaseDir := c.BaseDir
		prevFile := c.currentFile
		prevSource := c.currentSource
		prevContract := c.currentContract
		prevSymTable := c.symbolTable
		prevTryStack := c.tryStack
		prevLoops := c.loops
		prevLine := c.currentLine
		savedScopeIdx := c.scopeIndex

		// Compile module initialization into an isolated zero-arg initFn so lazy/scoped imports
		// initialize once without leaking module locals or OpEnterPackage into caller frames.
		c.enterScope()
		cleaned := false
		defer func() {
			if !cleaned {
				c.scopes = c.scopes[:savedScopeIdx+1]
				c.scopeIndex = savedScopeIdx
			}
			c.BaseDir = prevBaseDir
			c.symbolTable = prevSymTable
			c.tryStack = prevTryStack
			c.loops = prevLoops
			c.currentLine = prevLine
			c.SetCurrentFile(prevFile, prevSource)
			c.currentContract = prevContract
		}()

		if strings.HasPrefix(filePath, "embed:") {
			c.BaseDir = path.Dir(filePath)
		} else {
			c.BaseDir = filepath.Dir(filePath)
		}

		modSymTable := NewModuleSymbolTable(c.rootSymbolTable())
		c.symbolTable = modSymTable
		c.tryStack = nil
		c.loops = nil
		c.currentLine = 1
		c.SetCurrentFile(canonicalKey, string(data))
		c.currentContract = contract

		var enteredContract bool
		if contract != nil {
			contractIdx := c.addConstant(contract)
			c.emit(code.OpEnterPackage, contractIdx)
			enteredContract = true
		}

		exportedNames := []string{}
		seenExport := make(map[string]bool)
		addExportName := func(n string) {
			if n != "" && !seenExport[n] {
				seenExport[n] = true
				exportedNames = append(exportedNames, n)
			}
		}

		for _, stmt := range moduleProgram.Statements {
			switch s := stmt.(type) {
			case *ast.LetStatement:
				if s.Name != nil {
					addExportName(s.Name.Value)
				} else if s.Pattern != nil {
					collectPatternNames(s.Pattern, addExportName)
				}
			case *ast.ConstStatement:
				if s.Name != nil {
					addExportName(s.Name.Value)
				} else if s.Pattern != nil {
					collectPatternNames(s.Pattern, addExportName)
				}
			case *ast.ExpressionStatement:
				if fnLit, ok := s.Expression.(*ast.FunctionLiteral); ok && fnLit.Name != "" {
					addExportName(fnLit.Name)
				}
			case *ast.StructStatement:
				addExportName(s.Name.Value)
			case *ast.EnumStatement:
				addExportName(s.Name.Value)
			case *ast.ImportStatement:
				if s.Alias != "" {
					addExportName(s.Alias)
				}
			}
			if err := c.Compile(stmt); err != nil {
				return err
			}
		}

		exportSyms := make(map[string]Symbol, len(exportedNames))
		pairCount := len(exportedNames)
		for _, name := range exportedNames {
			c.emit(code.OpConstant, c.addConstant(&object.String{Value: name}))
			sym, ok := modSymTable.Resolve(name)
			if !ok {
				c.emit(code.OpNull)
			} else {
				exportSyms[name] = sym
				c.loadSymbol(sym)
			}
		}

		// Alias process.spawn -> spawn_process when bmd_std/process/index.bmd avoids 'let spawn'
		if strings.HasSuffix(canonicalKey, "bmd_std/process/index.bmd") || strings.HasSuffix(canonicalKey, filepath.Join("bmd_std", "process", "index.bmd")) {
			if spSym, hasSP := exportSyms["spawn_process"]; hasSP {
				if _, hasSpawn := exportSyms["spawn"]; !hasSpawn {
					c.emit(code.OpConstant, c.addConstant(&object.String{Value: "spawn"}))
					c.loadSymbol(spSym)
					exportSyms["spawn"] = spSym
					pairCount++
				}
			}
		}

		c.moduleExports[canonicalKey] = exportedNames
		c.moduleExportSymbols[canonicalKey] = exportSyms

		c.emit(code.OpHash, pairCount*2)
		modPathConst := c.addConstant(&object.String{Value: canonicalKey})
		c.emit(code.OpModule, modPathConst)

		singletonName := fmt.Sprintf("__mod_singleton_%d", len(c.moduleSingletons))
		singletonSym = c.rootSymbolTable().DefineGlobal(singletonName, true)
		c.emit(code.OpSetGlobal, singletonSym.Index)

		if enteredContract {
			c.emit(code.OpLeavePackage)
		}
		c.emit(code.OpNull)
		c.emit(code.OpReturnValue)

		modNumLocals := modSymTable.NumLocals()
		if modNumLocals > 65535 {
			return c.makeError(node.Token.Line, node.Token.Col, "module '%s' exceeds maximum of 65535 local variables", node.Path)
		}
		initIns, initSrc := c.leaveScope()
		cleaned = true

		compiledInitFn := &object.CompiledFunction{
			Name:          "<init:" + node.Path + ">",
			Instructions:  initIns,
			NumLocals:     modNumLocals,
			NumParameters: 0,
			SourceMap:     initSrc,
			Contract:      contract,
		}
		initFnIdx := c.addConstant(compiledInitFn)
		c.moduleInitFns[canonicalKey] = initFnIdx
		c.moduleSingletons[canonicalKey] = singletonSym

		// Restore caller context cleanly
		c.BaseDir = prevBaseDir
		c.symbolTable = prevSymTable
		c.tryStack = prevTryStack
		c.loops = prevLoops
		c.currentLine = prevLine
		c.SetCurrentFile(prevFile, prevSource)
		c.currentContract = prevContract
	}

	// Lazy-init guard: if singletonSym == null { initFn(); }
	initFnIdx := c.moduleInitFns[canonicalKey]
	c.loadSymbol(singletonSym)
	c.emit(code.OpNull)
	c.emit(code.OpEqual)
	skipInitJump := c.emit(code.OpJumpNotTruthy, 9999)
	c.emit(code.OpClosure, initFnIdx, 0)
	c.emit(code.OpCall, 0)
	c.emit(code.OpPop)
	c.changeOperand(skipInitJump, len(c.currentInstructions()))

	if node.Alias != "" {
		c.loadSymbol(singletonSym)
		aliasSym := c.defineScopedVar(node.Alias, false)
		c.emitDefineVar(aliasSym)
	} else {
		exportSyms := c.moduleExportSymbols[canonicalKey]
		for _, name := range c.moduleExports[canonicalKey] {
			if sym, ok := exportSyms[name]; ok {
				if err := c.checkNotConstRedecl(name, node.Token.Line, node.Token.Col); err != nil {
					return err
				}
				c.symbolTable.store[name] = sym
			}
		}
	}
	return c.compileErr
}

func collectPatternNames(pattern ast.Node, add func(string)) {
	switch pat := pattern.(type) {
	case *ast.ArrayPattern:
		for _, el := range pat.Elements {
			if rp, ok := el.(*ast.RestPattern); ok && rp.Target != nil {
				add(rp.Target.Value)
			} else if ident, ok := el.(*ast.Identifier); ok {
				add(ident.Value)
			}
		}
	case *ast.HashPattern:
		for _, key := range pat.Keys {
			if key != nil {
				add(key.Value)
			}
		}
	case *ast.TuplePattern:
		for _, el := range pat.Elements {
			if rp, ok := el.(*ast.RestPattern); ok && rp.Target != nil {
				add(rp.Target.Value)
			} else if ident, ok := el.(*ast.Identifier); ok {
				add(ident.Value)
			}
		}
	}
}

func (c *Compiler) compileTryCatchStatement(node *ast.TryCatchStatement) error {
	c.setLine(node.Token)
	savedTryStack := append([]*TryContext(nil), c.tryStack...)
	savedSym := c.symbolTable
	defer func() {
		c.tryStack = savedTryStack
		c.symbolTable = savedSym
	}()

	tryCtx := &TryContext{
		inTryBody:    true,
		finallyBlock: node.FinallyBlock,
		loopDepth:    len(c.loops),
	}
	c.tryStack = append(c.tryStack, tryCtx)

	pushHandlerPos := c.emit(code.OpPushHandler, 9999)

	if err := c.Compile(node.Block); err != nil {
		return err
	}

	tryCtx.inTryBody = false
	c.emit(code.OpPopHandler)
	jumpPastCatchPos := c.emit(code.OpJump, 9999)

	catchTarget := len(c.currentInstructions())
	c.changeOperand(pushHandlerPos, catchTarget)

	var jumpNormalFinallyPos int = -1

	if node.CatchBlock != nil {
		catchSavedSym := c.symbolTable
		c.enterBlockScope()

		if node.CatchVar != nil {
			if err := c.checkNotConstRedecl(node.CatchVar.Value, node.Token.Line, node.Token.Col); err != nil {
				c.symbolTable = catchSavedSym
				return err
			}
			symbol := c.defineScopedVar(node.CatchVar.Value, false)
			c.emitDefineVar(symbol)
		} else {
			c.emit(code.OpPop)
		}

		var catchFinallyHandlerPos int = -1
		if node.FinallyBlock != nil {
			// Guard catch block so if catch throws (or exits early), finally still runs.
			tryCtx.inTryBody = true
			catchFinallyHandlerPos = c.emit(code.OpPushHandler, 9999)
		}

		for _, s := range node.CatchBlock.Statements {
			if err := c.Compile(s); err != nil {
				c.symbolTable = catchSavedSym
				return err
			}
		}

		if node.FinallyBlock != nil {
			tryCtx.inTryBody = false
			c.emit(code.OpPopHandler)
			jumpNormalFinallyPos = c.emit(code.OpJump, 9999)

			catchThrowTarget := len(c.currentInstructions())
			c.changeOperand(catchFinallyHandlerPos, catchThrowTarget)

			tmpErrSym := c.defineScopedVar("__catch_finally_err", false)
			c.emitDefineVar(tmpErrSym)

			savedFinally := tryCtx.finallyBlock
			tryCtx.finallyBlock = nil
			err := c.Compile(node.FinallyBlock)
			tryCtx.finallyBlock = savedFinally
			if err != nil {
				c.symbolTable = catchSavedSym
				return err
			}

			c.loadSymbol(tmpErrSym)
			c.emit(code.OpThrow)
		}
		c.symbolTable = catchSavedSym
	} else {
		// Try-finally without catch: save error, run finally block (without re-triggering own tryCtx), then re-throw.
		finallySavedSym := c.symbolTable
		c.enterBlockScope()
		tmpErrSym := c.defineScopedVar("__finally_err", false)
		c.emitDefineVar(tmpErrSym)

		if node.FinallyBlock != nil {
			savedFinally := tryCtx.finallyBlock
			tryCtx.finallyBlock = nil
			err := c.Compile(node.FinallyBlock)
			tryCtx.finallyBlock = savedFinally
			if err != nil {
				c.symbolTable = finallySavedSym
				return err
			}
		}

		c.loadSymbol(tmpErrSym)
		c.emit(code.OpThrow)
		c.symbolTable = finallySavedSym
	}

	afterCatchPos := len(c.currentInstructions())
	c.changeOperand(jumpPastCatchPos, afterCatchPos)
	if jumpNormalFinallyPos != -1 {
		c.changeOperand(jumpNormalFinallyPos, afterCatchPos)
	}

	c.tryStack = savedTryStack
	if node.FinallyBlock != nil {
		if err := c.Compile(node.FinallyBlock); err != nil {
			return err
		}
	}
	return c.compileErr
}

func (c *Compiler) compileDestructuring(pattern ast.Node, value ast.Expression, isConst bool, tok token.Token) error {
	c.setLine(tok)
	err := c.Compile(value)
	if err != nil {
		return err
	}

	c.destructCount++
	tmpName := fmt.Sprintf("__destruct_tmp_%d", c.destructCount)
	tmpSym := c.defineScopedVar(tmpName, false)
	c.emitDefineVar(tmpSym)

	checkTarget := func(name string) error {
		if isConst {
			if _, ok := c.symbolTable.store[name]; ok {
				return c.makeError(tok.Line, tok.Col, "cannot re-declare constant '%s'", name)
			}
			return nil
		}
		return c.checkNotConstRedecl(name, tok.Line, tok.Col)
	}

	switch pat := pattern.(type) {
	case *ast.ArrayPattern:
		for i, el := range pat.Elements {
			if rp, ok := el.(*ast.RestPattern); ok {
				if rp.Target == nil {
					return c.makeError(tok.Line, tok.Col, "invalid rest destructuring target")
				}
				if err := checkTarget(rp.Target.Value); err != nil {
					return err
				}
				if err := c.emitBuiltin("slice"); err != nil {
					return err
				}
				c.loadSymbol(tmpSym)
				c.emit(code.OpConstant, c.addConstant(&object.Integer{Value: int64(i)}))
				c.emit(code.OpNull)
				c.emit(code.OpNull)
				c.emit(code.OpCall, 4)

				targetSym := c.defineScopedVar(rp.Target.Value, isConst)
				c.emitDefineVar(targetSym)
			} else if ident, ok := el.(*ast.Identifier); ok {
				if err := checkTarget(ident.Value); err != nil {
					return err
				}
				c.loadSymbol(tmpSym)
				c.emit(code.OpConstant, c.addConstant(&object.Integer{Value: int64(i)}))
				c.emit(code.OpIndex)

				sym := c.defineScopedVar(ident.Value, isConst)
				c.emitDefineVar(sym)
			}
		}

	case *ast.HashPattern:
		for _, key := range pat.Keys {
			if key == nil {
				continue
			}
			if err := checkTarget(key.Value); err != nil {
				return err
			}
			c.loadSymbol(tmpSym)
			c.emit(code.OpConstant, c.addConstant(&object.String{Value: key.Value}))
			c.emit(code.OpIndex)

			sym := c.defineScopedVar(key.Value, isConst)
			c.emitDefineVar(sym)
		}

	case *ast.TuplePattern:
		for i, el := range pat.Elements {
			if rp, ok := el.(*ast.RestPattern); ok {
				if rp.Target == nil {
					return c.makeError(tok.Line, tok.Col, "invalid rest destructuring target")
				}
				if err := checkTarget(rp.Target.Value); err != nil {
					return err
				}
				if err := c.emitBuiltin("slice"); err != nil {
					return err
				}
				c.loadSymbol(tmpSym)
				c.emit(code.OpConstant, c.addConstant(&object.Integer{Value: int64(i)}))
				c.emit(code.OpNull)
				c.emit(code.OpNull)
				c.emit(code.OpCall, 4)

				targetSym := c.defineScopedVar(rp.Target.Value, isConst)
				c.emitDefineVar(targetSym)
			} else if ident, ok := el.(*ast.Identifier); ok {
				if err := checkTarget(ident.Value); err != nil {
					return err
				}
				c.loadSymbol(tmpSym)
				c.emit(code.OpConstant, c.addConstant(&object.Integer{Value: int64(i)}))
				c.emit(code.OpIndex)

				sym := c.defineScopedVar(ident.Value, isConst)
				c.emitDefineVar(sym)
			}
		}
	}

	return nil
}
