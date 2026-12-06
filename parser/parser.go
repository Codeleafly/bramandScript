package parser

import (
	"bramandscript/ast"
	"bramandscript/lexer"
	"bramandscript/token"
	"fmt"
	"math/big"
	"strconv"
	"strings"
)

// Precedence levels
const (
	_ int = iota
	LOWEST
	PIPE        // |>
	SEND        // <-
	CONDITIONAL // ? :
	NULLISH     // ??
	LOGICAL_OR  // ||
	LOGICAL_AND // &&
	BIT_OR      // |
	BIT_XOR     // ^
	BIT_AND     // &
	EQUALS      // == or !=
	LESSGREATER // > or < or >= or <=
	SHIFT       // << or >>
	SUM         // + or -
	PRODUCT     // * or / or %
	POWER       // **
	PREFIX      // -X or !X
	CALL        // myFunction(X)
	INDEX       // array[index]
)

var precedences = map[token.TokenType]int{
	token.PIPE_OP:      PIPE,
	token.SEND_RECV:    SEND,
	token.QUESTION:     CONDITIONAL,
	token.COALESCE:     NULLISH,
	token.OR:           LOGICAL_OR,
	token.AND:          LOGICAL_AND,
	token.BIT_OR:       BIT_OR,
	token.BIT_XOR:      BIT_XOR,
	token.BIT_AND:      BIT_AND,
	token.EQ:           EQUALS,
	token.NOT_EQ:       EQUALS,
	token.LT:           LESSGREATER,
	token.GT:           LESSGREATER,
	token.LTE:          LESSGREATER,
	token.GTE:          LESSGREATER,
	token.SHIFT_LEFT:   SHIFT,
	token.SHIFT_RIGHT:  SHIFT,
	token.PLUS:         SUM,
	token.MINUS:        SUM,
	token.SLASH:        PRODUCT,
	token.ASTERISK:     PRODUCT,
	token.MODULO:       PRODUCT,
	token.POWER:        POWER,
	token.LPAREN:       CALL,
	token.LBRACKET:     INDEX,
	token.DOT:          INDEX,
	token.QUESTION_DOT: INDEX,
}

type (
	prefixParseFn func() ast.Expression
	infixParseFn  func(ast.Expression) ast.Expression
)

type SyntaxError struct {
	Line    int
	Col     int
	Message string
}

type Parser struct {
	l *lexer.Lexer

	curToken  token.Token
	peekToken token.Token

	errors       []string
	SyntaxErrors []SyntaxError

	prefixParseFns map[token.TokenType]prefixParseFn
	infixParseFns  map[token.TokenType]infixParseFn

	destructCounter int
	ternaryDepth    int
}

func (p *Parser) enterBracketScope() func() {
	saved := p.ternaryDepth
	p.ternaryDepth = 0
	return func() {
		p.ternaryDepth = saved
	}
}

func New(l *lexer.Lexer) *Parser {
	p := &Parser{
		l:            l,
		errors:       []string{},
		SyntaxErrors: []SyntaxError{},
	}

	p.prefixParseFns = make(map[token.TokenType]prefixParseFn)
	p.registerPrefix(token.IDENT, p.parseIdentifier)
	p.registerPrefix(token.INT, p.parseIntegerLiteral)
	p.registerPrefix(token.FLOAT, p.parseFloatLiteral)
	p.registerPrefix(token.STRING, p.parseStringLiteral)
	p.registerPrefix(token.TRUE, p.parseBooleanLiteral)
	p.registerPrefix(token.FALSE, p.parseBooleanLiteral)
	p.registerPrefix(token.NULL, p.parseNullLiteral)
	p.registerPrefix(token.BANG, p.parsePrefixExpression)
	p.registerPrefix(token.MINUS, p.parsePrefixExpression)
	p.registerPrefix(token.LPAREN, p.parseGroupedExpression)
	p.registerPrefix(token.IF, p.parseIfExpression)
	p.registerPrefix(token.FUNCTION, p.parseFunctionLiteral)
	p.registerPrefix(token.LBRACKET, p.parseArrayLiteral)
	p.registerPrefix(token.LBRACE, p.parseHashLiteral)
	p.registerPrefix(token.MATCH, p.parseMatchExpression)
	p.registerPrefix(token.SPAWN, p.parseSpawnExpression)
	p.registerPrefix(token.ACTOR, p.parseActorExpression)
	p.registerPrefix(token.ASYNC, p.parseAsyncFunctionLiteral)
	p.registerPrefix(token.AWAIT, p.parseAwaitExpression)
	p.registerPrefix(token.SEND_RECV, p.parsePrefixExpression)
	p.registerPrefix(token.BIT_NOT, p.parsePrefixExpression)
	p.registerPrefix(token.YIELD, p.parseYieldExpression)
	p.registerPrefix(token.COMPTIME, p.parseComptimeExpression)
	p.registerPrefix(token.FORMAT_STRING, p.parseInterpolatedStringLiteral)
	p.registerPrefix(token.ELLIPSIS, p.parseSpreadExpression)

	p.infixParseFns = make(map[token.TokenType]infixParseFn)
	p.registerInfix(token.PIPE_OP, p.parsePipeExpression)
	p.registerInfix(token.QUESTION, p.parseTernaryExpression)
	p.registerInfix(token.COALESCE, p.parseNullCoalesceExpression)
	p.registerInfix(token.PLUS, p.parseInfixExpression)
	p.registerInfix(token.MINUS, p.parseInfixExpression)
	p.registerInfix(token.SLASH, p.parseInfixExpression)
	p.registerInfix(token.ASTERISK, p.parseInfixExpression)
	p.registerInfix(token.MODULO, p.parseInfixExpression)
	p.registerInfix(token.POWER, p.parseInfixExpression)
	p.registerInfix(token.BIT_AND, p.parseInfixExpression)
	p.registerInfix(token.BIT_OR, p.parseInfixExpression)
	p.registerInfix(token.BIT_XOR, p.parseInfixExpression)
	p.registerInfix(token.SHIFT_LEFT, p.parseInfixExpression)
	p.registerInfix(token.SHIFT_RIGHT, p.parseInfixExpression)
	p.registerInfix(token.EQ, p.parseInfixExpression)
	p.registerInfix(token.NOT_EQ, p.parseInfixExpression)
	p.registerInfix(token.LT, p.parseInfixExpression)
	p.registerInfix(token.GT, p.parseInfixExpression)
	p.registerInfix(token.LTE, p.parseInfixExpression)
	p.registerInfix(token.GTE, p.parseInfixExpression)
	p.registerInfix(token.AND, p.parseInfixExpression)
	p.registerInfix(token.OR, p.parseInfixExpression)
	p.registerInfix(token.SEND_RECV, p.parseInfixExpression)
	p.registerInfix(token.LPAREN, p.parseCallExpression)
	p.registerInfix(token.LBRACKET, p.parseIndexExpression)
	p.registerInfix(token.DOT, p.parseDotExpression)
	p.registerInfix(token.QUESTION_DOT, p.parseOptionalChainExpression)

	p.nextToken()
	p.nextToken()

	return p
}

