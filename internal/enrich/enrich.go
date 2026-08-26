package enrich

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/venkatofl/scribe/internal/ir"
)

// Section is one heading-delimited chunk of documentation.
type Section struct {
	Title string
	Body  string
	File  string
	Line  int
}

var docExts = map[string]bool{".md": true, ".mdx": true, ".markdown": true, ".txt": true}

// LoadDocs reads Markdown-ish files under root and splits them into sections.
func LoadDocs(root string, skips []string) ([]Section, error) {
	skip := map[string]bool{"node_modules": true, ".git": true, "vendor": true, "dist": true, "build": true}
	for _, s := range skips {
		skip[s] = true
	}

	var sections []Section
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if path != root && (skip[d.Name()] || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !docExts[strings.ToLower(filepath.Ext(d.Name()))] {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			rel = path
		}
		sections = append(sections, splitSections(string(data), filepath.ToSlash(rel))...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return sections, nil
}

// splitSections breaks a document at Markdown headings.
func splitSections(text, file string) []Section {
	lines := strings.Split(text, "\n")
	var out []Section
	cur := Section{File: file, Line: 1}
	var body strings.Builder

	flush := func(endLine int) {
		content := strings.TrimSpace(body.String())
		if content != "" || cur.Title != "" {
			cur.Body = content
			out = append(out, cur)
		}
		body.Reset()
		_ = endLine
	}

	for i, line := range lines {
		if strings.HasPrefix(line, "#") {
			flush(i)
			cur = Section{Title: strings.TrimSpace(strings.TrimLeft(line, "# ")), File: file, Line: i + 1}
			continue
		}
		body.WriteString(line)
		body.WriteString("\n")
	}
	flush(len(lines))
	return out
}

// Options configures an enrichment run.
type Options struct {
	// MaxSections caps how many doc chunks are shown to the model per operation.
	MaxSections int
	// MinScore is the lowest match score a section may have to be considered.
	MinScore int
}

// Result reports what enrichment changed.
type Result struct {
	Enriched int
	Skipped  int
	Findings []ir.Finding
}

// Run annotates operations in api using documentation sections. Operations with
// no matching documentation are left untouched.
func Run(ctx context.Context, model Model, api *ir.API, sections []Section, opts Options) (*Result, error) {
	if opts.MaxSections <= 0 {
		opts.MaxSections = 2
	}
	if opts.MinScore <= 0 {
		opts.MinScore = 2
	}
	res := &Result{}

	for i := range api.Operations {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		op := &api.Operations[i]
		matches := match(op, sections, opts)
		if len(matches) == 0 {
			res.Skipped++
			res.Findings = append(res.Findings, ir.Finding{
				Kind: "undocumented_operation", Severity: ir.SeverityInfo, Operation: op.Key(),
				Message: "no documentation section matched this operation",
			})
			continue
		}

		raw, err := model.Complete(ctx, systemPrompt, userPrompt(op, matches))
		if err != nil {
			res.Findings = append(res.Findings, ir.Finding{
				Kind: "enrichment_failed", Severity: ir.SeverityWarn, Operation: op.Key(),
				Message: fmt.Sprintf("model call failed: %v", err),
			})
			continue
		}

		ann, err := parseAnnotation(raw)
		if err != nil {
			res.Findings = append(res.Findings, ir.Finding{
				Kind: "enrichment_unparseable", Severity: ir.SeverityWarn, Operation: op.Key(),
				Message: fmt.Sprintf("model returned unusable JSON: %v", err),
			})
			continue
		}

		prov := ir.Provenance{
			Source: ir.SourceDoc, File: matches[0].File, Line: matches[0].Line,
			Detail: "enriched from docs by " + model.Name(),
		}
		if apply(op, ann, prov) {
			res.Enriched++
		}
	}
	return res, nil
}

// match scores documentation sections against an operation. Scoring is
// deterministic and text-based; the model never chooses its own context.
func match(op *ir.Operation, sections []Section, opts Options) []Section {
	type scored struct {
		s Section
		n int
	}
	literal := strings.ToLower(stripTemplate(op.Path))
	method := strings.ToLower(op.Method)

	var all []scored
	for _, s := range sections {
		hay := strings.ToLower(s.Title + "\n" + s.Body)
		n := 0
		if literal != "" && strings.Contains(hay, literal) {
			n += 3
		}
		if strings.Contains(strings.ToLower(s.Title), literal) && literal != "" {
			n += 2
		}
		if strings.Contains(hay, method+" "+literal) {
			n += 3
		}
		if op.OperationID != "" && strings.Contains(hay, strings.ToLower(op.OperationID)) {
			n += 2
		}
		if n > 0 && strings.Contains(hay, method) {
			n++
		}
		if n >= opts.MinScore {
			all = append(all, scored{s, n})
		}
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].n > all[j].n })
	if len(all) > opts.MaxSections {
		all = all[:opts.MaxSections]
	}
	out := make([]Section, 0, len(all))
	for _, a := range all {
		out = append(out, a.s)
	}
	return out
}

// stripTemplate reduces "/users/{id}/orders" to "/users/" for loose matching.
func stripTemplate(path string) string {
	if i := strings.Index(path, "{"); i >= 0 {
		return strings.TrimSuffix(path[:i], "/")
	}
	return path
}

