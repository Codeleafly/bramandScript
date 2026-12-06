package formatter

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"bramandscript/lexer"
	"bramandscript/parser"
)

type FormatOptions struct {
	Paths []string
	Check bool
	Write bool
	Diff  bool
}

// scanStringTokenStart checks if s[i:] starts a string literal ("...", `...`, or f"...").
// Returns (isStringStart, prefixLen, quoteChar, isFormat).
func scanStringTokenStart(s string, i int) (bool, int, byte, bool) {
	if i >= len(s) {
		return false, 0, 0, false
	}
	ch := s[i]
	if ch == '"' {
		return true, 1, '"', false
	}
	if ch == '`' {
		return true, 1, '`', true
	}
	if (ch == 'f' || ch == 'F') && i+1 < len(s) && s[i+1] == '"' {
		if i == 0 || !isWordChar(s[i-1]) {
			return true, 2, '"', true
		}
	}
	return false, 0, 0, false
}

// scanStringTokenEnd scans a complete string/format-string token starting at s[start].
// Returns (endOffset, closed). If closed is false, endOffset == len(s).
func scanStringTokenEnd(s string, start int) (int, bool) {
	ok, prefixLen, quote, isFormat := scanStringTokenStart(s, start)
	if !ok {
		return start, true
	}
	i := start + prefixLen
	return scanStringBodyEnd(s, i, quote, isFormat, 0)
}

func scanStringBodyEnd(s string, i int, quote byte, isFormat bool, braceDepth int) (int, bool) {
	n := len(s)
	for i < n {
		ch := s[i]
		if ch == '\\' {
			if i+1 < n {
				i += 2
			} else {
				i++
			}
			continue
		}
		if braceDepth == 0 && ch == quote {
			return i + 1, true
		}
		if isFormat {
			if braceDepth == 0 {
				if ch == '{' && i+1 < n && s[i+1] == '{' {
					i += 2
					continue
				}
				if ch == '}' && i+1 < n && s[i+1] == '}' {
					i += 2
					continue
				}
				if ch == '{' {
					braceDepth = 1
					i++
					continue
				}
			} else {
				if ok, _, _, _ := scanStringTokenStart(s, i); ok {
					nextI, closed := scanStringTokenEnd(s, i)
					i = nextI
					if !closed {
						return n, false
					}
					continue
				}
				if ch == '{' {
					braceDepth++
				} else if ch == '}' {
					braceDepth--
				}
			}
		}
		i++
	}
	return n, false
}

type multilineStrState struct {
	active     bool
	quote      byte
	isFormat   bool
	braceDepth int
}

// advanceMultilineStr scans s from index 0 while inside an already-open multiline string.
// Returns (endIdxAfterClosingQuote, closed).
func (st *multilineStrState) advance(s string) (int, bool) {
	n := len(s)
	i := 0
	for i < n {
		ch := s[i]
		if ch == '\\' {
			if i+1 < n {
				i += 2
			} else {
				i++
			}
			continue
		}
		if st.braceDepth == 0 && ch == st.quote {
			st.active = false
			return i + 1, true
		}
		if st.isFormat {
			if st.braceDepth == 0 {
				if ch == '{' && i+1 < n && s[i+1] == '{' {
					i += 2
					continue
				}
				if ch == '}' && i+1 < n && s[i+1] == '}' {
					i += 2
					continue
				}
				if ch == '{' {
					st.braceDepth = 1
					i++
					continue
				}
			} else {
				if ok, _, _, _ := scanStringTokenStart(s, i); ok {
					nextI, closed := scanStringTokenEnd(s, i)
					i = nextI
					if !closed {
						return n, false
					}
					continue
				}
				if ch == '{' {
					st.braceDepth++
				} else if ch == '}' {
					st.braceDepth--
				}
			}
		}
		i++
	}
	return n, false
}

func findUnclosedStringStart(s string) (int, byte, bool, int, bool) {
	n := len(s)
	for i := 0; i < n; {
		ch := s[i]
		if ch == '/' && i+1 < n && s[i+1] == '/' {
			break
		}
		if ch == '/' && i+1 < n && s[i+1] == '*' {
			end := strings.Index(s[i+2:], "*/")
			if end == -1 {
				break
			}
			i = i + 2 + end + 2
			continue
		}
		if ok, prefixLen, quote, isFormat := scanStringTokenStart(s, i); ok {
			end, closed := scanStringTokenEnd(s, i)
			if !closed {
				// Compute ending braceDepth for multi-line format strings
				depth := 0
				if isFormat {
					depth = computeFormatBraceDepth(s[i+prefixLen:], quote)
				}
				return i, quote, isFormat, depth, true
			}
			i = end
			continue
		}
		i++
	}
	return -1, 0, false, 0, false
}

