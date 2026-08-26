// Package extract defines the deterministic (AST-only) extraction stage.
// No language model participates here: everything produced carries a citation
// to a real line of source code.
package extract

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/venkatofl/scribe/internal/ir"
)

// Result is what a single framework extractor produces from a source tree.
type Result struct {
	Framework  string
	Operations []ir.Operation
	Schemas    map[string]*ir.Schema
	Findings   []ir.Finding
}

// Extractor parses one framework's routing conventions.
type Extractor interface {
	// Name is the framework identifier, e.g. "fastapi".
	Name() string
	// Extensions lists the file suffixes this extractor can parse.
	Extensions() []string
	// Detect reports how strongly the given files suggest this framework is in use.
	Detect(files []File) float64
	// Extract walks the files and returns operations with provenance.
	Extract(ctx context.Context, files []File) (*Result, error)
}

// File is a source file loaded into memory for parsing.
type File struct {
	Path string // path relative to the scan root
	Abs  string
	Src  []byte
}

var registry []Extractor

// Register adds an extractor to the global registry. Called from framework
// packages' init functions.
func Register(e Extractor) { registry = append(registry, e) }

// Registered returns all known extractors.
func Registered() []Extractor { return registry }

// defaultSkips are directories that never contain first-party source.
var defaultSkips = []string{
	".git", "node_modules", "vendor", "dist", "build", "out", "target",
	"__pycache__", ".venv", "venv", "env", ".tox", ".mypy_cache", ".pytest_cache",
	".next", ".nuxt", "coverage", ".idea", ".vscode", "site-packages",
}

// LoadOptions controls source discovery.
type LoadOptions struct {
	Skips       []string
	MaxFileSize int64
}

// Load walks root and returns every source file matching one of exts.
func Load(root string, exts []string, opts LoadOptions) ([]File, error) {
	if opts.MaxFileSize == 0 {
		opts.MaxFileSize = 2 << 20 // 2 MiB; anything larger is generated or vendored
	}
	skips := map[string]bool{}
	for _, s := range append(append([]string{}, defaultSkips...), opts.Skips...) {
		if s != "" {
			skips[s] = true
		}
	}
	extSet := map[string]bool{}
	for _, e := range exts {
		extSet[e] = true
	}

	var files []File
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // unreadable paths are skipped, not fatal
		}
		name := d.Name()
		if d.IsDir() {
			if path != root && (skips[name] || strings.HasPrefix(name, ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !extSet[filepath.Ext(name)] {
			return nil
		}
		if strings.HasSuffix(name, ".d.ts") || strings.Contains(name, ".min.") {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() > opts.MaxFileSize {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			rel = path
		}
		files = append(files, File{Path: filepath.ToSlash(rel), Abs: path, Src: src})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return files, nil
}

// Contains reports whether any file's source includes the given marker.
// Extractors use this for cheap framework detection before parsing.
func Contains(files []File, marker string) bool {
	for _, f := range files {
		if strings.Contains(string(f.Src), marker) {
			return true
		}
	}
	return false
}