func (p *Parser) Errors() []string {
	return p.errors
}

func (p *Parser) nextToken() {
	p.curToken = p.peekToken
	p.peekToken = p.l.NextToken()
}

func (p *Parser) curTokenIs(t token.TokenType) bool {
	return p.curToken.Type == t
}

func (p *Parser) peekTokenIs(t token.TokenType) bool {
	return p.peekToken.Type == t
}

func (p *Parser) expectPeek(t token.TokenType) bool {
	if p.peekTokenIs(t) {
		p.nextToken()
		return true
	}
	p.peekError(t)
	return false
}

func (p *Parser) addSyntaxError(line, col int, errMsg, syntaxMsg string) {
	p.errors = append(p.errors, errMsg)
	p.SyntaxErrors = append(p.SyntaxErrors, SyntaxError{
		Line:    line,
		Col:     col,
		Message: syntaxMsg,
	})
}

func (p *Parser) peekError(t token.TokenType) {
	msg := fmt.Sprintf("line %d, col %d: expected next token to be %s, got %s instead",
		p.peekToken.Line, p.peekToken.Col, t, p.peekToken.Type)
	p.addSyntaxError(
		p.peekToken.Line,
		p.peekToken.Col,
		msg,
		fmt.Sprintf("expected '%s', but found '%s'", t, p.peekToken.Literal),
	)
}

func (p *Parser) registerPrefix(tokenType token.TokenType, fn prefixParseFn) {
	p.prefixParseFns[tokenType] = fn
}

func (p *Parser) registerInfix(tokenType token.TokenType, fn infixParseFn) {
	p.infixParseFns[tokenType] = fn
}

func (p *Parser) ParseProgram() *ast.Program {
	program := &ast.Program{}
	program.Statements = []ast.Statement{}

	for !p.curTokenIs(token.EOF) {
		stmt := p.parseStatement()
		if stmt != nil {
			program.Statements = append(program.Statements, stmt)
		}
		p.nextToken()
	}

	return program
}

func (p *Parser) parseDotExpression(left ast.Expression) ast.Expression {
	dotToken := p.curToken
	if !p.peekTokenIs(token.IDENT) && !token.IsKeyword(p.peekToken.Type) {
		p.peekError(token.IDENT)
		return nil
	}
	p.nextToken()
	field := &ast.Identifier{Token: p.curToken, Value: p.curToken.Literal}
	return &ast.DotExpression{Token: dotToken, Left: left, Field: field}
}

func (p *Parser) parseMatchExpression() ast.Expression {
	expression := &ast.MatchExpression{Token: p.curToken}

	p.nextToken()
	expression.Subject = p.parseExpression(LOWEST)
	if expression.Subject == nil {
		return nil
	}

	if !p.expectPeek(token.LBRACE) {
		return nil
	}

	p.nextToken()

	hasDefault := false

	for !p.curTokenIs(token.RBRACE) && !p.curTokenIs(token.EOF) {
		clause := &ast.MatchClause{Values: []ast.Expression{}}

		if p.curTokenIs(token.DEFAULT) {
			if hasDefault {
				errMsg := fmt.Sprintf("multiple default clauses in match expression at line %d, col %d", p.curToken.Line, p.curToken.Col)
				p.addSyntaxError(p.curToken.Line, p.curToken.Col, errMsg, "multiple default clauses in match expression")
			}
			hasDefault = true
			if !p.expectPeek(token.ARROW) {
				return nil
			}
			if !p.expectPeek(token.LBRACE) {
				return nil
			}
			clause.Body = p.parseBlockStatement()
			expression.Clauses = append(expression.Clauses, clause)
			p.nextToken()
			continue
		}

		if p.curTokenIs(token.CASE) {
			p.nextToken()
		}

		val := p.parseExpression(LOWEST)
		if val == nil {
			return nil
		}
		clause.Values = append(clause.Values, val)

		for p.peekTokenIs(token.COMMA) {
			p.nextToken()
			if p.peekTokenIs(token.ARROW) {
				errMsg := fmt.Sprintf("trailing comma without expression in match clause at line %d, col %d", p.curToken.Line, p.curToken.Col)
				p.addSyntaxError(p.curToken.Line, p.curToken.Col, errMsg, "trailing comma without expression in match clause")
				break
			}
			p.nextToken()
			nextVal := p.parseExpression(LOWEST)
			if nextVal == nil {
				return nil
			}
			clause.Values = append(clause.Values, nextVal)
		}

		if p.peekTokenIs(token.IF) {
			p.nextToken() // curToken is now 'if'
			p.nextToken() // move to guard expression
			clause.Guard = p.parseExpression(LOWEST)
			if clause.Guard == nil {
				return nil
			}
		}

		if !p.expectPeek(token.ARROW) {
			return nil
		}

		if !p.expectPeek(token.LBRACE) {
			return nil
		}

		clause.Body = p.parseBlockStatement()
		expression.Clauses = append(expression.Clauses, clause)
		p.nextToken()
	}

	if !p.curTokenIs(token.RBRACE) {
		errMsg := fmt.Sprintf("unclosed match expression starting at line %d, col %d: expected '}'", expression.Token.Line, expression.Token.Col)
		p.addSyntaxError(p.curToken.Line, p.curToken.Col, errMsg, "unclosed match expression: expected '}'")
	}

	return expression
}

func (p *Parser) parseSpawnExpression() ast.Expression {
	expr := &ast.SpawnExpression{Token: p.curToken}
	p.nextToken()
	expr.Call = p.parseExpression(PREFIX)
	if expr.Call == nil {
		return nil
	}
	return expr
}

func (p *Parser) parseActorExpression() ast.Expression {
	expr := &ast.ActorExpression{Token: p.curToken}
	if p.peekTokenIs(token.LPAREN) {
		defer p.enterBracketScope()()
		p.nextToken() // curToken is now LPAREN
		p.nextToken() // curToken is start of handler
		expr.Handler = p.parseExpression(LOWEST)
		if expr.Handler == nil {
			return nil
		}
		if p.peekTokenIs(token.COMMA) {
			p.nextToken() // curToken is COMMA
			p.nextToken() // curToken is start of initial state
			expr.InitialState = p.parseExpression(LOWEST)
			if expr.InitialState == nil {
				return nil
			}
		}
		if p.peekTokenIs(token.COMMA) {
			p.nextToken() // curToken is COMMA
			p.nextToken() // curToken is start of name
			expr.Name = p.parseExpression(LOWEST)
			if expr.Name == nil {
				return nil
			}
		}
		if !p.expectPeek(token.RPAREN) {
			return nil
		}
		return expr
	}
	p.nextToken()
	expr.Handler = p.parseExpression(PREFIX)
	if expr.Handler == nil {
		return nil
	}
	return expr
}

