package formatter

import (
	"strings"
	"testing"
)

func TestFormatBasic(t *testing.T) {
	input := `
fn add(a,b){
let x=a+b;
return x;
}
`
	expected := `fn add(a, b) {
    let x = a + b;
    return x;
}
`
	formatted, err := Format(input)
	if err != nil {
		t.Fatalf("Format error: %s", err)
	}

	if strings.TrimSpace(formatted) != strings.TrimSpace(expected) {
		t.Errorf("Format mismatch.\nGot:\n%s\nWant:\n%s", formatted, expected)
	}
}

func TestFormatConditionalsAndComments(t *testing.T) {
	input := `
// This is a test function
fn check(x){
if(x>10){
// Greater branch
return true;
}else{
return false;
}
}
`
	formatted, err := Format(input)
	if err != nil {
		t.Fatalf("Format error: %s", err)
	}

	if !strings.Contains(formatted, "    if (x > 10) {") {
		t.Errorf("Expected formatted if statement with spacing, got:\n%s", formatted)
	}
	if !strings.Contains(formatted, "// Greater branch") {
		t.Errorf("Expected comments preserved, got:\n%s", formatted)
	}
}

func TestFormatParenBracketSpaces(t *testing.T) {
	input := `println( add( x, y ) )`
	expected := `println(add(x, y))`
	formatted, err := Format(input)
	if err != nil {
		t.Fatalf("Format error: %s", err)
	}
	if strings.TrimSpace(formatted) != strings.TrimSpace(expected) {
		t.Errorf("Format mismatch. Got %q, want %q", formatted, expected)
	}
}

func TestFormatCompoundAndBitwiseOperators(t *testing.T) {
	input := "let a = 1<<3;\nlet b = 16>>2;\nlet c = 2**8;\nlet d = [1, 2]|>sum();\nlet e = a&b|c^d;"
	expected := "let a = 1 << 3;\nlet b = 16 >> 2;\nlet c = 2 ** 8;\nlet d = [1, 2] |> sum();\nlet e = a & b | c ^ d;"
	formatted, err := Format(input)
	if err != nil {
		t.Fatalf("Format error: %s", err)
	}
	if strings.TrimSpace(formatted) != strings.TrimSpace(expected) {
		t.Errorf("Format mismatch.\nGot:\n%s\nWant:\n%s", formatted, expected)
	}
}

func TestFormatEscapedBackslashInStrings(t *testing.T) {
	input := `let SPINNER = ["-", "\\", "|", "/"];
let other = "normal";`
	expected := `let SPINNER = ["-", "\\", "|", "/"];
let other = "normal";
`
	formatted, err := Format(input)
	if err != nil {
		t.Fatalf("Format error: %s", err)
	}
	if formatted != expected {
		t.Errorf("Format mismatch.\nGot:\n%s\nWant:\n%s", formatted, expected)
	}
}

func TestFormatEnterpriseOperators(t *testing.T) {
	input := `a??=10;
let x = a??b;
let y = cond?1:2;
let z = obj?.prop;
`
	expected := `a ??= 10;
let x = a ?? b;
let y = cond ? 1 : 2;
let z = obj?.prop;
`
	formatted, err := Format(input)
	if err != nil {
		t.Fatalf("Format error: %s", err)
	}
	if formatted != expected {
		t.Errorf("Format mismatch.\nGot:\n%s\nWant:\n%s", formatted, expected)
	}
}

func TestFormatRegressionEdgeCases(t *testing.T) {
	input := `let s = "if(x)";
wait_for(a);
let b = arr[1:3];
let b2 = arr[1:4:2];
let c = x?;
let c2 = err()?;
let t = cond?1:2;
`
	expected := `let s = "if(x)";
wait_for(a);
let b = arr[1:3];
let b2 = arr[1:4:2];
let c = x?;
let c2 = err()?;
let t = cond ? 1 : 2;
`
	formatted, err := Format(input)
	if err != nil {
		t.Fatalf("Format error: %s", err)
	}
	if formatted != expected {
		t.Errorf("Formatter regression mismatch.\nGot:\n%s\nWant:\n%s", formatted, expected)
	}

	diff := formatLineDiff("sample.bmd", "let x=1\n", "let x = 1\n")
	if !strings.Contains(diff, "--- a/sample.bmd") || !strings.Contains(diff, "+ let x = 1") {
		t.Errorf("Expected unified diff output, got:\n%s", diff)
	}
}

