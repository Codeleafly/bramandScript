package diagnostics

import (
	"fmt"
	"os"
	"strings"
	"unicode"
)

// ANSI Color Codes
const (
	ColorReset   = "\033[0m"
	ColorBold    = "\033[1m"
	ColorDim     = "\033[2m"
	ColorRed     = "\033[1;31m"
	ColorGreen   = "\033[1;32m"
	ColorYellow  = "\033[1;33m"
	ColorBlue    = "\033[1;34m"
	ColorMagenta = "\033[1;35m"
	ColorCyan    = "\033[1;36m"
	ColorWhite   = "\033[1;37m"
)

type Diagnostic struct {
	Filename string
	Source   string
	Line     int
	Col      int
	Kind     string // "SyntaxError", "CompileError", "RuntimeError"
	Message  string
	Hint     string
}

// Format renders a compiler diagnostic with 5 lines of context above and 5 below
// with caret pointer, column highlight, and zero box borders.
func (d *Diagnostic) Format() string {
	if d == nil {
		return ""
	}
	var out strings.Builder

	// Header: ✦ error[Kind]: Message
	out.WriteString(fmt.Sprintf("%s%s✦ error[%s]%s: %s%s%s\n",
		ColorBold, ColorRed, d.Kind, ColorReset,
		ColorBold, d.Message, ColorReset))

	// Location link: --> filename:line:col
	out.WriteString(fmt.Sprintf("  %s-->%s %s:%d:%d\n",
		ColorCyan, ColorReset, d.Filename, d.Line, d.Col))

	source := d.Source
	if (source == "" || d.Line < 1 || d.Line > len(strings.Split(source, "\n"))) && d.Filename != "" && d.Filename != "<repl>" && d.Filename != "<eval>" {
		if content, err := os.ReadFile(d.Filename); err == nil {
			source = string(content)
		}
	}

	if source == "" {
		return out.String()
	}

	lines := strings.Split(source, "\n")
	totalLines := len(lines)

	if d.Line < 1 || d.Line > totalLines {
		return out.String()
	}

	// 5 lines before and 5 lines after
	startLine := d.Line - 5
	if startLine < 1 {
		startLine = 1
	}

	endLine := d.Line + 5
	if endLine > totalLines {
		endLine = totalLines
	}

	// Calculate gutter width for line numbers
	gutterWidth := len(fmt.Sprintf("%d", endLine))
	if gutterWidth < 2 {
		gutterWidth = 2
	}

	out.WriteString(fmt.Sprintf("  %s%s%s\n", ColorCyan, strings.Repeat(" ", gutterWidth)+" |", ColorReset))

	for l := startLine; l <= endLine; l++ {
		lineIdx := l - 1
		lineText := strings.TrimSuffix(lines[lineIdx], "\r")
		// Convert tabs to 4 spaces for consistent visual alignment
		sanitizedLine := strings.ReplaceAll(lineText, "\t", "    ")

		if l == d.Line {
			// The exact error line: highlight in white/bold
			lineNumStr := fmt.Sprintf("%*d", gutterWidth, l)
			out.WriteString(fmt.Sprintf("  %s%s |%s %s%s%s\n",
				ColorCyan, lineNumStr, ColorReset,
				ColorBold, sanitizedLine, ColorReset))

			// Compute visual caret offset from 1-based rune column (d.Col), expanding tabs to 4 spaces
			lineRunes := []rune(lineText)
			targetRuneIdx := d.Col - 1
			if targetRuneIdx < 0 {
				targetRuneIdx = 0
			}
			if targetRuneIdx > len(lineRunes) {
				targetRuneIdx = len(lineRunes)
			}
			visualCol := 0
			for i := 0; i < targetRuneIdx; i++ {
				if lineRunes[i] == '\t' {
					visualCol += 4
				} else {
					visualCol++
				}
			}

			indent := strings.Repeat(" ", visualCol)
			out.WriteString(fmt.Sprintf("  %s%s |%s %s%s^%s",
				ColorCyan, strings.Repeat(" ", gutterWidth), ColorReset,
				indent, ColorRed, ColorReset))

			// Underline additional characters if token word detected
			wordLen := getWordLength(sanitizedLine, visualCol)
			if wordLen > 1 {
				out.WriteString(fmt.Sprintf("%s%s%s", ColorRed, strings.Repeat("~", wordLen-1), ColorReset))
			}

			// Inline hint or note
			if d.Hint != "" {
				out.WriteString(fmt.Sprintf(" %s%s[Hint: %s]%s", ColorYellow, ColorBold, d.Hint, ColorReset))
			}
			out.WriteString("\n")
		} else {
			// Context lines (5 lines above / 5 lines below): dim line numbers
			lineNumStr := fmt.Sprintf("%*d", gutterWidth, l)
			out.WriteString(fmt.Sprintf("  %s%s |%s %s\n",
				ColorDim, lineNumStr, ColorReset,
				sanitizedLine))
		}
	}

	out.WriteString(fmt.Sprintf("  %s%s%s\n", ColorCyan, strings.Repeat(" ", gutterWidth)+" |", ColorReset))

	return out.String()
}

func isIdentRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsMark(r) || unicode.IsDigit(r) || r == '_'
}

func getWordLength(line string, offset int) int {
	runes := []rune(line)
	if offset < 0 || offset >= len(runes) {
		return 1
	}

	ch := runes[offset]
	if isIdentRune(ch) {
		length := 0
		for i := offset; i < len(runes); i++ {
			if isIdentRune(runes[i]) {
				length++
			} else {
				break
			}
		}
		return length
	}

	// Punctuation and multi-character operator spans (e.g. '??=', '??', '?.', '==', '!=', '<=', '>=', '&&', '||')
	if strings.ContainsRune("?!=<>+-*/%^&|.:", ch) {
		length := 0
		for i := offset; i < len(runes); i++ {
			if strings.ContainsRune("?!=<>+-*/%^&|.:", runes[i]) {
				length++
			} else {
				break
			}
		}
		if length > 0 {
			return length
		}
	}

	return 1
}

// GenerateHint provides intelligent suggestions based on error message and token
func GenerateHint(msg string) string {
	lower := strings.ToLower(msg)
	switch {
	case strings.Contains(lower, "undefined variable"):
		varName := extractQuoted(msg)
		if varName != "" {
			return fmt.Sprintf("Declare variable using 'let %s = ...' or check spelling", varName)
		}
		return "Ensure variable is declared with 'let' or 'const' before use"
	case strings.Contains(lower, "cannot reassign to constant"):
		return "Variables declared with 'const' cannot be modified. Use 'let' instead"
	case strings.Contains(lower, "division by zero"):
		return "Denominator cannot be 0"
	case strings.Contains(lower, "index out of bounds"):
		return "Array index is outside the valid range (0 to len - 1)"
	case strings.Contains(lower, "expected next token"):
		return "Check syntax around this token"
	case strings.Contains(lower, "permissiondenied") || strings.Contains(lower, "permission denied"):
		return "Run with the required security permission flag: --allow-run, --allow-write, --allow-net, or --allow-all"
	case strings.Contains(lower, "calling non-function and non-builtin: null") || strings.Contains(lower, "calling null"):
		return "Verify target function is not null, or use optional chaining (?.)"
	default:
		return ""
	}
}

func extractQuoted(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] != '\'' {
			continue
		}
		// Skip contractions like "it's" where an identifier character precedes the quote
		if i > 0 && (isIdentRune(rune(s[i-1]))) {
			continue
		}
		end := strings.IndexByte(s[i+1:], '\'')
		if end <= 0 {
			continue
		}
		return s[i+1 : i+1+end]
	}
	return ""
}