func computeFormatBraceDepth(s string, quote byte) int {
	depth := 0
	for i := 0; i < len(s); {
		ch := s[i]
		if ch == '\\' {
			if i+1 < len(s) {
				i += 2
			} else {
				i++
			}
			continue
		}
		if depth == 0 && ch == quote {
			return 0
		}
		if depth == 0 {
			if ch == '{' && i+1 < len(s) && s[i+1] == '{' {
				i += 2
				continue
			}
			if ch == '}' && i+1 < len(s) && s[i+1] == '}' {
				i += 2
				continue
			}
			if ch == '{' {
				depth = 1
				i++
				continue
			}
		} else {
			if ok, _, _, _ := scanStringTokenStart(s, i); ok {
				nextI, closed := scanStringTokenEnd(s, i)
				i = nextI
				if !closed {
					return depth
				}
				continue
			}
			if ch == '{' {
				depth++
			} else if ch == '}' {
				depth--
			}
		}
		i++
	}
	return depth
}

// Format formats the provided BramandScript source code canonically.
func Format(source string) (string, error) {
	normalized := strings.ReplaceAll(source, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")
	var formattedLines []string

	indentLevel := 0
	indentStr := "    "
	inBlockComment := false
	prevLineWasBlank := false
	strState := multilineStrState{}
	delimStack := []byte{0}
	ternaryStack := []int{0}

	for lineIdx, rawLine := range lines {
		// Inside a multi-line string literal (outside interpolated expressions):
		// preserve contents verbatim without trimming or formatting.
		if strState.active {
			prevLineWasBlank = false
			closeEnd, closed := strState.advance(rawLine)
			if !closed {
				formattedLines = append(formattedLines, rawLine)
				continue
			}
			strPart := rawLine[:closeEnd]
			rest := rawLine[closeEnd:]
			if strings.TrimSpace(rest) == "" {
				formattedLines = append(formattedLines, strPart)
			} else {
				formattedRest, openedComment, _ := formatLineWithContext(strings.TrimSpace(rest), lines, lineIdx+1, &delimStack, &ternaryStack)
				if openedComment {
					inBlockComment = true
				}
				if strings.HasPrefix(formattedRest, ";") || strings.HasPrefix(formattedRest, ",") ||
					strings.HasPrefix(formattedRest, ")") || strings.HasPrefix(formattedRest, "]") ||
					strings.HasPrefix(formattedRest, "}") || strings.HasPrefix(formattedRest, ".") ||
					strings.HasPrefix(formattedRest, "?.") || strings.HasPrefix(formattedRest, "?") {
					formattedLines = append(formattedLines, strPart+formattedRest)
				} else {
					formattedLines = append(formattedLines, strPart+" "+formattedRest)
				}
				indentLevel += countNetOpen(rest)
				if indentLevel < 0 {
					indentLevel = 0
				}
			}
			continue
		}

		trimmed := strings.TrimSpace(rawLine)

		// Handle empty lines
		if trimmed == "" {
			if !prevLineWasBlank && len(formattedLines) > 0 {
				formattedLines = append(formattedLines, "")
				prevLineWasBlank = true
			}
			continue
		}
		prevLineWasBlank = false

		// Handle ongoing block comment
		if inBlockComment {
			endIdx := strings.Index(trimmed, "*/")
			if endIdx == -1 {
				formattedLines = append(formattedLines, strings.Repeat(indentStr, indentLevel)+trimmed)
				continue
			}
			inBlockComment = false
			commentPrefix := trimmed[:endIdx+2]
			after := strings.TrimSpace(trimmed[endIdx+2:])
			if after == "" {
				formattedLines = append(formattedLines, strings.Repeat(indentStr, indentLevel)+commentPrefix)
				continue
			}
			formattedAfter, openedComment, _ := formatLineWithContext(after, lines, lineIdx+1, &delimStack, &ternaryStack)
			if openedComment {
				inBlockComment = true
			}
			formattedLines = append(formattedLines, strings.Repeat(indentStr, indentLevel)+commentPrefix+" "+formattedAfter)
			indentLevel += countNetOpen(after)
			if indentLevel < 0 {
				indentLevel = 0
			}
			continue
		}

		// Handle full-line block comment start
		if strings.HasPrefix(trimmed, "/*") {
			endIdx := strings.Index(trimmed[2:], "*/")
			if endIdx == -1 {
				inBlockComment = true
				formattedLines = append(formattedLines, strings.Repeat(indentStr, indentLevel)+trimmed)
				continue
			}
			after := strings.TrimSpace(trimmed[2+endIdx+2:])
			if after == "" {
				formattedLines = append(formattedLines, strings.Repeat(indentStr, indentLevel)+trimmed)
				continue
			}
			// Comment followed by code on same line: fall through to line formatter
		}

		// Handle single line comments
		if strings.HasPrefix(trimmed, "//") {
			comment := formatComment(trimmed)
			formattedLines = append(formattedLines, strings.Repeat(indentStr, indentLevel)+comment)
			continue
		}

		// Count closing tokens at start of line to decrease indent before printing
		leadingClosers := 0
		for _, ch := range trimmed {
			if ch == '}' || ch == ']' || ch == ')' {
				leadingClosers++
			} else {
				break
			}
		}

		currentIndent := indentLevel - leadingClosers
		if currentIndent < 0 {
			currentIndent = 0
		}

		// Check if this line starts an unclosed multi-line string
		if openStrIdx, q, isFmt, bDepth, hasUnclosed := findUnclosedStringStart(trimmed); hasUnclosed {
			beforeStr := strings.TrimSpace(trimmed[:openStrIdx])
			strStartPart := trimmed[openStrIdx:]
			formattedBefore := ""
			if beforeStr != "" {
				formattedBefore, _, _ = formatLineWithContext(beforeStr, lines, lineIdx+1, &delimStack, &ternaryStack)
				if !strings.HasSuffix(formattedBefore, "(") && !strings.HasSuffix(formattedBefore, "[") && !strings.HasSuffix(formattedBefore, "{") {
					formattedBefore += " "
				}
			}
			formattedLines = append(formattedLines, strings.Repeat(indentStr, currentIndent)+formattedBefore+strStartPart)
			strState = multilineStrState{
				active:     true,
				quote:      q,
				isFormat:   isFmt,
				braceDepth: bDepth,
			}
			if beforeStr != "" {
				indentLevel += countNetOpen(beforeStr)
				if indentLevel < 0 {
					indentLevel = 0
				}
			}
			continue
		}

		// Format line content
		formattedContent, openedComment, netOpen := formatLineWithContext(trimmed, lines, lineIdx+1, &delimStack, &ternaryStack)
		if openedComment {
			inBlockComment = true
		}

		// Combine closing brace and else/catch/finally if applicable
		if strings.HasPrefix(formattedContent, "} else") || strings.HasPrefix(formattedContent, "} catch") || strings.HasPrefix(formattedContent, "} finally") {
			currentIndent = indentLevel - 1
			if currentIndent < 0 {
				currentIndent = 0
			}
		}

		lineWithIndent := strings.Repeat(indentStr, currentIndent) + formattedContent
		formattedLines = append(formattedLines, lineWithIndent)

		indentLevel += netOpen
		if indentLevel < 0 {
			indentLevel = 0
		}
	}

	result := strings.Join(formattedLines, "\n")
	result = strings.TrimRight(result, "\n\r\t ") + "\n"

	// Safety verification: Ensure syntax is preserved
	l := lexer.New(result)
	p := parser.New(l)
	p.ParseProgram()
	if len(p.SyntaxErrors) > 0 {
		return source, fmt.Errorf("formatting verification failed: syntax errors detected in formatted code: %s", p.SyntaxErrors[0].Message)
	} else if len(p.Errors()) > 0 {
		return source, fmt.Errorf("formatting verification failed: syntax errors detected in formatted code: %s", p.Errors()[0])
	}

	return result, nil
}

func countNetOpen(line string) int {
	net := 0
	for i := 0; i < len(line); {
		ch := line[i]
		if ch == '/' && i+1 < len(line) && line[i+1] == '/' {
			break
		}
		if ch == '/' && i+1 < len(line) && line[i+1] == '*' {
			end := strings.Index(line[i+2:], "*/")
			if end == -1 {
				break
			}
			i = i + 2 + end + 2
			continue
		}
		if ok, _, _, _ := scanStringTokenStart(line, i); ok {
			end, _ := scanStringTokenEnd(line, i)
			i = end
			continue
		}
		switch ch {
		case '{', '[', '(':
			net++
		case '}', ']', ')':
			net--
		}
		i++
	}
	return net
}

func formatComment(comment string) string {
	if strings.HasPrefix(comment, "//") {
		after := strings.TrimPrefix(comment, "//")
		if len(after) > 0 && after[0] != ' ' && after[0] != '/' && after[0] != '!' {
			return "// " + after
		}
	}
	return comment
}

func formatLineContent(line string) string {
	delimStack := []byte{0}
	ternaryStack := []int{0}
	out, _, _ := formatLineWithContext(line, nil, 0, &delimStack, &ternaryStack)
	return out
}

func formatLineWithContext(line string, allLines []string, nextLineIdx int, delimStack *[]byte, ternaryStack *[]int) (string, bool, int) {
	codePart := line
	commentPart := ""
	openedBlockComment := false

	for i := 0; i < len(line); {
		ch := line[i]
		if ok, _, _, _ := scanStringTokenStart(line, i); ok {
			end, _ := scanStringTokenEnd(line, i)
			i = end
			continue
		}
		if ch == '/' && i+1 < len(line) && line[i+1] == '/' {
			codePart = strings.TrimSpace(line[:i])
			commentPart = formatComment(strings.TrimSpace(line[i:]))
			if codePart != "" {
				commentPart = "  " + commentPart
			}
			break
		}
		if ch == '/' && i+1 < len(line) && line[i+1] == '*' {
			end := strings.Index(line[i+2:], "*/")
			if end == -1 {
				// Unclosed block comment starting on this line
				codePart = strings.TrimSpace(line[:i])
				commentPart = strings.TrimSpace(line[i:])
				if codePart != "" {
					commentPart = " " + commentPart
				}
				openedBlockComment = true
				break
			}
			i = i + 2 + end + 2
			continue
		}
		i++
	}

	netOpen := countNetOpen(codePart)
	formattedCode := formatCodeTokensWithContext(codePart, allLines, nextLineIdx, delimStack, ternaryStack)
	return formattedCode + commentPart, openedBlockComment, netOpen
}

func isTernaryConsequenceStartChar(ch byte, rest string) bool {
	switch ch {
	case 0, ':', ';', ',', ')', ']', '}', '+', '*', '/', '%', '=', '<', '>', '&', '|', '^', '.':
		return false
	}
	// Check statement boundary keywords
	if isWordChar(ch) {
		end := 0
		for end < len(rest) && isWordChar(rest[end]) {
			end++
		}
		word := rest[:end]
		switch word {
		case "let", "const", "return", "while", "for", "import", "struct", "enum",
			"break", "continue", "try", "catch", "finally", "throw", "defer",
			"case", "default", "else":
			return false
		}
	}
	return true
}

func isAmbiguousTernaryStarterChar(ch byte, rest string) bool {
	if ch == '-' || ch == '(' || ch == '[' {
		return true
	}
	if ch == '<' && len(rest) > 1 && rest[1] == '-' {
		return true
	}
	return false
}

func hasTernaryColonAheadInCode(code string, start int) bool {
	return hasTernaryColonAheadMulti(code, start, 0, nil, 0)
}

func hasTernaryColonAheadMulti(code string, start int, ternaryDepth int, allLines []string, nextLineIdx int) bool {
	full := code
	if nextLineIdx < len(allLines) {
		var sb strings.Builder
		sb.WriteString(code)
		for idx := nextLineIdx; idx < len(allLines); idx++ {
			sb.WriteByte('\n')
			sb.WriteString(allLines[idx])
		}
		full = sb.String()
	}

	nextNonSpace := func(pos int) (byte, int) {
		for pos < len(full) {
			c := full[pos]
			if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
				pos++
				continue
			}
			if c == '/' && pos+1 < len(full) && full[pos+1] == '/' {
				nl := strings.IndexByte(full[pos:], '\n')
				if nl == -1 {
					return 0, len(full)
				}
				pos += nl + 1
				continue
			}
			if c == '/' && pos+1 < len(full) && full[pos+1] == '*' {
				end := strings.Index(full[pos+2:], "*/")
				if end == -1 {
					return 0, len(full)
				}
				pos = pos + 2 + end + 2
				continue
			}
			return c, pos
		}
		return 0, len(full)
	}

	firstCh, firstPos := nextNonSpace(start)
	if !isTernaryConsequenceStartChar(firstCh, full[firstPos:]) {
		return false
	}

	isSelfAmbiguous := isAmbiguousTernaryStarterChar(firstCh, full[firstPos:])
	depth := 0
	neededColons := 1 + ternaryDepth

	for i := firstPos; i < len(full); {
		ch := full[i]
		if ch == '/' && i+1 < len(full) && full[i+1] == '/' {
			nl := strings.IndexByte(full[i:], '\n')
			if nl == -1 {
				break
			}
			i += nl + 1
			continue
		}
		if ch == '/' && i+1 < len(full) && full[i+1] == '*' {
			end := strings.Index(full[i+2:], "*/")
			if end == -1 {
				break
			}
			i = i + 2 + end + 2
			continue
		}
		if ok, _, _, _ := scanStringTokenStart(full, i); ok {
			end, _ := scanStringTokenEnd(full, i)
			i = end
			continue
		}
		if ch == ';' {
			return false
		}
		if ch == '(' || ch == '[' || ch == '{' {
			depth++
		} else if ch == ')' || ch == ']' || ch == '}' {
			if depth == 0 {
				return false
			}
			depth--
		} else if depth == 0 {
			if ch == ',' {
				return false
			} else if isWordChar(ch) && (i == 0 || !isWordChar(full[i-1])) {
				end := i
				for end < len(full) && isWordChar(full[end]) {
					end++
				}
				word := full[i:end]
				switch word {
				case "let", "const", "return", "while", "for", "import", "struct", "enum",
					"break", "continue", "try", "catch", "finally", "throw", "defer",
					"case", "default", "else":
					return false
				}
				i = end
				continue
			} else if ch == '?' {
				next := byte(0)
				if i+1 < len(full) {
					next = full[i+1]
				}
				if next == '?' || next == '.' {
					i += 2
					continue
				}
				nCh, nPos := nextNonSpace(i + 1)
				if isTernaryConsequenceStartChar(nCh, full[nPos:]) {
					if isSelfAmbiguous || !isAmbiguousTernaryStarterChar(nCh, full[nPos:]) {
						neededColons++
					}
				}
			} else if ch == ':' {
				if i+1 < len(full) && full[i+1] == ':' {
					i += 2
					continue
				}
				neededColons--
				if neededColons == 0 {
					return true
				}
			}
		}
		i++
	}
	return false
}

