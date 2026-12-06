package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPseudonymKeyCommand(t *testing.T) {
	out := setIO(t, "")
	if err := pseudonymKeyCommand(t.Context(), []string{"gen", "-indicator", "3"}); err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSpace(out.String())
	if !strings.HasPrefix(line, "3=") || len(line) != 2+64 {
		t.Fatalf("gen wrote a line of %d characters", len(line))
	}

	file := filepath.Join(t.TempDir(), "keys")
	if err := os.WriteFile(file, []byte("# 仮名の鍵\n"+line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := pseudonymKeyCommand(t.Context(), []string{"check", "-file", file}); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.Contains(got, "keys: 1") || !strings.Contains(got, "issuing indicator: 3") || strings.Contains(got, line[2:]) {
		t.Fatalf("check wrote %q", got)
	}

	for _, args := range [][]string{nil, {"gen", "-indicator", "16"}, {"check", "-file", filepath.Join(t.TempDir(), "none")}, {"rotate"}} {
		if err := pseudonymKeyCommand(t.Context(), args); err == nil {
			t.Errorf("args %v: err = nil", args)
		}
	}
}
