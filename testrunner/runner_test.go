package testrunner

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func captureStdout(fn func() int) (int, string) {
	orig := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		return fn(), ""
	}
	os.Stdout = w
	code := fn()
	_ = w.Close()
	os.Stdout = orig
	var buf bytes.Buffer
	_, _ = io.Copy(&buf, r)
	_ = r.Close()
	return code, buf.String()
}

func TestRunnerVerboseFlagAndCwdPreservation(t *testing.T) {
	origCwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd failed: %v", err)
	}
	defer func() { _ = os.Chdir(origCwd) }()

	workDir := t.TempDir()
	if err := os.Chdir(workDir); err != nil {
		t.Fatalf("Chdir failed: %v", err)
	}

	testFile := filepath.Join(workDir, "sample_test.bmd")
	testSrc := `
import "std/testing" as t;
describe("Runner Audit", fn() {
    test("pass_case_alpha", fn() {
        assert_eq(1 + 1, 2);
    });
});
`
	if err := os.WriteFile(testFile, []byte(testSrc), 0644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	// Non-verbose mode: individual passing test case name should NOT spam stdout,
	// while file-level pass summary IS printed.
	codeQuiet, outQuiet := captureStdout(func() int {
		return Run(RunnerOptions{Paths: []string{testFile}, Verbose: false})
	})
	if codeQuiet != 0 {
		t.Fatalf("expected exit code 0 (quiet), got %d; output:\n%s", codeQuiet, outQuiet)
	}
	if strings.Contains(outQuiet, "pass_case_alpha") {
		t.Fatalf("expected quiet mode to suppress individual passing test name, got:\n%s", outQuiet)
	}
	if !strings.Contains(outQuiet, "1/1 test case(s) passed") {
		t.Fatalf("expected quiet mode file summary, got:\n%s", outQuiet)
	}

	// Verbose mode: individual passing test case name MUST be shown.
	codeVerbose, outVerbose := captureStdout(func() int {
		return Run(RunnerOptions{Paths: []string{testFile}, Verbose: true})
	})
	if codeVerbose != 0 {
		t.Fatalf("expected exit code 0 (verbose), got %d; output:\n%s", codeVerbose, outVerbose)
	}
	if !strings.Contains(outVerbose, "pass_case_alpha") {
		t.Fatalf("expected verbose mode to print individual test case name, got:\n%s", outVerbose)
	}

	// Ensure no stale ./bramand symlink pointing to *.test was created in workDir
	if _, err := os.Lstat(filepath.Join(workDir, "bramand")); !os.IsNotExist(err) {
		t.Fatalf("expected no ./bramand symlink left in CWD after testrunner.Run, got err=%v", err)
	}

	// Ensure CWD was preserved
	afterCwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd after Run failed: %v", err)
	}
	evalWork, _ := filepath.EvalSymlinks(workDir)
	evalAfter, _ := filepath.EvalSymlinks(afterCwd)
	if evalWork != evalAfter {
		t.Fatalf("CWD mutated by testrunner: before=%s after=%s", evalWork, evalAfter)
	}
}