func formatCodeTokens(code string) string {
	delimStack := []byte{0}
	ternaryStack := []int{0}
	return formatCodeTokensWithContext(code, nil, 0, &delimStack, &ternaryStack)
}

func formatCodeTokensWithContext(code string, allLines []string, nextLineIdx int, delimStack *[]byte, ternaryStack *[]int) string {
	if code == "" {
		return ""
	}

	var buf bytes.Buffer

	trimBufRightSpaces := func() {
		s := buf.String()
		for len(s) > 0 && (s[len(s)-1] == ' ' || s[len(s)-1] == '\t') {
			buf.Truncate(buf.Len() - 1)
			s = buf.String()
		}
	}

	for i := 0; i < len(code); i++ {
		ch := code[i]

		if ch == '/' && i+1 < len(code) && code[i+1] == '*' {
			end := strings.Index(code[i+2:], "*/")
			if end != -1 {
				endIdx := i + 2 + end + 2
				if buf.Len() > 0 {
					s := buf.String()
					if s[len(s)-1] != ' ' && s[len(s)-1] != '(' && s[len(s)-1] != '[' && s[len(s)-1] != '{' {
						buf.WriteByte(' ')
					}
				}
				buf.WriteString(code[i:endIdx])
				if endIdx < len(code) && code[endIdx] != ' ' && code[endIdx] != ';' && code[endIdx] != ',' &&
					code[endIdx] != ')' && code[endIdx] != ']' && code[endIdx] != '}' {
					buf.WriteByte(' ')
				}
				i = endIdx - 1
				continue
			}
		}

		if ok, _, _, _ := scanStringTokenStart(code, i); ok {
			end, _ := scanStringTokenEnd(code, i)
			buf.WriteString(code[i:end])
			i = end - 1
			continue
		}

		switch ch {
		case '(', '[', '{':
			*delimStack = append(*delimStack, ch)
			*ternaryStack = append(*ternaryStack, 0)
			buf.WriteByte(ch)
		case ')', ']', '}':
			if len(*delimStack) > 1 {
				*delimStack = (*delimStack)[:len(*delimStack)-1]
				*ternaryStack = (*ternaryStack)[:len(*ternaryStack)-1]
			}
			buf.WriteByte(ch)
		case ',':
			buf.WriteByte(',')
			if i+1 < len(code) && code[i+1] != ' ' && code[i+1] != '\n' {
				buf.WriteByte(' ')
			}
		case ';':
			trimBufRightSpaces()
			buf.WriteByte(';')
			if i+1 < len(code) && code[i+1] != ' ' && code[i+1] != '\n' && code[i+1] != '}' {
				buf.WriteByte(' ')
			}
		case '?':
			prev := byte(0)
			if i > 0 {
				prev = code[i-1]
			}
			next := byte(0)
			if i+1 < len(code) {
				next = code[i+1]
			}
			if prev == '?' || next == '?' || next == '.' || next == '=' {
				buf.WriteByte(ch)
			} else if hasTernaryColonAheadMulti(code, i+1, (*ternaryStack)[len(*ternaryStack)-1], allLines, nextLineIdx) {
				trimBufRightSpaces()
				if buf.Len() > 0 {
					buf.WriteByte(' ')
				}
				buf.WriteString("? ")
				(*ternaryStack)[len(*ternaryStack)-1]++
				for i+1 < len(code) && code[i+1] == ' ' {
					i++
				}
			} else {
				// Postfix try '?' operator: attach tightly to operand
				trimBufRightSpaces()
				buf.WriteByte('?')
			}
		case ':':
			trimBufRightSpaces()
			if i+1 < len(code) && code[i+1] == ':' {
				buf.WriteString("::")
				i++
				continue
			}
			topTernaries := &(*ternaryStack)[len(*ternaryStack)-1]
			topDelim := (*delimStack)[len(*delimStack)-1]
			if *topTernaries > 0 {
				*topTernaries--
				if buf.Len() > 0 {
					buf.WriteByte(' ')
				}
				buf.WriteString(": ")
				for i+1 < len(code) && code[i+1] == ' ' {
					i++
				}
			} else if topDelim == '[' {
				// Slice syntax arr[start:end:step]: keep compact without injecting spaces
				buf.WriteByte(':')
				for i+1 < len(code) && code[i+1] == ' ' {
					i++
				}
			} else {
				buf.WriteByte(':')
				if i+1 < len(code) && code[i+1] != ' ' && code[i+1] != ':' {
					buf.WriteByte(' ')
				}
			}
		default:
			buf.WriteByte(ch)
		}
	}

	res := buf.String()

	// Normalize spaces around compound binary operators
	operators := []string{
		"??=", "??", "|>", "<<", ">>", "**", "==", "!=", "<=", ">=", "+=", "-=", "*=", "/=", "=>", "<-", "&&", "||",
	}
	for _, op := range operators {
		res = normalizeOpSpacing(res, op)
	}

	// Single-char binary operators (note '?' and ':' are already handled contextually above)
	singleOps := []string{"=", "+", "-", "*", "/", "%", "<", ">", "&", "|", "^"}
	for _, op := range singleOps {
		res = normalizeSingleOpSpacing(res, op)
	}

	// Clean duplicate spaces outside strings and comments
	res = cleanDuplicateSpacesOutsideStrings(res)
	res = cleanParenBracketSpacing(res)
	res = normalizeKeywordSpacing(res)

	return strings.TrimSpace(res)
}