const systemPrompt = `You are documenting an existing HTTP API.

You will receive one operation that has ALREADY been extracted from source code,
plus excerpts of human-written documentation.

Your ONLY job is to describe what is already there. Follow these rules exactly:
- Never invent parameters, responses, or endpoints. Only describe the ones given.
- If the documentation does not explain something, omit that key entirely.
- Do not repeat the path or method in the summary.
- Keep "summary" under 12 words, in the imperative mood.

Respond with a single JSON object using only these keys:
{
  "summary": string,
  "description": string,
  "tags": [string],
  "deprecated": boolean,
  "params": { "<existing param name>": { "description": string, "example": string } },
  "responses": { "<existing status code>": { "description": string } }
}`

func userPrompt(op *ir.Operation, sections []Section) string {
	var b strings.Builder
	fmt.Fprintf(&b, "OPERATION: %s %s\n", op.Method, op.Path)
	if op.OperationID != "" {
		fmt.Fprintf(&b, "handler: %s\n", op.OperationID)
	}
	if len(op.Params) > 0 {
		b.WriteString("parameters (do not add to this list):\n")
		for _, p := range op.Params {
			fmt.Fprintf(&b, "  - %s (in: %s, required: %t)\n", p.Name, p.In, p.Required)
		}
	}
	if len(op.Responses) > 0 {
		b.WriteString("responses (do not add to this list):\n")
		for _, r := range op.Responses {
			fmt.Fprintf(&b, "  - %d\n", r.Status)
		}
	}
	b.WriteString("\nDOCUMENTATION EXCERPTS:\n")
	for _, s := range sections {
		fmt.Fprintf(&b, "\n--- %s (%s:%d) ---\n%s\n", s.Title, s.File, s.Line, truncate(s.Body, 2000))
	}
	return b.String()
}

// annotation mirrors the JSON contract in systemPrompt.
type annotation struct {
	Summary     string   `json:"summary"`
	Description string   `json:"description"`
	Tags        []string `json:"tags"`
	Deprecated  *bool    `json:"deprecated"`
	Params      map[string]struct {
		Description string `json:"description"`
		Example     string `json:"example"`
	} `json:"params"`
	Responses map[string]struct {
		Description string `json:"description"`
	} `json:"responses"`
}

func parseAnnotation(raw string) (*annotation, error) {
	raw = strings.TrimSpace(raw)
	// Small models sometimes wrap JSON in a fenced block despite format=json.
	if i := strings.Index(raw, "{"); i > 0 {
		raw = raw[i:]
	}
	if j := strings.LastIndex(raw, "}"); j >= 0 && j < len(raw)-1 {
		raw = raw[:j+1]
	}
	var a annotation
	if err := json.Unmarshal([]byte(raw), &a); err != nil {
		return nil, err
	}
	return &a, nil
}

// apply writes annotations onto the operation, ignoring anything that refers to
// a parameter or status code the AST stage did not find.
func apply(op *ir.Operation, a *annotation, prov ir.Provenance) bool {
	changed := false

	if s := clean(a.Summary); s != "" && op.Summary == "" {
		op.Summary = s
		changed = true
	}
	if d := clean(a.Description); d != "" && op.Description == "" {
		op.Description = d
		changed = true
	}
	if len(a.Tags) > 0 && len(op.Tags) == 0 {
		for _, t := range a.Tags {
			if t = clean(t); t != "" {
				op.Tags = append(op.Tags, t)
			}
		}
		changed = len(op.Tags) > 0
	}
	if a.Deprecated != nil && *a.Deprecated && !op.Deprecated {
		op.Deprecated = true
		changed = true
	}

	for name, pa := range a.Params {
		idx := -1
		for i := range op.Params {
			if op.Params[i].Name == name {
				idx = i
				break
			}
		}
		if idx < 0 {
			continue // hallucinated parameter: discard
		}
		p := &op.Params[idx]
		if d := clean(pa.Description); d != "" && p.Description == "" {
			p.Description = d
			p.Attribute(prov, ir.Moderate)
			changed = true
		}
		if ex := clean(pa.Example); ex != "" && p.Schema != nil && p.Schema.Example == "" {
			p.Schema.Example = ex
			p.Schema.Attribute(prov, ir.Moderate)
			changed = true
		}
	}

	for code, ra := range a.Responses {
		status, err := strconv.Atoi(strings.TrimSpace(code))
		if err != nil {
			continue
		}
		for i := range op.Responses {
			r := &op.Responses[i]
			if r.Status != status {
				continue
			}
			if d := clean(ra.Description); d != "" && isPlaceholder(r.Description) {
				r.Description = d
				r.Attribute(prov, ir.Moderate)
				changed = true
			}
		}
	}

	if changed {
		op.From = append(op.From, prov)
	}
	return changed
}

// isPlaceholder reports whether a description is boilerplate worth replacing.
func isPlaceholder(s string) bool {
	switch strings.TrimSpace(strings.ToLower(s)) {
	case "", "response", "ok", "successful response":
		return true
	}
	return false
}

func clean(s string) string {
	return strings.TrimSpace(strings.ReplaceAll(s, "\r", ""))
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "\n...(truncated)"
}
