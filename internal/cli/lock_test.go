package cli_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLockInitWritesSkeleton(t *testing.T) {
	target := filepath.Join(t.TempDir(), "scribe.lock")

	code, _, stderr := run(t, "lock", "init", "../../testdata/express", "-out", target)
	if code != 0 {
		t.Fatalf("exit = %d, stderr: %s", code, stderr)
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	text := string(data)
	for _, want := range []string{"version: 1", "operations:", "TODO", "POST /api/users"} {
		if !strings.Contains(text, want) {
			t.Errorf("skeleton missing %q:\n%s", want, text)
		}
	}
	if !strings.Contains(stderr, "need review") {
		t.Errorf("stderr should report the review count, got %q", stderr)
	}
}

func TestLockInitRefusesToClobber(t *testing.T) {
	target := filepath.Join(t.TempDir(), "scribe.lock")
	if err := os.WriteFile(target, []byte("version: 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	code, _, stderr := run(t, "lock", "init", "../../testdata/express", "-out", target)
	if code != 1 {
		t.Errorf("exit = %d, want 1", code)
	}
	if !strings.Contains(stderr, "already exists") {
		t.Errorf("stderr = %q", stderr)
	}
}

func TestLockInitForceOverwrites(t *testing.T) {
	target := filepath.Join(t.TempDir(), "scribe.lock")
	if err := os.WriteFile(target, []byte("version: 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	code, _, stderr := run(t, "lock", "init", "../../testdata/express", "-out", target, "-force")
	if code != 0 {
		t.Fatalf("exit = %d, stderr: %s", code, stderr)
	}
	data, _ := os.ReadFile(target)
	if !strings.Contains(string(data), "operations:") {
		t.Error("-force did not regenerate the file")
	}
}

// The skeleton must reflect the raw scan, not a scan that already had the
// existing lock applied, or the reviewed entries would vanish.
func TestLockInitMergesReviewedValues(t *testing.T) {
	code, stdout, stderr := run(t, "lock", "init", "../../testdata/flask", "-out", "-")
	if code != 0 {
		t.Fatalf("exit = %d, stderr: %s", code, stderr)
	}
	for _, want := range []string{"Create a catalog item", "CatalogItem", "GET /healthz"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("output lost reviewed value %q:\n%s", want, stdout)
		}
	}
}

func TestLockRequiresSubcommand(t *testing.T) {
	code, _, stderr := run(t, "lock")
	if code != 2 {
		t.Errorf("exit = %d, want 2", code)
	}
	if !strings.Contains(stderr, "missing subcommand") {
		t.Errorf("stderr = %q", stderr)
	}
}

func TestLockUnknownSubcommand(t *testing.T) {
	code, _, stderr := run(t, "lock", "frobnicate")
	if code != 2 {
		t.Errorf("exit = %d, want 2", code)
	}
	if !strings.Contains(stderr, "unknown lock subcommand") {
		t.Errorf("stderr = %q", stderr)
	}
}
