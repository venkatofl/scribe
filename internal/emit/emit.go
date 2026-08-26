// Package emit runs external generators against a finished OpenAPI document.
//
// Scribe deliberately owns none of this code generation. Producing a
// trustworthy spec is the hard part; turning that spec into SDKs, mocks, and
// docs is already solved by mature, deterministic tools.
package emit

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
)

// Target describes one downstream generator.
type Target struct {
	Name    string
	Summary string
	Tool    string
	Install string

	// Probe reports whether the tool is available. The first element is the
	// executable; it is never run through a shell.
	Probe []string

	// Build returns the argv for the generator. Arguments are passed directly
	// to exec, so spec paths and language names are never shell-interpreted.
	Build func(cfg Config) []string
}

// Config carries the user's choices into a target's Build function.
type Config struct {
	Spec  string
	Out   string
	Lang  string
	Port  int
	Extra []string
}

// npx runs a published CLI without requiring a global install.
func npx(pkg string, args ...string) []string {
	return append([]string{"npx", "--yes", pkg}, args...)
}

var targets = map[string]Target{
	"sdk": {
		Name:    "sdk",
		Summary: "Generate a client SDK with openapi-generator",
		Tool:    "npx @openapitools/openapi-generator-cli",
		Install: "requires Node.js and Java; see https://openapi-generator.tech",
		Probe:   []string{"npx", "--version"},
		Build: func(cfg Config) []string {
			return npx("@openapitools/openapi-generator-cli", "generate",
				"-i", cfg.Spec, "-g", cfg.Lang, "-o", cfg.Out)
		},
	},
	"mock": {
		Name:    "mock",
		Summary: "Serve a mock API from the spec with Prism",
		Tool:    "npx @stoplight/prism-cli",
		Install: "requires Node.js; see https://stoplight.io/open-source/prism",
		Probe:   []string{"npx", "--version"},
		Build: func(cfg Config) []string {
			return npx("@stoplight/prism-cli", "mock", cfg.Spec, "--port", fmt.Sprint(cfg.Port))
		},
	},
	"docs": {
		Name:    "docs",
		Summary: "Build a static documentation site with Scalar",
		Tool:    "npx @scalar/cli",
		Install: "requires Node.js; see https://github.com/scalar/scalar",
		Probe:   []string{"npx", "--version"},
		Build: func(cfg Config) []string {
			return npx("@scalar/cli", "document", "serve", cfg.Spec, "--port", fmt.Sprint(cfg.Port))
		},
	},
	"test": {
		Name:    "test",
		Summary: "Fuzz a running API against the spec with Schemathesis",
		Tool:    "schemathesis",
		Install: "pip install schemathesis",
		Probe:   []string{"schemathesis", "--version"},
		Build: func(cfg Config) []string {
			return append([]string{"schemathesis", "run", cfg.Spec}, cfg.Extra...)
		},
	},
	"mcp": {
		Name:    "mcp",
		Summary: "Generate an MCP server so agents can call the API",
		Tool:    "npx openapi-mcp-generator",
		Install: "requires Node.js; see https://github.com/harsha-iiiv/openapi-mcp-generator",
		Probe:   []string{"npx", "--version"},
		Build: func(cfg Config) []string {
			return npx("openapi-mcp-generator", "--input", cfg.Spec, "--output", cfg.Out)
		},
	},
}

// Targets returns every known target, sorted by name.
func Targets() []Target {
	out := make([]Target, 0, len(targets))
	for _, t := range targets {
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Lookup finds a target by name.
func Lookup(name string) (Target, error) {
	t, ok := targets[name]
	if !ok {
		var names []string
		for _, t := range Targets() {
			names = append(names, t.Name)
		}
		return Target{}, fmt.Errorf("unknown target %q (want one of: %s)", name, strings.Join(names, ", "))
	}
	return t, nil
}

// Command renders the argv a target would run, without running it.
func (t Target) Command(cfg Config) []string { return t.Build(cfg) }

// Available reports whether the target's tool can be found on this machine.
func (t Target) Available() bool {
	if len(t.Probe) == 0 {
		return true
	}
	_, err := exec.LookPath(t.Probe[0])
	return err == nil
}

// Run executes the generator, streaming its output through.
func (t Target) Run(ctx context.Context, cfg Config, stdout, stderr *os.File) error {
	if !t.Available() {
		return fmt.Errorf("%s is not installed (%s)", t.Probe[0], t.Install)
	}
	if _, err := os.Stat(cfg.Spec); err != nil {
		return fmt.Errorf("spec %s not found; run \"scribe scan -out %s\" first", cfg.Spec, cfg.Spec)
	}

	argv := t.Build(cfg)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.Stdin = nil

	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s failed: %w", argv[0], err)
	}
	return nil
}
