package cli_test

import (
	"strings"
	"testing"
)

func TestEmitListShowsTargets(t *testing.T) {
	code, stdout, stderr := run(t, "emit", "list")
	if code != 0 {
		t.Fatalf("exit = %d, stderr: %s", code, stderr)
	}
	for _, want := range []string{"sdk", "mock", "docs", "mcp", "test", "INSTALLED"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("listing missing %q:\n%s", want, stdout)
		}
	}
}

// -print lets users inspect or pipe the command without executing anything.
func TestEmitPrintDoesNotRun(t *testing.T) {
	code, stdout, stderr := run(t, "emit", "sdk", "-spec", "spec.yaml", "-lang", "go", "-out", "./sdk", "-print")
	if code != 0 {
		t.Fatalf("exit = %d, stderr: %s", code, stderr)
	}
	line := strings.TrimSpace(stdout)
	for _, want := range []string{"openapi-generator-cli", "-g go", "-i spec.yaml", "-o ./sdk"} {
		if !strings.Contains(line, want) {
			t.Errorf("printed command missing %q: %s", want, line)
		}
	}
}

func TestEmitUnknownTarget(t *testing.T) {
	code, _, stderr := run(t, "emit", "hologram")
	if code != 2 {
		t.Errorf("exit = %d, want 2", code)
	}
	if !strings.Contains(stderr, "unknown target") {
		t.Errorf("stderr = %q", stderr)
	}
}

func TestEmitRequiresTarget(t *testing.T) {
	code, _, stderr := run(t, "emit")
	if code != 2 {
		t.Errorf("exit = %d, want 2", code)
	}
	if !strings.Contains(stderr, "missing target") {
		t.Errorf("stderr = %q", stderr)
	}
}
