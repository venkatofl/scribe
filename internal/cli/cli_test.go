package cli_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/venkatofl/scribe/internal/cli"
)

func run(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errBuf bytes.Buffer
	code = cli.Run(context.Background(), args, &out, &errBuf)
	return code, out.String(), errBuf.String()
}

// writeBaseline scans a fixture into a spec file inside a temp dir.
func writeBaseline(t *testing.T, fixture string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "openapi.yaml")
	code, _, stderr := run(t, "scan", fixture, "-out", path, "-quiet")
	if code != 0 {
		t.Fatalf("scan failed (%d): %s", code, stderr)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("baseline not written: %v", err)
	}
	return path
}

// Flags after the positional path must still be parsed; the stdlib flag package
// stops at the first non-flag argument without help.
func TestScanParsesFlagsAfterPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "spec.yaml")
	code, stdout, stderr := run(t, "scan", "../../testdata/fastapi", "-out", path, "-quiet")

	if code != 0 {
		t.Fatalf("exit = %d, stderr: %s", code, stderr)
	}
	if stdout != "" {
		t.Errorf("stdout should be empty when -out names a file, got %q", stdout)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read spec: %v", err)
	}
	if !strings.Contains(string(data), "openapi: 3.1.0") {
		t.Errorf("expected YAML output, got: %s", first(string(data), 80))
	}
}

func TestScanUnknownFrameworkFails(t *testing.T) {
	code, _, stderr := run(t, "scan", t.TempDir())
	if code != 1 {
		t.Errorf("exit = %d, want 1", code)
	}
	if !strings.Contains(stderr, "no supported framework") {
		t.Errorf("stderr = %q, want a framework detection error", stderr)
	}
}

func TestDiffAgreesWithItsOwnBaseline(t *testing.T) {
	baseline := writeBaseline(t, "../../testdata/fastapi")

	code, stdout, stderr := run(t, "diff", "../../testdata/fastapi", "-baseline", baseline)
	if code != 0 {
		t.Fatalf("exit = %d, want 0; stderr: %s", code, stderr)
	}
	if !strings.Contains(stdout, "spec and code agree") {
		t.Errorf("stdout = %q, want agreement", stdout)
	}
}

func TestDiffExitsThreeOnBreakingChange(t *testing.T) {
	baseline := writeBaseline(t, "../../testdata/fastapi")

	code, stdout, _ := run(t, "diff", "../../testdata/fastapi_v2", "-baseline", baseline)
	if code != 3 {
		t.Fatalf("exit = %d, want 3", code)
	}
	if !strings.Contains(stdout, "BREAKING") {
		t.Errorf("stdout = %q, want a BREAKING section", stdout)
	}
}

func TestDiffFailOnNoneAlwaysSucceeds(t *testing.T) {
	baseline := writeBaseline(t, "../../testdata/fastapi")

	code, _, _ := run(t, "diff", "../../testdata/fastapi_v2", "-baseline", baseline, "-fail-on", "none")
	if code != 0 {
		t.Errorf("exit = %d, want 0 with -fail-on none", code)
	}
}

func TestDiffFailOnAnyCatchesAdditiveChanges(t *testing.T) {
	baseline := writeBaseline(t, "../../testdata/fastapi")

	code, _, _ := run(t, "diff", "../../testdata/fastapi_v2", "-baseline", baseline, "-fail-on", "any")
	if code != 3 {
		t.Errorf("exit = %d, want 3 with -fail-on any", code)
	}
}

func TestDiffJSONFormat(t *testing.T) {
	baseline := writeBaseline(t, "../../testdata/fastapi")

	_, stdout, _ := run(t, "diff", "../../testdata/fastapi_v2", "-baseline", baseline, "-format", "json")
	for _, want := range []string{`"class": "breaking"`, `"kind": "removed_operation"`} {
		if !strings.Contains(stdout, want) {
			t.Errorf("json output missing %s; got: %s", want, first(stdout, 200))
		}
	}
}

func TestDiffRequiresBaseline(t *testing.T) {
	code, _, stderr := run(t, "diff", "../../testdata/fastapi")
	if code != 2 {
		t.Errorf("exit = %d, want 2", code)
	}
	if !strings.Contains(stderr, "-baseline is required") {
		t.Errorf("stderr = %q", stderr)
	}
}

func TestUnknownCommandExitsTwo(t *testing.T) {
	code, _, stderr := run(t, "frobnicate")
	if code != 2 {
		t.Errorf("exit = %d, want 2", code)
	}
	if !strings.Contains(stderr, "unknown command") {
		t.Errorf("stderr = %q", stderr)
	}
}

func first(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