func isWordChar(ch byte) bool {
	return (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '_'
}

func normalizeKeywordSpacing(input string) string {
	var buf bytes.Buffer
	parenKeywords := []string{"if", "while", "for", "match", "catch"}

	for i := 0; i < len(input); {
		if input[i] == '/' && i+1 < len(input) && input[i+1] == '*' {
			end := strings.Index(input[i+2:], "*/")
			if end != -1 {
				endIdx := i + 2 + end + 2
				buf.WriteString(input[i:endIdx])
				i = endIdx
				continue
			}
		}
		if ok, _, _, _ := scanStringTokenStart(input, i); ok {
			end, _ := scanStringTokenEnd(input, i)
			buf.WriteString(input[i:end])
			i = end
			continue
		}

		if strings.HasPrefix(input[i:], "}else") && (i+5 >= len(input) || !isWordChar(input[i+5])) {
			buf.WriteString("} ")
			i++
			continue
		}
		if strings.HasPrefix(input[i:], "}catch") && (i+6 >= len(input) || !isWordChar(input[i+6])) {
			buf.WriteString("} ")
			i++
			continue
		}
		if strings.HasPrefix(input[i:], "}finally") && (i+8 >= len(input) || !isWordChar(input[i+8])) {
			buf.WriteString("} ")
			i++
			continue
		}
		if strings.HasPrefix(input[i:], "else{") && (i == 0 || !isWordChar(input[i-1])) {
			buf.WriteString("else {")
			i += 5
			continue
		}
		if strings.HasPrefix(input[i:], "try{") && (i == 0 || !isWordChar(input[i-1])) {
			buf.WriteString("try {")
			i += 4
			continue
		}
		if strings.HasPrefix(input[i:], "catch{") && (i == 0 || !isWordChar(input[i-1])) {
			buf.WriteString("catch {")
			i += 6
			continue
		}
		if strings.HasPrefix(input[i:], "finally{") && (i == 0 || !isWordChar(input[i-1])) {
			buf.WriteString("finally {")
			i += 8
			continue
		}
		if strings.HasPrefix(input[i:], "){") {
			buf.WriteString(") {")
			i += 2
			continue
		}

		if i == 0 || (!isWordChar(input[i-1]) && input[i-1] != '.') {
			matchedKW := ""
			for _, kw := range parenKeywords {
				if strings.HasPrefix(input[i:], kw+"(") {
					matchedKW = kw
					break
				}
			}
			if matchedKW != "" {
				buf.WriteString(matchedKW)
				buf.WriteString(" (")
				i += len(matchedKW) + 1
				continue
			}
		}

		buf.WriteByte(input[i])
		i++
	}
	return buf.String()
}

func normalizeOpSpacing(input, op string) string {
	var buf bytes.Buffer
	opLen := len(op)

	for i := 0; i < len(input); {
		if input[i] == '/' && i+1 < len(input) && input[i+1] == '*' {
			end := strings.Index(input[i+2:], "*/")
			if end != -1 {
				endIdx := i + 2 + end + 2
				buf.WriteString(input[i:endIdx])
				i = endIdx
				continue
			}
		}
		if ok, _, _, _ := scanStringTokenStart(input, i); ok {
			end, _ := scanStringTokenEnd(input, i)
			buf.WriteString(input[i:end])
			i = end
			continue
		}

		if i+opLen <= len(input) && input[i:i+opLen] == op {
			// Don't format inside longer compound operators (e.g. '??' inside '??=')
			if op == "??" {
				if (i > 0 && input[i-1] == '?') || (i+opLen < len(input) && (input[i+opLen] == '=' || input[i+opLen] == '?')) {
					buf.WriteByte(input[i])
					i++
					continue
				}
			}

			// Trim space before op in buf
			s := buf.String()
			for len(s) > 0 && s[len(s)-1] == ' ' {
				buf.Truncate(buf.Len() - 1)
				s = buf.String()
			}
			if buf.Len() > 0 {
				buf.WriteByte(' ')
			}
			buf.WriteString(op)
			buf.WriteByte(' ')
			i += opLen
			// Skip spaces after op in input
			for i < len(input) && input[i] == ' ' {
				i++
			}
			continue
		}

		buf.WriteByte(input[i])
		i++
	}
	return buf.String()
}

func isScientificExponentSign(input string, i int) bool {
	if i <= 0 || i+1 >= len(input) {
		return false
	}
	if input[i-1] != 'e' && input[i-1] != 'E' {
		return false
	}
	if input[i+1] < '0' || input[i+1] > '9' {
		return false
	}
	j := i - 2
	digits := 0
	seenDot := false
	for j >= 0 {
		c := input[j]
		if c >= '0' && c <= '9' {
			digits++
			j--
		} else if c == '.' && !seenDot {
			seenDot = true
			j--
		} else {
			break
		}
	}
	if digits == 0 {
		return false
	}
	if j >= 0 && isWordChar(input[j]) {
		return false
	}
	return true
}

func isUnaryMinus(beforeBuf string, input string, i int) bool {
	trimmed := strings.TrimRight(beforeBuf, " \t")
	// Skip trailing /* ... */ comment in trimmed if present
	for strings.HasSuffix(trimmed, "*/") {
		openIdx := strings.LastIndex(trimmed, "/*")
		if openIdx == -1 {
			break
		}
		trimmed = strings.TrimRight(trimmed[:openIdx], " \t")
	}
	if trimmed == "" {
		return true
	}
	last := trimmed[len(trimmed)-1]
	switch last {
	case '(', '[', '{', ',', ';', ':', '=', '+', '-', '*', '/', '%', '<', '>', '&', '|', '^', '!', '~':
		return true
	case '?':
		// Ternary '?' has space before it ("cond ? -1"), whereas postfix '?' is tight ("a? - 1")
		if len(trimmed) == 1 || trimmed[len(trimmed)-2] == ' ' {
			return true
		}
		return false
	}
	if isWordChar(last) {
		word := getLastWord(trimmed)
		switch word {
		case "return", "throw", "yield", "await", "spawn", "case", "in", "if", "while", "match":
			return true
		}
	}
	return false
}

func normalizeSingleOpSpacing(input, op string) string {
	var buf bytes.Buffer
	opByte := op[0]

	for i := 0; i < len(input); i++ {
		ch := input[i]
		if ch == '/' && i+1 < len(input) && input[i+1] == '*' {
			end := strings.Index(input[i+2:], "*/")
			if end != -1 {
				endIdx := i + 2 + end + 2
				buf.WriteString(input[i:endIdx])
				i = endIdx - 1
				continue
			}
		}
		if ok, _, _, _ := scanStringTokenStart(input, i); ok {
			end, _ := scanStringTokenEnd(input, i)
			buf.WriteString(input[i:end])
			i = end - 1
			continue
		}

		// Check if part of a compound operator
		if ch == opByte {
			prev := byte(0)
			if i > 0 {
				prev = input[i-1]
			}
			next := byte(0)
			if i+1 < len(input) {
				next = input[i+1]
			}

			// Preserve scientific notation exponents like 1e-5, 1.5e+2
			if (opByte == '+' || opByte == '-') && isScientificExponentSign(input, i) {
				buf.WriteByte(ch)
				continue
			}

			// Don't format inside compound operators
			if prev == '=' || prev == '!' || prev == '<' || prev == '>' || prev == '+' || prev == '-' || prev == '*' || prev == '/' || prev == '|' || prev == '&' || prev == '^' || (prev == '?' && opByte == '=' && i >= 2 && input[i-2] == '?') {
				buf.WriteByte(ch)
				continue
			}
			if next == '=' || next == '>' || next == '<' || next == '*' || next == '|' || next == '&' || next == '?' || next == '.' || (opByte == '<' && next == '-') {
				buf.WriteByte(ch)
				continue
			}

			// Distinguish unary '-' from binary '-'
			if opByte == '-' && isUnaryMinus(buf.String(), input, i) {
				buf.WriteByte('-')
				// Strip spaces between unary '-' and operand (e.g. "- 5" -> "-5")
				for i+1 < len(input) && input[i+1] == ' ' {
					i++
				}
				continue
			}

			// Trim spaces before
			s := buf.String()
			for len(s) > 0 && s[len(s)-1] == ' ' {
				buf.Truncate(buf.Len() - 1)
				s = buf.String()
			}
			if buf.Len() > 0 {
				buf.WriteByte(' ')
			}
			buf.WriteByte(ch)
			buf.WriteByte(' ')
			for i+1 < len(input) && input[i+1] == ' ' {
				i++
			}
			continue
		}

		buf.WriteByte(ch)
	}
	return buf.String()
}

func cleanDuplicateSpacesOutsideStrings(input string) string {
	var buf bytes.Buffer

	for i := 0; i < len(input); i++ {
		ch := input[i]
		if ch == '/' && i+1 < len(input) && input[i+1] == '*' {
			end := strings.Index(input[i+2:], "*/")
			if end != -1 {
				endIdx := i + 2 + end + 2
				buf.WriteString(input[i:endIdx])
				i = endIdx - 1
				continue
			}
		}
		if ok, _, _, _ := scanStringTokenStart(input, i); ok {
			end, _ := scanStringTokenEnd(input, i)
			buf.WriteString(input[i:end])
			i = end - 1
			continue
		}

		if ch == ' ' && i+1 < len(input) && input[i+1] == ' ' {
			continue
		}
		buf.WriteByte(ch)
	}
	return buf.String()
}

func cleanParenBracketSpacing(input string) string {
	var buf bytes.Buffer

	for i := 0; i < len(input); {
		ch := input[i]
		if ch == '/' && i+1 < len(input) && input[i+1] == '*' {
			end := strings.Index(input[i+2:], "*/")
			if end != -1 {
				endIdx := i + 2 + end + 2
				buf.WriteString(input[i:endIdx])
				i = endIdx
				continue
			}
		}
		if ok, _, _, _ := scanStringTokenStart(input, i); ok {
			end, _ := scanStringTokenEnd(input, i)
			buf.WriteString(input[i:end])
			i = end
			continue
		}

		if ch == '(' || ch == '[' {
			if ch == '(' {
				s := buf.String()
				if len(s) > 0 && s[len(s)-1] == ' ' {
					trimmedBefore := strings.TrimRight(s, " \t")
					lastWord := getLastWord(trimmedBefore)
					keywordsWithSpace := map[string]bool{
						"if": true, "while": true, "for": true, "match": true,
						"in": true, "case": true, "catch": true, "and": true, "or": true, "not": true,
						"return": true, "throw": true, "yield": true, "await": true,
					}
					precededByDot := len(trimmedBefore) > len(lastWord) && trimmedBefore[len(trimmedBefore)-len(lastWord)-1] == '.'
					if (!keywordsWithSpace[lastWord] || precededByDot) && lastWord != "" {
						buf.Truncate(len(trimmedBefore))
					}
				}
			}
			buf.WriteByte(ch)
			i++
			for i < len(input) && input[i] == ' ' {
				i++
			}
			continue
		}

		if ch == ')' || ch == ']' {
			s := buf.String()
			for len(s) > 0 && s[len(s)-1] == ' ' {
				buf.Truncate(buf.Len() - 1)
				s = buf.String()
			}
			buf.WriteByte(ch)
			i++
			continue
		}

		buf.WriteByte(ch)
		i++
	}

	return buf.String()
}

func getLastWord(s string) string {
	i := len(s) - 1
	for i >= 0 && ((s[i] >= 'a' && s[i] <= 'z') || (s[i] >= 'A' && s[i] <= 'Z') || (s[i] >= '0' && s[i] <= '9') || s[i] == '_') {
		i--
	}
	return s[i+1:]
}

func formatLineDiff(filename, orig, formatted string) string {
	origLines := strings.Split(orig, "\n")
	fmtLines := strings.Split(formatted, "\n")
	var out strings.Builder
	out.WriteString(fmt.Sprintf("--- a/%s\n+++ b/%s\n", filename, filename))
	maxLen := len(origLines)
	if len(fmtLines) > maxLen {
		maxLen = len(fmtLines)
	}
	for i := 0; i < maxLen; i++ {
		var oLine, fLine string
		hasO, hasF := i < len(origLines), i < len(fmtLines)
		if hasO {
			oLine = origLines[i]
		}
		if hasF {
			fLine = fmtLines[i]
		}
		if hasO && hasF && oLine == fLine {
			continue
		}
		out.WriteString(fmt.Sprintf("@@ -%d +%d @@\n", i+1, i+1))
		if hasO {
			out.WriteString("- " + oLine + "\n")
		}
		if hasF {
			out.WriteString("+ " + fLine + "\n")
		}
	}
	return out.String()
}

// RunCLI handles the `bramand fmt` CLI sub-command.
func RunCLI(opts FormatOptions) int {
	files := discoverBmdFiles(opts.Paths)
	if len(files) == 0 {
		fmt.Println("[WARN] No .bmd files found to format")
		return 0
	}

	needsFormat := 0
	formattedCount := 0

	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			fmt.Fprintf(os.Stderr, "[ERROR] Could not read %s: %s\n", file, err)
			continue
		}
		original := string(data)
		formatted, err := Format(original)
		if err != nil {
			fmt.Fprintf(os.Stderr, "[WARN] Could not format %s: %s\n", file, err)
			continue
		}

		if original != formatted {
			needsFormat++
			if opts.Diff {
				fmt.Print(formatLineDiff(file, original, formatted))
			} else if opts.Check {
				fmt.Printf("  • %s needs formatting\n", file)
			}
			if opts.Write && !opts.Check {
				if err := os.WriteFile(file, []byte(formatted), 0644); err != nil {
					fmt.Fprintf(os.Stderr, "[ERROR] Failed to write %s: %s\n", file, err)
				} else if !opts.Diff {
					fmt.Printf("  [OK] Formatted %s\n", file)
					formattedCount++
				}
			}
		}
	}

	if opts.Check {
		if needsFormat > 0 {
			fmt.Printf("\n[FAIL] %d file(s) need formatting. Run 'bramand fmt' to fix.\n", needsFormat)
			return 1
		}
		fmt.Println("[OK] All files properly formatted.")
		return 0
	}

	if opts.Diff {
		return 0
	}

	if formattedCount > 0 {
		fmt.Printf("\n[OK] Formatted %d file(s).\n", formattedCount)
	} else {
		fmt.Println("[OK] All files already formatted.")
	}
	return 0
}

func discoverBmdFiles(paths []string) []string {
	var files []string
	if len(paths) == 0 {
		paths = []string{"."}
	}

	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil {
			continue
		}
		if !info.IsDir() {
			if strings.HasSuffix(p, ".bmd") {
				files = append(files, p)
			}
			continue
		}

		_ = filepath.Walk(p, func(path string, fi os.FileInfo, err error) error {
			if err != nil {
				return nil
			}
			if fi.IsDir() {
				name := fi.Name()
				if name == ".git" || name == "node_modules" || name == ".bramand_libs" || name == "dist" {
					return filepath.SkipDir
				}
				return nil
			}
			if strings.HasSuffix(path, ".bmd") {
				files = append(files, path)
			}
			return nil
		})
	}
	return files
}