func (p *Parser) parseExpression(precedence int) ast.Expression {
	prefix := p.prefixParseFns[p.curToken.Type]
	if prefix == nil {
		p.noPrefixParseFnError(p.curToken.Type)
		return nil
	}
	leftExp := prefix()
	if leftExp == nil {
		return nil
	}

	for !p.peekTokenIs(token.SEMICOLON) && precedence < p.peekPrecedence() {
		if p.curTokenIs(token.RBRACE) && p.peekToken.Line > p.curToken.Line &&
			(p.peekTokenIs(token.LBRACKET) || p.peekTokenIs(token.LPAREN)) {
			break
		}
		infix := p.infixParseFns[p.peekToken.Type]
		if infix == nil {
			return leftExp
		}

		p.nextToken()
		leftExp = infix(leftExp)
		if leftExp == nil {
			return nil
		}
	}

	return leftExp
}

func (p *Parser) noPrefixParseFnError(t token.TokenType) {
	msg := fmt.Sprintf("line %d, col %d: no prefix parse function for %s found",
		p.curToken.Line, p.curToken.Col, t)
	p.errors = append(p.errors, msg)
	p.SyntaxErrors = append(p.SyntaxErrors, SyntaxError{
		Line:    p.curToken.Line,
		Col:     p.curToken.Col,
		Message: fmt.Sprintf("unexpected token '%s'", p.curToken.Literal),
	})
}

func (p *Parser) peekPrecedence() int {
	if p.peekToken.Type == token.QUESTION {
		if p.isTernaryQuestionAhead() {
			return CONDITIONAL
		}
		return INDEX
	}
	if prec, ok := precedences[p.peekToken.Type]; ok {
		return prec
	}
	return LOWEST
}

func (p *Parser) curPrecedence() int {
	if p, ok := precedences[p.curToken.Type]; ok {
		return p
	}
	return LOWEST
}

func (p *Parser) parseIdentifier() ast.Expression {
	return &ast.Identifier{Token: p.curToken, Value: p.curToken.Literal}
}

func (p *Parser) parseIntegerLiteral() ast.Expression {
	lit := &ast.IntegerLiteral{Token: p.curToken}
	val, err := strconv.ParseInt(p.curToken.Literal, 0, 64)
	if err == nil {
		lit.Value = val
		return lit
	}

	// Promote large integers to arbitrary-precision BigInt automatically
	if bi, ok := new(big.Int).SetString(p.curToken.Literal, 0); ok {
		lit.BigValue = bi
		return lit
	}

	msg := fmt.Sprintf("could not parse %q as integer", p.curToken.Literal)
	p.errors = append(p.errors, msg)
	p.SyntaxErrors = append(p.SyntaxErrors, SyntaxError{
		Line:    p.curToken.Line,
		Col:     p.curToken.Col,
		Message: msg,
	})
	return nil
}

func (p *Parser) parseFloatLiteral() ast.Expression {
	lit := &ast.FloatLiteral{Token: p.curToken}
	val, err := strconv.ParseFloat(p.curToken.Literal, 64)
	if err != nil {
		msg := fmt.Sprintf("could not parse %q as float", p.curToken.Literal)
		p.errors = append(p.errors, msg)
		p.SyntaxErrors = append(p.SyntaxErrors, SyntaxError{
			Line:    p.curToken.Line,
			Col:     p.curToken.Col,
			Message: msg,
		})
		return nil
	}
	lit.Value = val
	return lit
}

func (p *Parser) parseStringLiteral() ast.Expression {
	return &ast.StringLiteral{Token: p.curToken, Value: p.curToken.Literal}
}

func (p *Parser) parseBooleanLiteral() ast.Expression {
	return &ast.BooleanLiteral{Token: p.curToken, Value: p.curTokenIs(token.TRUE)}
}

func (p *Parser) parseNullLiteral() ast.Expression {
	return &ast.NullLiteral{Token: p.curToken}
}

func (p *Parser) parsePrefixExpression() ast.Expression {
	expression := &ast.PrefixExpression{
		Token:    p.curToken,
		Operator: p.curToken.Literal,
	}
	p.nextToken()
	expression.Right = p.parseExpression(PREFIX)
	if expression.Right == nil {
		return nil
	}
	return expression
}

func (p *Parser) parseInfixExpression(left ast.Expression) ast.Expression {
	if left == nil {
		return nil
	}
	expression := &ast.InfixExpression{
		Token:    p.curToken,
		Operator: p.curToken.Literal,
		Left:     left,
	}
	precedence := p.curPrecedence()
	if p.curToken.Type == token.POWER {
		precedence--
	}
	p.nextToken()
	expression.Right = p.parseExpression(precedence)
	if expression.Right == nil {
		return nil
	}
	return expression
}

func (p *Parser) parseGroupedExpression() ast.Expression {
	defer p.enterBracketScope()()
	lparenToken := p.curToken
	if p.peekTokenIs(token.RPAREN) {
		p.nextToken() // consume ')'
		return &ast.TupleLiteral{Token: lparenToken, Elements: []ast.Expression{}}
	}

	p.nextToken()
	exp := p.parseExpression(LOWEST)
	if exp == nil {
		return nil
	}

	if p.peekTokenIs(token.COMMA) {
		elements := []ast.Expression{exp}
		for p.peekTokenIs(token.COMMA) {
			p.nextToken() // curToken is now COMMA
			if p.peekTokenIs(token.RPAREN) {
				// Trailing comma like (a,)
				break
			}
			p.nextToken() // start of next expression
			nextEl := p.parseExpression(LOWEST)
			if nextEl == nil {
				return nil
			}
			elements = append(elements, nextEl)
		}
		if !p.expectPeek(token.RPAREN) {
			return nil
		}
		return &ast.TupleLiteral{Token: lparenToken, Elements: elements}
	}

	if !p.expectPeek(token.RPAREN) {
		return nil
	}
	return exp
}

func (p *Parser) parseIfExpression() ast.Expression {
	expression := &ast.IfExpression{Token: p.curToken}

	p.nextToken()
	expression.Condition = p.parseExpression(LOWEST)
	if expression.Condition == nil {
		return nil
	}

	if !p.expectPeek(token.LBRACE) {
		return nil
	}

	expression.Consequence = p.parseBlockStatement()

	if p.peekTokenIs(token.ELSE) {
		p.nextToken()
		if p.peekTokenIs(token.IF) {
			p.nextToken()
			elseIfToken := p.curToken
			elseIf := p.parseIfExpression()
			if elseIf == nil {
				return nil
			}
			stmt := &ast.ExpressionStatement{Token: elseIfToken, Expression: elseIf}
			expression.Alternative = &ast.BlockStatement{
				Token:      elseIfToken,
				Statements: []ast.Statement{stmt},
			}
		} else {
			if !p.expectPeek(token.LBRACE) {
				return nil
			}
			expression.Alternative = p.parseBlockStatement()
		}
	}

	return expression
}

