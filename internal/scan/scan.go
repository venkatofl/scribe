// Package scan orchestrates deterministic extraction across every registered
// framework and merges the results into a single API description.
package scan

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"

	"github.com/venkatofl/scribe/internal/enrich"
	"github.com/venkatofl/scribe/internal/extract"
	"github.com/venkatofl/scribe/internal/ir"
	"github.com/venkatofl/scribe/internal/lock"
	"github.com/venkatofl/scribe/internal/traffic"

	// Framework extractors register themselves on import.
	_ "github.com/venkatofl/scribe/internal/extract/express"
	_ "github.com/venkatofl/scribe/internal/extract/fastapi"
	_ "github.com/venkatofl/scribe/internal/extract/flask"
	_ "github.com/venkatofl/scribe/internal/extract/golang"
	_ "github.com/venkatofl/scribe/internal/extract/nestjs"
	_ "github.com/venkatofl/scribe/internal/extract/spring"
)

// Options configures a scan.
type Options struct {
	Root       string
	Title      string
	Version    string
	Skips      []string
	Frameworks []string // empty means auto-detect

	// LockPath points at a scribe.lock file of human corrections. A missing
	// file is not an error.
	LockPath string

	// NoLock skips applying scribe.lock, so callers can inspect the raw scan.
	NoLock bool

	// Model, when set, enables the documentation enrichment stage.
	Model    enrich.Model
	DocsRoot string
	Enrich   enrich.Options

	// TrafficPath points at a HAR file or a directory of them. When set, the
	// observation stage runs after enrichment.
	TrafficPath string
	Traffic     traffic.ReconcileOptions
}

// Report is the outcome of a scan, including which frameworks were used.
type Report struct {
	API         *ir.API
	Frameworks  []string
	FilesRead   int
	DocSections int
	Enriched    int
	LockApplied bool
	Traffic     *traffic.Result
}

// Run performs deterministic extraction over the source tree at opts.Root.
func Run(ctx context.Context, opts Options) (*Report, error) {
	api := &ir.API{
		Title:      orDefault(opts.Title, "Scanned API"),
		Version:    orDefault(opts.Version, "0.0.0"),
		Components: map[string]*ir.Schema{},
	}
	report := &Report{API: api}

	want := map[string]bool{}
	for _, f := range opts.Frameworks {
		want[f] = true
	}

	seenFiles := map[string]bool{}
	for _, ex := range extract.Registered() {
		if len(want) > 0 && !want[ex.Name()] {
			continue
		}
		files, err := extract.Load(opts.Root, ex.Extensions(), extract.LoadOptions{Skips: opts.Skips})
		if err != nil {
			return nil, fmt.Errorf("load sources for %s: %w", ex.Name(), err)
		}
		if len(files) == 0 {
			continue
		}
		// With an explicit framework list the user overrides detection.
		if len(want) == 0 && ex.Detect(files) < 0.5 {
			continue
		}
		for _, f := range files {
			seenFiles[f.Path] = true
		}

		res, err := ex.Extract(ctx, files)
		if err != nil {
			return nil, fmt.Errorf("extract %s: %w", ex.Name(), err)
		}
		report.Frameworks = append(report.Frameworks, ex.Name())
		merge(api, res)
	}

	report.FilesRead = len(seenFiles)
	dedupe(api)
	resolveRefs(api)
	api.Sort()
	sort.Strings(report.Frameworks)

	if err := runEnrichment(ctx, opts, report); err != nil {
		return nil, err
	}
	if err := runTraffic(opts, report); err != nil {
		return nil, err
	}
	if err := applyLock(opts, report); err != nil {
		return nil, err
	}
	return report, nil
}

// runTraffic folds observed exchanges in after docs but before human overrides,
// matching the source precedence in ir.Source.
func runTraffic(opts Options, report *Report) error {
	if opts.TrafficPath == "" {
		return nil
	}
	exchanges, err := traffic.Load(opts.TrafficPath)
	if err != nil {
		return err
	}
	if len(exchanges) == 0 {
		report.API.Findings = append(report.API.Findings, ir.Finding{
			Kind: "no_traffic", Severity: ir.SeverityWarn,
			Message: fmt.Sprintf("no exchanges found in %s", opts.TrafficPath),
		})
		return nil
	}

	res := traffic.Reconcile(report.API, exchanges, opts.Traffic)
	report.Traffic = res
	report.API.Findings = append(report.API.Findings, res.Findings...)
	return nil
}

