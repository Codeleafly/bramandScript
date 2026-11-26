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

// Format formats the provided BramandScript source code canonically.
func Format(source string) (string, error) {
	lines := strings.Split(source, "\n")
	var formattedLines []string

	indentLevel := 0
	indentStr := "    "
	inBlockComment := false
	prevLineWasBlank := false

	for _, rawLine := range lines {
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

		// Handle block comments
		if inBlockComment {
			formattedLines = append(formattedLines, strings.Repeat(indentStr, indentLevel)+trimmed)
			if strings.Contains(trimmed, "*/") {
				inBlockComment = false
			}
			continue
		}
		if strings.HasPrefix(trimmed, "/*") {
			inBlockComment = true
			formattedLines = append(formattedLines, strings.Repeat(indentStr, indentLevel)+trimmed)
			if strings.Contains(trimmed, "*/") {
				inBlockComment = false
			}
			continue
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

		// Format line content
		formattedContent := formatLineContent(trimmed)

		// Combine closing brace and else/catch/finally if applicable
		if strings.HasPrefix(formattedContent, "} else") || strings.HasPrefix(formattedContent, "} catch") || strings.HasPrefix(formattedContent, "} finally") {
			currentIndent = indentLevel - 1
			if currentIndent < 0 {
				currentIndent = 0
			}
		}

		lineWithIndent := strings.Repeat(indentStr, currentIndent) + formattedContent
		formattedLines = append(formattedLines, lineWithIndent)

		// Adjust indentLevel for next lines based on net braces/brackets
		netOpen := countNetOpen(trimmed)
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

func isQuoteEscaped(s string, i int) bool {
	count := 0
	for j := i - 1; j >= 0 && s[j] == '\\'; j-- {
		count++
	}
	return count%2 == 1
}

func countNetOpen(line string) int {
	net := 0
	inString := false
	var strQuote byte = 0

	for i := 0; i < len(line); i++ {
		ch := line[i]

		// Check for inline comment start
		if !inString && ch == '/' && i+1 < len(line) && line[i+1] == '/' {
			break
		}

		// Handle string literals
		if (ch == '"' || ch == '`') && !isQuoteEscaped(line, i) {
			if !inString {
				inString = true
				strQuote = ch
			} else if strQuote == ch {
				inString = false
			}
			continue
		}

		if inString {
			continue
		}

		switch ch {
		case '{', '[', '(':
			net++
		case '}', ']', ')':
			net--
		}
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
	// If line has trailing single-line comment, preserve it
	codePart := line
	commentPart := ""

	inStr := false
	var q byte
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if (ch == '"' || ch == '`') && !isQuoteEscaped(line, i) {
			if !inStr {
				inStr = true
				q = ch
			} else if q == ch {
				inStr = false
			}
			continue
		}
		if !inStr && ch == '/' && i+1 < len(line) && line[i+1] == '/' {
			codePart = strings.TrimSpace(line[:i])
			commentPart = "  " + formatComment(strings.TrimSpace(line[i:]))
			break
		}
	}

	formattedCode := formatCodeTokens(codePart)
	return formattedCode + commentPart
}

func hasTernaryColonAheadInCode(code string, start int) bool {
	depth := 0
	qCount := 0
	inStr := false
	var q byte

	for i := start; i < len(code); i++ {
		ch := code[i]
		if (ch == '"' || ch == '`') && !isQuoteEscaped(code, i) {
			if !inStr {
				inStr = true
				q = ch
			} else if q == ch {
				inStr = false
			}
			continue
		}
		if inStr {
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
			} else if ch == '?' {
				// Ignore '??', '??=', '?.'
				next := byte(0)
				if i+1 < len(code) {
					next = code[i+1]
				}
				if next == '?' || next == '.' {
					i++
					continue
				}
				qCount++
			} else if ch == ':' {
				if i+1 < len(code) && code[i+1] == ':' {
					i++
					continue
				}
				if qCount > 0 {
					qCount--
				} else {
					return true
				}
			}
		}
	}
	return false
}

func formatCodeTokens(code string) string {
	if code == "" {
		return ""
	}

	var buf bytes.Buffer
	inStr := false
	var q byte
	delimStack := []byte{0}
	ternaryStack := []int{0}

	trimBufRightSpaces := func() {
		s := buf.String()
		for len(s) > 0 && (s[len(s)-1] == ' ' || s[len(s)-1] == '\t') {
			buf.Truncate(buf.Len() - 1)
			s = buf.String()
		}
	}

	for i := 0; i < len(code); i++ {
		ch := code[i]

		if (ch == '"' || ch == '`') && !isQuoteEscaped(code, i) {
			if !inStr {
				inStr = true
				q = ch
			} else if q == ch {
				inStr = false
			}
			buf.WriteByte(ch)
			continue
		}

		if inStr {
			buf.WriteByte(ch)
			continue
		}

		switch ch {
		case '(', '[', '{':
			delimStack = append(delimStack, ch)
			ternaryStack = append(ternaryStack, 0)
			buf.WriteByte(ch)
		case ')', ']', '}':
			if len(delimStack) > 1 {
				delimStack = delimStack[:len(delimStack)-1]
				ternaryStack = ternaryStack[:len(ternaryStack)-1]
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
			} else if hasTernaryColonAheadInCode(code, i+1) {
				trimBufRightSpaces()
				buf.WriteString(" ? ")
				ternaryStack[len(ternaryStack)-1]++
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
			topTernaries := &ternaryStack[len(ternaryStack)-1]
			topDelim := delimStack[len(delimStack)-1]
			if *topTernaries > 0 {
				*topTernaries--
				buf.WriteString(" : ")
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
	singleOps := []string{"=", "+", "*", "/", "%", "<", ">", "&", "|", "^"}
	for _, op := range singleOps {
		res = normalizeSingleOpSpacing(res, op)
	}

	// Clean duplicate spaces outside strings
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
	inStr := false
	var q byte
	keywords := []string{"if", "while", "for", "match"}

	for i := 0; i < len(input); {
		ch := input[i]
		if (ch == '"' || ch == '`') && !isQuoteEscaped(input, i) {
			if !inStr {
				inStr = true
				q = ch
			} else if q == ch {
				inStr = false
			}
			buf.WriteByte(ch)
			i++
			continue
		}
		if inStr {
			buf.WriteByte(ch)
			i++
			continue
		}

		if strings.HasPrefix(input[i:], "}else") && (i+5 >= len(input) || !isWordChar(input[i+5])) {
			buf.WriteString("} else")
			i += 5
			continue
		}
		if strings.HasPrefix(input[i:], "else{") && (i == 0 || !isWordChar(input[i-1])) {
			buf.WriteString("else {")
			i += 5
			continue
		}
		if strings.HasPrefix(input[i:], "){") {
			buf.WriteString(") {")
			i += 2
			continue
		}

		matchedKW := ""
		for _, kw := range keywords {
			if strings.HasPrefix(input[i:], kw+"(") && (i == 0 || !isWordChar(input[i-1])) {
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

		buf.WriteByte(ch)
		i++
	}
	return buf.String()
}

func normalizeOpSpacing(input, op string) string {
	var buf bytes.Buffer
	inStr := false
	var q byte
	opLen := len(op)

	for i := 0; i < len(input); {
		ch := input[i]
		if (ch == '"' || ch == '`') && !isQuoteEscaped(input, i) {
			if !inStr {
				inStr = true
				q = ch
			} else if q == ch {
				inStr = false
			}
			buf.WriteByte(ch)
			i++
			continue
		}
		if inStr {
			buf.WriteByte(ch)
			i++
			continue
		}

		if i+opLen <= len(input) && input[i:i+opLen] == op {
			// Don't format inside longer compound operators (e.g. '??' inside '??=')
			if op == "??" {
				if (i > 0 && input[i-1] == '?') || (i+opLen < len(input) && (input[i+opLen] == '=' || input[i+opLen] == '?')) {
					buf.WriteByte(ch)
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
			buf.WriteByte(' ')
			buf.WriteString(op)
			buf.WriteByte(' ')
			i += opLen
			// Skip spaces after op in input
			for i < len(input) && input[i] == ' ' {
				i++
			}
			continue
		}

		buf.WriteByte(ch)
		i++
	}
	return buf.String()
}

func normalizeSingleOpSpacing(input, op string) string {
	var buf bytes.Buffer
	inStr := false
	var q byte
	opByte := op[0]

	for i := 0; i < len(input); i++ {
		ch := input[i]
		if (ch == '"' || ch == '`') && !isQuoteEscaped(input, i) {
			if !inStr {
				inStr = true
				q = ch
			} else if q == ch {
				inStr = false
			}
			buf.WriteByte(ch)
			continue
		}
		if inStr {
			buf.WriteByte(ch)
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

			// Don't format inside compound operators
			if prev == '=' || prev == '!' || prev == '<' || prev == '>' || prev == '+' || prev == '-' || prev == '*' || prev == '/' || prev == '|' || prev == '&' || prev == '^' || prev == '?' {
				buf.WriteByte(ch)
				continue
			}
			if next == '=' || next == '>' || next == '<' || next == '*' || next == '+' || next == '-' || next == '|' || next == '&' || next == '?' || next == '.' {
				buf.WriteByte(ch)
				continue
			}

			// Trim spaces before
			s := buf.String()
			for len(s) > 0 && s[len(s)-1] == ' ' {
				buf.Truncate(buf.Len() - 1)
				s = buf.String()
			}
			buf.WriteByte(' ')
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

func normalizeTernaryColon(input string) string {
	if !strings.Contains(input, " ? ") || !strings.Contains(input, ":") {
		return input
	}
	var buf bytes.Buffer
	inStr := false
	var q byte
	sawTernary := false

	for i := 0; i < len(input); i++ {
		ch := input[i]
		if (ch == '"' || ch == '`') && !isQuoteEscaped(input, i) {
			if !inStr {
				inStr = true
				q = ch
			} else if q == ch {
				inStr = false
			}
			buf.WriteByte(ch)
			continue
		}
		if inStr {
			buf.WriteByte(ch)
			continue
		}

		if i+3 <= len(input) && input[i:i+3] == " ? " {
			sawTernary = true
			buf.WriteString(" ? ")
			i += 2
			continue
		}

		if sawTernary && ch == ':' && (i+1 >= len(input) || input[i+1] != ':') && (i == 0 || input[i-1] != ':') {
			s := buf.String()
			for len(s) > 0 && s[len(s)-1] == ' ' {
				buf.Truncate(buf.Len() - 1)
				s = buf.String()
			}
			buf.WriteString(" : ")
			if i+1 < len(input) && input[i+1] == ' ' {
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
	inStr := false
	var q byte

	for i := 0; i < len(input); i++ {
		ch := input[i]
		if (ch == '"' || ch == '`') && !isQuoteEscaped(input, i) {
			if !inStr {
				inStr = true
				q = ch
			} else if q == ch {
				inStr = false
			}
			buf.WriteByte(ch)
			continue
		}
		if inStr {
			buf.WriteByte(ch)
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
	inStr := false
	var q byte

	for i := 0; i < len(input); {
		ch := input[i]
		if (ch == '"' || ch == '`') && !isQuoteEscaped(input, i) {
			if !inStr {
				inStr = true
				q = ch
			} else if q == ch {
				inStr = false
			}
			buf.WriteByte(ch)
			i++
			continue
		}
		if inStr {
			buf.WriteByte(ch)
			i++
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
						"in": true, "case": true, "and": true, "or": true, "not": true,
						"return": true,
					}
					if !keywordsWithSpace[lastWord] && lastWord != "" {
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