func (p *Parser) parseBlockStatement() *ast.BlockStatement {
	defer p.enterBracketScope()()
	block := &ast.BlockStatement{Token: p.curToken}
	block.Statements = []ast.Statement{}

	p.nextToken()

	for !p.curTokenIs(token.RBRACE) && !p.curTokenIs(token.EOF) {
		stmt := p.parseStatement()
		if stmt != nil {
			block.Statements = append(block.Statements, stmt)
		}
		p.nextToken()
	}

	if !p.curTokenIs(token.RBRACE) {
		errMsg := fmt.Sprintf("unclosed block starting at line %d, col %d: expected '}'", block.Token.Line, block.Token.Col)
		p.addSyntaxError(p.curToken.Line, p.curToken.Col, errMsg, "unclosed block: expected '}'")
	}

	return block
}

func (p *Parser) parseFunctionLiteral() ast.Expression {
	lit := &ast.FunctionLiteral{Token: p.curToken}

	if p.peekTokenIs(token.IDENT) {
		p.nextToken()
		lit.Name = p.curToken.Literal
	}

	if !p.expectPeek(token.LPAREN) {
		return nil
	}

	params, defaults, destructStmts, ok := p.parseFunctionParameters()
	if !ok {
		return nil
	}
	lit.Parameters = params
	lit.Defaults = defaults

	if !p.expectPeek(token.LBRACE) {
		return nil
	}

	lit.Body = p.parseBlockStatement()
	if lit.Body != nil {
		var defaultStmts []ast.Statement
		if len(defaults) > 0 {
			for _, param := range lit.Parameters {
				if defVal, ok := defaults[param.Value]; ok {
					defaultStmt := &ast.ExpressionStatement{
						Token: token.Token{Type: token.IF, Literal: "if", Line: param.Token.Line, Col: param.Token.Col},
						Expression: &ast.IfExpression{
							Token: token.Token{Type: token.IF, Literal: "if", Line: param.Token.Line, Col: param.Token.Col},
							Condition: &ast.InfixExpression{
								Token:    token.Token{Type: token.EQ, Literal: "=="},
								Left:     param,
								Operator: "==",
								Right:    &ast.NullLiteral{Token: token.Token{Type: token.NULL, Literal: "null"}},
							},
							Consequence: &ast.BlockStatement{
								Statements: []ast.Statement{
									&ast.ReassignStatement{
										Token:    token.Token{Type: token.ASSIGN, Literal: "="},
										Name:     param,
										Operator: "=",
										Value:    defVal,
									},
								},
							},
						},
					}
					defaultStmts = append(defaultStmts, defaultStmt)
				}
			}
		}

		allPrepends := append(defaultStmts, destructStmts...)
		if len(allPrepends) > 0 {
			lit.Body.Statements = append(allPrepends, lit.Body.Statements...)
		}
	}

	return lit
}

func (p *Parser) parseArrayPattern() *ast.ArrayPattern {
	pattern := &ast.ArrayPattern{Token: p.curToken, Elements: []ast.Expression{}}

	if p.peekTokenIs(token.RBRACKET) {
		p.nextToken()
		return pattern
	}

	for !p.curTokenIs(token.RBRACKET) && !p.curTokenIs(token.EOF) {
		p.nextToken()
		if p.curTokenIs(token.ELLIPSIS) {
			ellipsisTok := p.curToken
			if !p.expectPeek(token.IDENT) {
				return nil
			}
			target := &ast.Identifier{Token: p.curToken, Value: p.curToken.Literal}
			pattern.Elements = append(pattern.Elements, &ast.RestPattern{Token: ellipsisTok, Target: target})
		} else if p.curTokenIs(token.IDENT) {
			ident := &ast.Identifier{Token: p.curToken, Value: p.curToken.Literal}
			pattern.Elements = append(pattern.Elements, ident)
		} else if p.curTokenIs(token.RBRACKET) {
			break
		} else {
			errMsg := fmt.Sprintf("line %d, col %d: invalid token '%s' in array destructuring pattern", p.curToken.Line, p.curToken.Col, p.curToken.Literal)
			p.addSyntaxError(p.curToken.Line, p.curToken.Col, errMsg, fmt.Sprintf("unexpected token '%s' in array destructuring pattern", p.curToken.Literal))
			return nil
		}

		if p.peekTokenIs(token.COMMA) {
			p.nextToken()
		} else if p.peekTokenIs(token.RBRACKET) {
			p.nextToken()
			break
		} else {
			p.peekError(token.RBRACKET)
			return nil
		}
	}

	if !p.curTokenIs(token.RBRACKET) {
		errMsg := fmt.Sprintf("line %d, col %d: unclosed array destructuring pattern", pattern.Token.Line, pattern.Token.Col)
		p.addSyntaxError(p.curToken.Line, p.curToken.Col, errMsg, "unclosed array destructuring pattern: expected ']'")
		return nil
	}

	return pattern
}

func (p *Parser) parseTuplePattern() *ast.TuplePattern {
	pattern := &ast.TuplePattern{Token: p.curToken, Elements: []ast.Expression{}}

	if p.peekTokenIs(token.RPAREN) {
		p.nextToken()
		return pattern
	}

	for !p.curTokenIs(token.RPAREN) && !p.curTokenIs(token.EOF) {
		p.nextToken()
		if p.curTokenIs(token.ELLIPSIS) {
			ellipsisTok := p.curToken
			if !p.expectPeek(token.IDENT) {
				return nil
			}
			target := &ast.Identifier{Token: p.curToken, Value: p.curToken.Literal}
			pattern.Elements = append(pattern.Elements, &ast.RestPattern{Token: ellipsisTok, Target: target})
		} else if p.curTokenIs(token.IDENT) {
			ident := &ast.Identifier{Token: p.curToken, Value: p.curToken.Literal}
			pattern.Elements = append(pattern.Elements, ident)
		} else if p.curTokenIs(token.RPAREN) {
			break
		} else {
			errMsg := fmt.Sprintf("line %d, col %d: invalid token '%s' in tuple destructuring pattern", p.curToken.Line, p.curToken.Col, p.curToken.Literal)
			p.addSyntaxError(p.curToken.Line, p.curToken.Col, errMsg, fmt.Sprintf("unexpected token '%s' in tuple destructuring pattern", p.curToken.Literal))
			return nil
		}

		if p.peekTokenIs(token.COMMA) {
			p.nextToken()
		} else if p.peekTokenIs(token.RPAREN) {
			p.nextToken()
			break
		} else {
			p.peekError(token.RPAREN)
			return nil
		}
	}

	if !p.curTokenIs(token.RPAREN) {
		errMsg := fmt.Sprintf("line %d, col %d: unclosed tuple destructuring pattern", pattern.Token.Line, pattern.Token.Col)
		p.addSyntaxError(p.curToken.Line, p.curToken.Col, errMsg, "unclosed tuple destructuring pattern: expected ')'")
		return nil
	}

	return pattern
}

