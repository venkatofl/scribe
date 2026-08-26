package emit_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/venkatofl/scribe/internal/emit"
)

func TestLookupRejectsUnknownTarget(t *testing.T) {
	_, err := emit.Lookup("hologram")
	if err == nil {
		t.Fatal("expected an error for an unknown target")
	}
	if !strings.Contains(err.Error(), "sdk") {
		t.Errorf("error should list the valid targets, got %q", err)
	}
}

func TestTargetsAreSortedAndComplete(t *testing.T) {
	var names []string
	for _, tt := range emit.Targets() {
		names = append(names, tt.Name)
	}
	want := []string{"docs", "mcp", "mock", "sdk", "test"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Errorf("targets = %v, want %v", names, want)
	}
}

func TestSDKCommandPassesLanguageAndPaths(t *testing.T) {
	target, err := emit.Lookup("sdk")
	if err != nil {
		t.Fatal(err)
	}
	argv := target.Command(emit.Config{Spec: "openapi.yaml", Out: "./sdk", Lang: "python"})

	joined := strings.Join(argv, " ")
	for _, want := range []string{"generate", "-i openapi.yaml", "-g python", "-o ./sdk"} {
		if !strings.Contains(joined, want) {
			t.Errorf("command %q missing %q", joined, want)
		}
	}
}

// Arguments go straight to exec, so shell metacharacters must survive intact as
// a single argument rather than being interpreted.
func TestCommandArgumentsAreNotShellInterpreted(t *testing.T) {
	target, _ := emit.Lookup("sdk")
	nasty := "spec.yaml; rm -rf /"
	argv := target.Command(emit.Config{Spec: nasty, Out: "./out", Lang: "go"})

	var found bool
	for _, a := range argv {
		if a == nasty {
			found = true
		}
		if a == "sh" || a == "-c" || a == "bash" {
			t.Fatalf("command must not be routed through a shell: %v", argv)
		}
	}
	if !found {
		t.Errorf("spec path was split or mangled: %v", argv)
	}
}

func TestServingTargetsCarryThePort(t *testing.T) {
	for _, name := range []string{"mock", "docs"} {
		target, _ := emit.Lookup(name)
		argv := target.Command(emit.Config{Spec: "openapi.yaml", Port: 9999})
		if !strings.Contains(strings.Join(argv, " "), "9999") {
			t.Errorf("%s command ignored the port: %v", name, argv)
		}
	}
}

func TestRunFailsClearlyWhenSpecIsMissing(t *testing.T) {
	target, _ := emit.Lookup("sdk")
	if !target.Available() {
		t.Skip("npx is not installed on this machine")
	}
	missing := filepath.Join(t.TempDir(), "nope.yaml")

	err := target.Run(context.Background(), emit.Config{Spec: missing, Out: t.TempDir(), Lang: "go"}, os.Stdout, os.Stderr)
	if err == nil {
		t.Fatal("expected an error for a missing spec")
	}
	if !strings.Contains(err.Error(), "scribe scan") {
		t.Errorf("error should point at the fix, got %q", err)
	}
}

func TestUnavailableToolReportsInstallHint(t *testing.T) {
	target, _ := emit.Lookup("test")
	if target.Available() {
		t.Skip("schemathesis is installed on this machine")
	}
	spec := filepath.Join(t.TempDir(), "openapi.yaml")
	os.WriteFile(spec, []byte("openapi: 3.1.0\n"), 0o644)

	err := target.Run(context.Background(), emit.Config{Spec: spec}, os.Stdout, os.Stderr)
	if err == nil || !strings.Contains(err.Error(), "pip install") {
		t.Errorf("error should include the install hint, got %v", err)
	}
}
