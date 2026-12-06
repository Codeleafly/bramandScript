package token

import "testing"

func TestIsKeywordAndLookupIdent(t *testing.T) {
	for lit, tokType := range keywords {
		if got := LookupIdent(lit); got != tokType {
			t.Errorf("LookupIdent(%q) = %q, want %q", lit, got, tokType)
		}
		if !IsKeyword(tokType) {
			t.Errorf("IsKeyword(%q) = false, want true", tokType)
		}
	}

	nonKeywords := []TokenType{IDENT, INT, FLOAT, STRING, FORMAT_STRING, PLUS, EOF, ILLEGAL}
	for _, tokType := range nonKeywords {
		if IsKeyword(tokType) {
			t.Errorf("IsKeyword(%q) = true, want false", tokType)
		}
	}

	if got := LookupIdent("my_variable"); got != IDENT {
		t.Errorf("LookupIdent(\"my_variable\") = %q, want IDENT", got)
	}
}