func (p *Parser) parseAwaitExpression() ast.Expression {
	expr := &ast.AwaitExpression{Token: p.curToken}
	p.nextToken()
	expr.Value = p.parseExpression(PREFIX)
	if expr.Value == nil {
		return nil
	}
	return expr
}

func (p *Parser) parseComptimeExpression() ast.Expression {
	expr := &ast.ComptimeExpression{Token: p.curToken}

	if p.peekTokenIs(token.LBRACE) {
		p.nextToken()
		expr.Body = p.parseBlockStatement()
		return expr
	}

	p.nextToken()
	expr.Value = p.parseExpression(PREFIX)
	if expr.Value == nil {
		return nil
	}
	return expr
}

func (p *Parser) parseHashPattern() *ast.HashPattern {
	pattern := &ast.HashPattern{Token: p.curToken, Keys: []*ast.Identifier{}}

	if p.peekTokenIs(token.RBRACE) {
		p.nextToken()
		return pattern
	}

	for !p.curTokenIs(token.RBRACE) && !p.curTokenIs(token.EOF) {
		p.nextToken()
		if p.curTokenIs(token.IDENT) {
			ident := &ast.Identifier{Token: p.curToken, Value: p.curToken.Literal}
			pattern.Keys = append(pattern.Keys, ident)
		} else if p.curTokenIs(token.RBRACE) {
			break
		} else {
			errMsg := fmt.Sprintf("line %d, col %d: invalid token '%s' in hash destructuring pattern", p.curToken.Line, p.curToken.Col, p.curToken.Literal)
			p.addSyntaxError(p.curToken.Line, p.curToken.Col, errMsg, fmt.Sprintf("unexpected token '%s' in hash destructuring pattern", p.curToken.Literal))
			return nil
		}

		if p.peekTokenIs(token.COMMA) {
			p.nextToken()
		} else if p.peekTokenIs(token.RBRACE) {
			p.nextToken()
			break
		} else {
			p.peekError(token.RBRACE)
			return nil
		}
	}

	if !p.curTokenIs(token.RBRACE) {
		errMsg := fmt.Sprintf("line %d, col %d: unclosed hash destructuring pattern", pattern.Token.Line, pattern.Token.Col)
		p.addSyntaxError(p.curToken.Line, p.curToken.Col, errMsg, "unclosed hash destructuring pattern: expected '}'")
		return nil
	}

	return pattern
}

func (p *Parser) parseAsyncFunctionLiteral() ast.Expression {
	asyncToken := p.curToken
	if !p.expectPeek(token.FUNCTION) {
		return nil
	}
	lit := p.parseFunctionLiteral()
	if fnLit, ok := lit.(*ast.FunctionLiteral); ok {
		fnLit.IsAsync = true
		fnLit.Token = asyncToken
		return fnLit
	}
	return lit
}

func (p *Parser) parseFunctionParameters() ([]*ast.Identifier, map[string]ast.Expression, []ast.Statement, bool) {
	defer p.enterBracketScope()()
	identifiers := []*ast.Identifier{}
	defaults := make(map[string]ast.Expression)
	destructStmts := []ast.Statement{}
	seen := make(map[string]bool)

	if p.peekTokenIs(token.RPAREN) {
		p.nextToken()
		return identifiers, defaults, destructStmts, true
	}

	parseOneParam := func() bool {
		if p.peekTokenIs(token.LBRACE) {
			p.nextToken()
			pattern := p.parseHashPattern()
			if pattern == nil {
				return false
			}
			p.destructCounter++
			synthName := fmt.Sprintf("__param_destruct_%d", p.destructCounter)
			ident := &ast.Identifier{Token: token.Token{Type: token.IDENT, Literal: synthName}, Value: synthName}
			identifiers = append(identifiers, ident)
			destructStmts = append(destructStmts, &ast.LetStatement{
				Token:   token.Token{Type: token.LET, Literal: "let"},
				Pattern: pattern,
				Value:   ident,
			})
			return true
		} else if p.peekTokenIs(token.LBRACKET) {
			p.nextToken()
			pattern := p.parseArrayPattern()
			if pattern == nil {
				return false
			}
			p.destructCounter++
			synthName := fmt.Sprintf("__param_destruct_%d", p.destructCounter)
			ident := &ast.Identifier{Token: token.Token{Type: token.IDENT, Literal: synthName}, Value: synthName}
			identifiers = append(identifiers, ident)
			destructStmts = append(destructStmts, &ast.LetStatement{
				Token:   token.Token{Type: token.LET, Literal: "let"},
				Pattern: pattern,
				Value:   ident,
			})
			return true
		} else if p.peekTokenIs(token.IDENT) || p.peekTokenIs(token.YIELD) {
			p.nextToken()
			ident := &ast.Identifier{Token: p.curToken, Value: p.curToken.Literal}
			if seen[ident.Value] {
				errMsg := fmt.Sprintf("duplicate parameter '%s' in function definition at line %d, col %d", ident.Value, p.curToken.Line, p.curToken.Col)
				p.addSyntaxError(p.curToken.Line, p.curToken.Col, errMsg, fmt.Sprintf("duplicate parameter '%s' in function definition", ident.Value))
			}
			seen[ident.Value] = true
			identifiers = append(identifiers, ident)

			if p.peekTokenIs(token.ASSIGN) {
				p.nextToken() // consume '='
				p.nextToken() // move to default expr
				defaultVal := p.parseExpression(LOWEST)
				if defaultVal == nil {
					return false
				}
				defaults[ident.Value] = defaultVal
			}
			return true
		} else {
			p.peekError(token.IDENT)
			return false
		}
	}

	if !parseOneParam() {
		return nil, nil, nil, false
	}

	for p.peekTokenIs(token.COMMA) {
		p.nextToken() // consume ','
		if p.peekTokenIs(token.RPAREN) {
			errMsg := fmt.Sprintf("line %d, col %d: trailing comma in function parameter list", p.curToken.Line, p.curToken.Col)
			p.addSyntaxError(p.curToken.Line, p.curToken.Col, errMsg, "unexpected trailing comma in function parameter list")
			return nil, nil, nil, false
		}
		if !parseOneParam() {
			return nil, nil, nil, false
		}
	}

	if !p.expectPeek(token.RPAREN) {
		return nil, nil, nil, false
	}

	return identifiers, defaults, destructStmts, true
}