func TestFormatAuditEdgeCases(t *testing.T) {
	t.Run("PostfixTryInsideTernaryAndOptionalCall", func(t *testing.T) {
		input := "let a=cond?foo()?:bar;\nlet b=x()?.y;\nlet c=cond?a()?-1:99;\nlet d=(a==1)?-1:1;\nlet e=a()?-1;\nlet f=cond?b?-1:1:99;\n"
		expected := "let a = cond ? foo()? : bar;\nlet b = x()?.y;\nlet c = cond ? a()? - 1 : 99;\nlet d = (a == 1) ? -1 : 1;\nlet e = a()? - 1;\nlet f = cond ? b ? -1 : 1 : 99;\n"
		got, err := Format(input)
		if err != nil {
			t.Fatalf("Format error: %s", err)
		}
		if got != expected {
			t.Errorf("got:\n%s\nwant:\n%s", got, expected)
		}
	})

	t.Run("MultilineStringsAndFStringsPreserved", func(t *testing.T) {
		input := "let s=\"line 1\n  keep indent\n\n  let a=1+2\";\nlet f=f\"hi\n{1+2}\nend\";\n"
		expected := "let s = \"line 1\n  keep indent\n\n  let a=1+2\";\nlet f = f\"hi\n{1+2}\nend\";\n"
		got, err := Format(input)
		if err != nil {
			t.Fatalf("Format error: %s", err)
		}
		if got != expected {
			t.Errorf("got:\n%q\nwant:\n%q", got, expected)
		}
	})

	t.Run("NestedFStringsAndBackticks", func(t *testing.T) {
		input := "let x=f\"outer {name??\"anon\"} {`inner ${\"q\"}`}\";\n"
		expected := "let x = f\"outer {name??\"anon\"} {`inner ${\"q\"}`}\";\n"
		got, err := Format(input)
		if err != nil {
			t.Fatalf("Format error: %s", err)
		}
		if got != expected {
			t.Errorf("got:\n%s\nwant:\n%s", got, expected)
		}
	})

	t.Run("MidlineBlockCommentsAndScientificNotation", func(t *testing.T) {
		input := "let x=/* a*b */1+2;\nlet y=1e-5+2.5e+2;\n/* c */let z=3-1;\n"
		expected := "let x = /* a*b */ 1 + 2;\nlet y = 1e-5 + 2.5e+2;\n/* c */ let z = 3 - 1;\n"
		got, err := Format(input)
		if err != nil {
			t.Fatalf("Format error: %s", err)
		}
		if got != expected {
			t.Errorf("got:\n%s\nwant:\n%s", got, expected)
		}
	})

	t.Run("UnaryVsBinaryMinus", func(t *testing.T) {
		input := "let a=-5;\nlet b=a-1;\nlet c=foo(-1,a-b);\nreturn -1;\nlet d=(a+1)-2;\n"
		expected := "let a = -5;\nlet b = a - 1;\nlet c = foo(-1, a - b);\nreturn -1;\nlet d = (a + 1) - 2;\n"
		got, err := Format(input)
		if err != nil {
			t.Fatalf("Format error: %s", err)
		}
		if got != expected {
			t.Errorf("got:\n%s\nwant:\n%s", got, expected)
		}
	})

	t.Run("TryCatchFinallyAndMethodKeywordSpacing", func(t *testing.T) {
		input := "try{\nfoo();\n}catch(e){\nobj.match(e);\n}finally{\nbar();\n}\n"
		expected := "try {\n    foo();\n} catch (e) {\n    obj.match(e);\n} finally {\n    bar();\n}\n"
		got, err := Format(input)
		if err != nil {
			t.Fatalf("Format error: %s", err)
		}
		if got != expected {
			t.Errorf("got:\n%s\nwant:\n%s", got, expected)
		}
	})

	t.Run("MultilineTernary", func(t *testing.T) {
		input := "let x = cond ?\n1 :\n2;\nlet y = cond\n? a\n: b;\n"
		expected := "let x = cond ?\n1 :\n2;\nlet y = cond\n? a\n: b;\n"
		got, err := Format(input)
		if err != nil {
			t.Fatalf("Format error: %s", err)
		}
		if got != expected {
			t.Errorf("got:\n%s\nwant:\n%s", got, expected)
		}
	})
}