// runEnrichment layers documentation-derived meaning onto the scanned API.
func runEnrichment(ctx context.Context, opts Options, report *Report) error {
	if opts.Model == nil {
		return nil
	}
	docsRoot := opts.DocsRoot
	if docsRoot == "" {
		docsRoot = opts.Root
	}
	sections, err := enrich.LoadDocs(docsRoot, opts.Skips)
	if err != nil {
		return fmt.Errorf("load docs: %w", err)
	}
	report.DocSections = len(sections)
	if len(sections) == 0 {
		report.API.Findings = append(report.API.Findings, ir.Finding{
			Kind: "no_docs", Severity: ir.SeverityWarn,
			Message: fmt.Sprintf("enrichment requested but no documentation was found under %s", docsRoot),
		})
		return nil
	}

	res, err := enrich.Run(ctx, opts.Model, report.API, sections, opts.Enrich)
	if err != nil {
		return fmt.Errorf("enrich: %w", err)
	}
	report.Enriched = res.Enriched
	report.API.Findings = append(report.API.Findings, res.Findings...)
	return nil
}

// applyLock overlays reviewed corrections, which outrank every other source.
func applyLock(opts Options, report *Report) error {
	if opts.NoLock {
		return nil
	}
	path := opts.LockPath
	if path == "" {
		path = filepath.Join(opts.Root, lock.DefaultName)
	}
	f, err := lock.Load(path)
	if err != nil {
		return err
	}
	if len(f.Operations) == 0 && len(f.Models) == 0 && len(f.Ignore) == 0 {
		return nil
	}
	f.Apply(report.API, filepath.Base(path))
	report.LockApplied = true
	return nil
}

func merge(api *ir.API, res *extract.Result) {
	api.Operations = append(api.Operations, res.Operations...)
	api.Findings = append(api.Findings, res.Findings...)
	for name, s := range res.Schemas {
		if _, exists := api.Components[name]; exists {
			api.Findings = append(api.Findings, ir.Finding{
				Kind: "duplicate_model", Severity: ir.SeverityInfo,
				Message: fmt.Sprintf("model %q is defined more than once; keeping the first definition", name),
			})
			continue
		}
		api.Components[name] = s
	}
}

// dedupe collapses operations registered at the same method and path.
func dedupe(api *ir.API) {
	seen := map[string]int{}
	var kept []ir.Operation
	for _, op := range api.Operations {
		key := op.Key()
		if idx, ok := seen[key]; ok {
			kept[idx].From = append(kept[idx].From, op.From...)
			api.Findings = append(api.Findings, ir.Finding{
				Kind: "duplicate_route", Severity: ir.SeverityWarn, Operation: key,
				Message: "route is registered more than once; the first registration wins at runtime",
				At:      firstProvenance(op.From),
			})
			continue
		}
		seen[key] = len(kept)
		kept = append(kept, op)
	}
	api.Operations = kept
}

// resolveRefs reports schema references that point at models we never found.
func resolveRefs(api *ir.API) {
	var check func(op *ir.Operation, s *ir.Schema)
	check = func(op *ir.Operation, s *ir.Schema) {
		if s == nil {
			return
		}
		if s.Ref != "" {
			if _, ok := api.Components[s.Ref]; !ok {
				api.Findings = append(api.Findings, ir.Finding{
					Kind: "unresolved_model", Severity: ir.SeverityWarn, Operation: op.Key(),
					Message: fmt.Sprintf("model %q is referenced but was not found in the scanned source", s.Ref),
					At:      firstProvenance(s.From),
				})
			}
			return
		}
		check(op, s.Items)
		for _, p := range s.Properties {
			check(op, p)
		}
	}

	for i := range api.Operations {
		op := &api.Operations[i]
		check(op, op.RequestBody)
		for _, r := range op.Responses {
			check(op, r.Schema)
		}
		for _, p := range op.Params {
			check(op, p.Schema)
		}
	}
}

func firstProvenance(ps []ir.Provenance) ir.Provenance {
	if len(ps) == 0 {
		return ir.Provenance{}
	}
	return ps[0]
}

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}