func (p *Parser) parseSpreadExpression() ast.Expression {
	expr := &ast.SpreadExpression{Token: p.curToken}
	p.nextToken()
	expr.Value = p.parseExpression(PREFIX)
	if expr.Value == nil {
		return nil
	}
	return expr
}

func (p *Parser) parseCallExpression(function ast.Expression) ast.Expression {
	if function == nil {
		return nil
	}
	exp := &ast.CallExpression{Token: p.curToken, Function: function}
	args := p.parseExpressionList(token.RPAREN)
	if args == nil {
		return nil
	}
	exp.Arguments = args
	return exp
}

func (p *Parser) parseExpressionList(end token.TokenType) []ast.Expression {
	defer p.enterBracketScope()()
	list := []ast.Expression{}

	if p.peekTokenIs(end) {
		p.nextToken()
		return list
	}

	p.nextToken()
	first := p.parseExpression(LOWEST)
	if first == nil {
		return nil
	}
	list = append(list, first)

	for p.peekTokenIs(token.COMMA) {
		p.nextToken() // consume ','
		if p.peekTokenIs(end) {
			errMsg := fmt.Sprintf("line %d, col %d: trailing comma before %s", p.curToken.Line, p.curToken.Col, end)
			p.addSyntaxError(p.curToken.Line, p.curToken.Col, errMsg, fmt.Sprintf("unexpected trailing comma before '%s'", end))
			return nil
		}
		p.nextToken()
		el := p.parseExpression(LOWEST)
		if el == nil {
			return nil
		}
		list = append(list, el)
	}

	if !p.expectPeek(end) {
		return nil
	}

	return list
}

func (p *Parser) parseArrayLiteral() ast.Expression {
	array := &ast.ArrayLiteral{Token: p.curToken}
	elems := p.parseExpressionList(token.RBRACKET)
	if elems == nil {
		return nil
	}
	array.Elements = elems
	return array
}

func (p *Parser) parseHashLiteral() ast.Expression {
	defer p.enterBracketScope()()
	hash := &ast.HashLiteral{Token: p.curToken}
	hash.Pairs = make(map[ast.Expression]ast.Expression)
	hash.Entries = []ast.HashEntry{}

	for !p.peekTokenIs(token.RBRACE) && !p.peekTokenIs(token.EOF) {
		p.nextToken()

		if p.curTokenIs(token.ELLIPSIS) {
			spreadExpr := p.parseSpreadExpression()
			if spreadExpr == nil {
				return nil
			}
			hash.Entries = append(hash.Entries, ast.HashEntry{Key: spreadExpr, Value: nil})
			hash.Pairs[spreadExpr] = nil
		} else {
			key := p.parseExpression(LOWEST)
			if key == nil {
				return nil
			}

			if !p.expectPeek(token.COLON) {
				return nil
			}

			p.nextToken()
			val := p.parseExpression(LOWEST)
			if val == nil {
				return nil
			}

			hash.Entries = append(hash.Entries, ast.HashEntry{Key: key, Value: val})
			hash.Pairs[key] = val
		}

		if !p.peekTokenIs(token.RBRACE) && !p.expectPeek(token.COMMA) {
			return nil
		}
	}

	if !p.expectPeek(token.RBRACE) {
		return nil
	}

	return hash
}

func (p *Parser) parseIndexExpression(left ast.Expression) ast.Expression {
	if left == nil {
		return nil
	}
	defer p.enterBracketScope()()
	tok := p.curToken // '['
	p.nextToken()

	// Case 1: Start is omitted, starts with ':' (e.g. [:], [::], [::step], [:end], [:end:step])
	if p.curTokenIs(token.COLON) {
		sliceExp := &ast.SliceExpression{Token: tok, Left: left, Start: nil}
		p.nextToken() // consume first ':'

		// Check if second ':' comes immediately: [::] or [::step]
		if p.curTokenIs(token.COLON) {
			p.nextToken() // consume second ':'
			if !p.curTokenIs(token.RBRACKET) {
				sliceExp.Step = p.parseExpression(LOWEST)
				if sliceExp.Step == nil || !p.expectPeek(token.RBRACKET) {
					return nil
				}
			}
			return sliceExp
		}

		if p.curTokenIs(token.RBRACKET) {
			return sliceExp
		}

		sliceExp.End = p.parseExpression(LOWEST)
		if sliceExp.End == nil {
			return nil
		}
		if p.peekTokenIs(token.COLON) {
			p.nextToken() // curToken is now ':'
			p.nextToken() // consume second ':'
			if !p.curTokenIs(token.RBRACKET) {
				sliceExp.Step = p.parseExpression(LOWEST)
				if sliceExp.Step == nil || !p.expectPeek(token.RBRACKET) {
					return nil
				}
			}
			return sliceExp
		}

		if !p.expectPeek(token.RBRACKET) {
			return nil
		}
		return sliceExp
	}

	startOrIndex := p.parseExpression(LOWEST)
	if startOrIndex == nil {
		return nil
	}

	// Case 2: Start is provided (or it's an IndexExpression)
	if p.peekTokenIs(token.COLON) {
		p.nextToken() // curToken is now ':'
		sliceExp := &ast.SliceExpression{Token: tok, Left: left, Start: startOrIndex}
		p.nextToken() // consume first ':'

		// Check if second ':' comes immediately: [start::] or [start::step]
		if p.curTokenIs(token.COLON) {
			p.nextToken() // consume second ':'
			if !p.curTokenIs(token.RBRACKET) {
				sliceExp.Step = p.parseExpression(LOWEST)
				if sliceExp.Step == nil || !p.expectPeek(token.RBRACKET) {
					return nil
				}
			}
			return sliceExp
		}

		if p.curTokenIs(token.RBRACKET) {
			return sliceExp
		}

		sliceExp.End = p.parseExpression(LOWEST)
		if sliceExp.End == nil {
			return nil
		}
		if p.peekTokenIs(token.COLON) {
			p.nextToken() // curToken is now ':'
			p.nextToken() // consume second ':'
			if !p.curTokenIs(token.RBRACKET) {
				sliceExp.Step = p.parseExpression(LOWEST)
				if sliceExp.Step == nil || !p.expectPeek(token.RBRACKET) {
					return nil
				}
			}
			return sliceExp
		}

		if !p.expectPeek(token.RBRACKET) {
			return nil
		}
		return sliceExp
	}

	exp := &ast.IndexExpression{Token: tok, Left: left, Index: startOrIndex}
	if !p.expectPeek(token.RBRACKET) {
		return nil
	}

	return exp
}

