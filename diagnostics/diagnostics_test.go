package diagnostics

import (
	"strings"
	"testing"
)

func TestDiagnosticFormatContextLines(t *testing.T) {
	source := `let a = 1
let b = 2
let c = 3
let d = 4
let e = 5
let target = undefined_var + 10
let f = 6
let g = 7
let h = 8
let i = 9
let j = 10`

	d := Diagnostic{
		Filename: "test.bmd",
		Source:   source,
		Line:     6,
		Col:      14,
		Kind:     "CompileError",
		Message:  "undefined variable 'undefined_var'",
		Hint:     GenerateHint("undefined variable 'undefined_var'"),
	}

	formatted := d.Format()

	// Verify error header
	if !strings.Contains(formatted, "error[CompileError]") {
		t.Errorf("expected error header, got: %s", formatted)
	}

	// Verify location pointer
	if !strings.Contains(formatted, "test.bmd:6:14") || !strings.Contains(formatted, "-->") {
		t.Errorf("expected location link, got: %s", formatted)
	}

	// Verify 5 lines before (lines 1 to 5)
	for _, expectedLine := range []string{"let a = 1", "let b = 2", "let c = 3", "let d = 4", "let e = 5"} {
		if !strings.Contains(formatted, expectedLine) {
			t.Errorf("missing context before: %s in %s", expectedLine, formatted)
		}
	}

	// Verify error line and pointer
	if !strings.Contains(formatted, "let target = undefined_var + 10") {
		t.Errorf("missing error line text in: %s", formatted)
	}
	if !strings.Contains(formatted, "^") {
		t.Errorf("missing caret pointer in: %s", formatted)
	}

	// Verify 5 lines after (lines 7 to 11)
	for _, expectedLine := range []string{"let f = 6", "let g = 7", "let h = 8", "let i = 9", "let j = 10"} {
		if !strings.Contains(formatted, expectedLine) {
			t.Errorf("missing context after: %s in %s", expectedLine, formatted)
		}
	}

	// Verify intelligent hint
	if !strings.Contains(formatted, "[Hint:") {
		t.Errorf("missing hint in: %s", formatted)
	}
}

func TestDiagnosticOperatorSpansAndHints(t *testing.T) {
	// Operator span length test
	tests := []struct {
		line   string
		offset int
		want   int
	}{
		{"let a ??= 10", 6, 3}, // "??=" at index 6 -> length 3
		{"let a == 10", 6, 2},  // "==" at index 6 -> length 2
		{"let a != 10", 6, 2},  // "!=" at index 6 -> length 2
		{"let a ?. b", 6, 2},   // "?." at index 6 -> length 2
		{"let a |> b", 6, 2},   // "|>" at index 6 -> length 2
		{"let my_var = 1", 4, 6}, // identifier "my_var" -> length 6
	}

	for _, tc := range tests {
		got := getWordLength(tc.line, tc.offset)
		if got != tc.want {
			t.Errorf("getWordLength(%q, %d) = %d, want %d", tc.line, tc.offset, got, tc.want)
		}
	}

	// Hint tests
	permHint := GenerateHint("PermissionDenied: exec is not permitted")
	if !strings.Contains(permHint, "--allow-run") {
		t.Errorf("expected permission hint to mention --allow-run, got: %s", permHint)
	}

	nullHint := GenerateHint("calling non-function and non-builtin: NULL")
	if !strings.Contains(nullHint, "optional chaining") {
		t.Errorf("expected null call hint to mention optional chaining, got: %s", nullHint)
	}
}

func TestDiagnosticAuditEdgeCases(t *testing.T) {
	t.Run("TabAndUnicodeCaretAlignment", func(t *testing.T) {
		// Tab expands to 4 spaces; "संदेश" is 5 runes (15 bytes).
		// Token "bad_var" starts at rune col 16: "\tlet संदेश = bad_var"
		// Runes: '\t'(1), 'l'(2), 'e'(3), 't'(4), ' '(5), 'स'(6), 'ं'(7), 'द'(8), 'े'(9), 'श'(10), ' '(11), '='(12), ' '(13), 'b'(14)
		line := "\tlet संदेश = bad_var"
		d := Diagnostic{
			Filename: "unicode.bmd",
			Source:   line,
			Line:     1,
			Col:      14,
			Kind:     "CompileError",
			Message:  "undefined variable 'bad_var'",
		}
		formatted := d.Format()
		// Strip ANSI color codes for exact caret alignment check
		clean := stripANSI(formatted)
		lines := strings.Split(clean, "\n")
		var codeLine, caretLine string
		for _, l := range lines {
			if strings.Contains(l, "bad_var") && strings.Contains(l, "|") {
				codeLine = l
			}
			if strings.Contains(l, "^") {
				caretLine = l
			}
		}
		if codeLine == "" || caretLine == "" {
			t.Fatalf("missing codeLine or caretLine in:\n%s", clean)
		}
		codeIdx := strings.Index(codeLine, "bad_var")
		caretIdx := strings.Index(caretLine, "^~~~~~~")
		// Convert byte indices to rune indices because codeLine contains multi-byte runes before bad_var
		codeRuneIdx := len([]rune(codeLine[:codeIdx]))
		caretRuneIdx := len([]rune(caretLine[:caretIdx]))
		if codeRuneIdx != caretRuneIdx {
			t.Fatalf("caret misaligned: bad_var at rune %d, caret at rune %d\ncode : %q\ncaret: %q",
				codeRuneIdx, caretRuneIdx, codeLine, caretLine)
		}
	})

	t.Run("FormatDoesNotMutateSource", func(t *testing.T) {
		d := Diagnostic{
			Filename: "diagnostics.go",
			Source:   "",
			Line:     1,
			Col:      1,
			Kind:     "SyntaxError",
			Message:  "test",
		}
		_ = d.Format()
		if d.Source != "" {
			t.Fatalf("Format() mutated d.Source")
		}
	})

	t.Run("ExtractQuotedGuards", func(t *testing.T) {
		if got := extractQuoted("undefined variable 'foo'."); got != "foo" {
			t.Errorf("extractQuoted with trailing dot = %q, want \"foo\"", got)
		}
		if got := extractQuoted("it's an undefined variable 'bar'!"); got != "bar" {
			t.Errorf("extractQuoted after contraction = %q, want \"bar\"", got)
		}
		if got := extractQuoted("lone ' quote"); got != "" {
			t.Errorf("extractQuoted lone quote = %q, want empty", got)
		}
	})
}

func stripANSI(s string) string {
	var out strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\033' && i+1 < len(s) && s[i+1] == '[' {
			j := i + 2
			for j < len(s) && s[j] != 'm' {
				j++
			}
			i = j
			continue
		}
		out.WriteByte(s[i])
	}
	return out.String()
}