func (p *Parser) parsePipeExpression(left ast.Expression) ast.Expression {
	if left == nil {
		return nil
	}
	exp := &ast.PipeExpression{
		Token: p.curToken,
		Left:  left,
	}
	precedence := p.curPrecedence()
	p.nextToken()
	exp.Right = p.parseExpression(precedence)
	if exp.Right == nil {
		return nil
	}
	return exp
}

func (p *Parser) parseYieldExpression() ast.Expression {
	exp := &ast.YieldExpression{Token: p.curToken}
	if p.peekTokenIs(token.SEMICOLON) || p.peekTokenIs(token.RBRACE) || p.peekTokenIs(token.COMMA) {
		return exp
	}
	p.nextToken()
	exp.Value = p.parseExpression(LOWEST)
	if exp.Value == nil {
		return nil
	}
	return exp
}

func isStatementBoundaryKeyword(t token.TokenType) bool {
	switch t {
	case token.LET, token.CONST, token.RETURN, token.WHILE, token.FOR,
		token.IMPORT, token.STRUCT, token.ENUM, token.BREAK, token.CONTINUE,
		token.TRY, token.CATCH, token.FINALLY, token.THROW, token.DEFER,
		token.CASE, token.DEFAULT, token.ELSE:
		return true
	}
	return false
}

func isAmbiguousTernaryStarter(t token.TokenType) bool {
	switch t {
	case token.MINUS, token.SEND_RECV, token.LPAREN, token.LBRACKET:
		return true
	}
	return false
}

func (p *Parser) scanMatchingColonAhead(firstTok token.Token, l lexer.Lexer) bool {
	if p.prefixParseFns[firstTok.Type] == nil {
		return false
	}

	isSelfAmbiguous := isAmbiguousTernaryStarter(firstTok.Type)
	depth := 0
	neededColons := 1 + p.ternaryDepth
	tok := firstTok
	hasBuffered := false
	var buffered token.Token

	advance := func() token.Token {
		if hasBuffered {
			hasBuffered = false
			return buffered
		}
		return l.NextToken()
	}
	peekNext := func() token.Token {
		if !hasBuffered {
			buffered = l.NextToken()
			hasBuffered = true
		}
		return buffered
	}

	for {
		if tok.Type == token.EOF || tok.Type == token.SEMICOLON {
			return false
		}
		if tok.Type == token.LPAREN || tok.Type == token.LBRACKET || tok.Type == token.LBRACE {
			depth++
		} else if tok.Type == token.RPAREN || tok.Type == token.RBRACKET || tok.Type == token.RBRACE {
			if depth == 0 {
				return false
			}
			depth--
		} else if depth == 0 {
			if tok.Type == token.COMMA || isStatementBoundaryKeyword(tok.Type) {
				return false
			} else if tok.Type == token.QUESTION {
				nextTok := peekNext()
				if p.prefixParseFns[nextTok.Type] != nil {
					if isSelfAmbiguous || !isAmbiguousTernaryStarter(nextTok.Type) {
						neededColons++
					}
				}
			} else if tok.Type == token.COLON {
				neededColons--
				if neededColons == 0 {
					return true
				}
			}
		}
		tok = advance()
	}
}

func (p *Parser) isTernaryQuestionAhead() bool {
	l := *p.l
	firstTok := l.NextToken()
	return p.scanMatchingColonAhead(firstTok, l)
}

func (p *Parser) hasMatchingColonAhead() bool {
	l := *p.l
	return p.scanMatchingColonAhead(p.peekToken, l)
}

func (p *Parser) parseTernaryExpression(condition ast.Expression) ast.Expression {
	if condition == nil {
		return nil
	}
	if p.peekTokenIs(token.SEMICOLON) || p.peekTokenIs(token.RPAREN) || p.peekTokenIs(token.RBRACKET) ||
		p.peekTokenIs(token.RBRACE) || p.peekTokenIs(token.COMMA) || p.peekTokenIs(token.COLON) ||
		!p.hasMatchingColonAhead() {
		return &ast.TryExpression{
			Token: p.curToken,
			Value: condition,
		}
	}

	exp := &ast.TernaryExpression{
		Token:     p.curToken,
		Condition: condition,
	}
	p.nextToken() // consume '?'
	p.ternaryDepth++
	exp.Consequence = p.parseExpression(LOWEST)
	p.ternaryDepth--
	if exp.Consequence == nil {
		return nil
	}
	if !p.expectPeek(token.COLON) {
		return nil
	}
	p.nextToken()                                       // consume ':'
	exp.Alternative = p.parseExpression(CONDITIONAL - 1) // right-associative
	if exp.Alternative == nil {
		return nil
	}
	return exp
}

func (p *Parser) parseNullCoalesceExpression(left ast.Expression) ast.Expression {
	if left == nil {
		return nil
	}
	exp := &ast.NullCoalesceExpression{
		Token: p.curToken,
		Left:  left,
	}
	precedence := p.curPrecedence()
	p.nextToken() // consume '??'
	exp.Right = p.parseExpression(precedence)
	if exp.Right == nil {
		return nil
	}
	return exp
}

func (p *Parser) parseOptionalChainExpression(left ast.Expression) ast.Expression {
	if left == nil {
		return nil
	}
	dotToken := p.curToken // '?.'
	if p.peekTokenIs(token.IDENT) || token.IsKeyword(p.peekToken.Type) {
		p.nextToken()
		field := &ast.Identifier{Token: p.curToken, Value: p.curToken.Literal}
		return &ast.OptionalDotExpression{Token: dotToken, Left: left, Field: field}
	} else if p.peekTokenIs(token.LBRACKET) {
		defer p.enterBracketScope()()
		p.nextToken() // curToken is now '['
		p.nextToken() // start of index
		idx := p.parseExpression(LOWEST)
		if idx == nil || !p.expectPeek(token.RBRACKET) {
			return nil
		}
		return &ast.OptionalIndexExpression{Token: dotToken, Left: left, Index: idx}
	} else if p.peekTokenIs(token.LPAREN) {
		p.nextToken() // curToken is now '('
		args := p.parseExpressionList(token.RPAREN)
		if args == nil {
			return nil
		}
		return &ast.OptionalCallExpression{Token: dotToken, Function: left, Arguments: args}
	}
	p.peekError(token.IDENT)
	return nil
}

func (p *Parser) parseInterpolatedStringLiteral() ast.Expression {
	tok := p.curToken
	lit := tok.Literal
	exp := &ast.InterpolatedStringLiteral{
		Token: tok,
		Parts: []ast.Expression{},
	}

	i := 0
	runes := []rune(lit)
	n := len(runes)
	var textBuf strings.Builder

	curLine := tok.Line
	curCol := tok.Col + 2

	advancePos := func(from, to int) {
		for k := from; k < to && k < n; k++ {
			if runes[k] == '\n' {
				curLine++
				curCol = 1
			} else {
				curCol++
			}
		}
	}

	var skipQuotedString func(pos int, quote rune, isFormat bool) int
	var skipInterpExpr func(pos int) int

	skipInterpExpr = func(pos int) int {
		depth := 1
		for pos < n && depth > 0 {
			r := runes[pos]
			if (r == 'f' || r == 'F') && pos+1 < n && runes[pos+1] == '"' {
				pos = skipQuotedString(pos+1, '"', true)
				continue
			}
			if r == '`' {
				pos = skipQuotedString(pos, '`', true)
				continue
			}
			if r == '"' {
				pos = skipQuotedString(pos, '"', false)
				continue
			}
			if r == '{' {
				depth++
			} else if r == '}' {
				depth--
				if depth == 0 {
					return pos
				}
			}
			pos++
		}
		return pos
	}

	skipQuotedString = func(pos int, quote rune, isFormat bool) int {
		pos++ // consume opening quote
		for pos < n {
			r := runes[pos]
			if r == '\\' && pos+1 < n {
				pos += 2
				continue
			}
			if r == quote {
				return pos + 1
			}
			if isFormat {
				if r == '{' && pos+1 < n && runes[pos+1] == '{' {
					pos += 2
					continue
				}
				if r == '}' && pos+1 < n && runes[pos+1] == '}' {
					pos += 2
					continue
				}
				if r == '{' {
					endIdx := skipInterpExpr(pos + 1)
					if endIdx < n && runes[endIdx] == '}' {
						pos = endIdx + 1
					} else {
						pos = endIdx
					}
					continue
				}
			}
			pos++
		}
		return pos
	}

	flushText := func() {
		if textBuf.Len() > 0 {
			exp.Parts = append(exp.Parts, &ast.StringLiteral{
				Token: token.Token{Type: token.STRING, Literal: textBuf.String(), Line: curLine, Col: curCol},
				Value: textBuf.String(),
			})
			textBuf.Reset()
		}
	}

	for i < n {
		// Escape sequences
		if runes[i] == '\\' && i+1 < n {
			next := runes[i+1]
			switch next {
			case '{', '}', '$', '\\', '"', '`', '\'':
				textBuf.WriteRune(next)
				advancePos(i, i+2)
				i += 2
				continue
			case 'n':
				textBuf.WriteRune('\n')
				advancePos(i, i+2)
				i += 2
				continue
			case 't':
				textBuf.WriteRune('\t')
				advancePos(i, i+2)
				i += 2
				continue
			case 'r':
				textBuf.WriteRune('\r')
				advancePos(i, i+2)
				i += 2
				continue
			case 'e':
				textBuf.WriteRune(0x1b)
				advancePos(i, i+2)
				i += 2
				continue
			case '0':
				if i+3 < n && runes[i+2] == '3' && runes[i+3] == '3' {
					textBuf.WriteRune(0x1b)
					advancePos(i, i+4)
					i += 4
					continue
				}
				textBuf.WriteRune(0)
				advancePos(i, i+2)
				i += 2
				continue
			case 'x':
				if i+3 < n {
					hexStr := string(runes[i+2 : i+4])
					if val, err := strconv.ParseInt(hexStr, 16, 32); err == nil {
						textBuf.WriteRune(rune(val))
						advancePos(i, i+4)
						i += 4
						continue
					}
				}
			case 'u':
				if i+5 < n {
					hexStr := string(runes[i+2 : i+6])
					if val, err := strconv.ParseInt(hexStr, 16, 32); err == nil {
						textBuf.WriteRune(rune(val))
						advancePos(i, i+6)
						i += 6
						continue
					}
				}
			}
			textBuf.WriteRune('\\')
			textBuf.WriteRune(next)
			advancePos(i, i+2)
			i += 2
			continue
		}

		// Double braces escape: {{ -> {, }} -> }
		if runes[i] == '{' && i+1 < n && runes[i+1] == '{' {
			textBuf.WriteRune('{')
			advancePos(i, i+2)
			i += 2
			continue
		}
		if runes[i] == '}' && i+1 < n && runes[i+1] == '}' {
			textBuf.WriteRune('}')
			advancePos(i, i+2)
			i += 2
			continue
		}

		// Embedded expression: ${...} or {...}
		isExpr := false
		startExpr := 0
		if runes[i] == '$' && i+1 < n && runes[i+1] == '{' {
			isExpr = true
			advancePos(i, i+2)
			i += 2
			startExpr = i
		} else if runes[i] == '{' {
			isExpr = true
			advancePos(i, i+1)
			i += 1
			startExpr = i
		}

		if isExpr {
			flushText()
			exprLine := curLine
			exprCol := curCol
			endExpr := skipInterpExpr(startExpr)
			if endExpr >= n || runes[endExpr] != '}' {
				errMsg := fmt.Sprintf("line %d, col %d: unclosed interpolation expression in format string", exprLine, exprCol)
				p.addSyntaxError(exprLine, exprCol, errMsg, "unclosed interpolation expression in format string")
				return nil
			}
			exprStr := string(runes[startExpr:endExpr])
			advancePos(startExpr, endExpr+1)
			i = endExpr + 1

			// Parse inner expression
			subLexer := lexer.New(exprStr)
			subParser := New(subLexer)
			parsedExpr := subParser.parseExpression(LOWEST)
			if len(subParser.errors) > 0 {
				for idx, se := range subParser.SyntaxErrors {
					adjLine := exprLine + se.Line - 1
					adjCol := se.Col
					if se.Line == 1 {
						adjCol = exprCol + se.Col - 1
					}
					errMsg := subParser.errors[idx]
					if se.Message != "" {
						errMsg = fmt.Sprintf("line %d, col %d: %s", adjLine, adjCol, se.Message)
					}
					p.addSyntaxError(adjLine, adjCol, errMsg, se.Message)
				}
				for idx := len(subParser.SyntaxErrors); idx < len(subParser.errors); idx++ {
					p.errors = append(p.errors, subParser.errors[idx])
				}
				return nil
			}
			if !subParser.peekTokenIs(token.EOF) {
				adjLine := exprLine + subParser.peekToken.Line - 1
				adjCol := subParser.peekToken.Col
				if subParser.peekToken.Line == 1 {
					adjCol = exprCol + subParser.peekToken.Col - 1
				}
				errMsg := fmt.Sprintf("line %d, col %d: unexpected trailing token '%s' in interpolated expression", adjLine, adjCol, subParser.peekToken.Literal)
				p.addSyntaxError(adjLine, adjCol, errMsg, fmt.Sprintf("unexpected trailing token '%s' in interpolated expression", subParser.peekToken.Literal))
				return nil
			}
			if parsedExpr == nil {
				return nil
			}
			exp.Parts = append(exp.Parts, parsedExpr)
			continue
		}

		textBuf.WriteRune(runes[i])
		advancePos(i, i+1)
		i++
	}

	flushText()
	return exp
}
