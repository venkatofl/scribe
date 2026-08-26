// Package cli implements the scribe command line.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/venkatofl/scribe/internal/emit/openapi"
	"github.com/venkatofl/scribe/internal/enrich"
	"github.com/venkatofl/scribe/internal/extract"
	"github.com/venkatofl/scribe/internal/ir"
	"github.com/venkatofl/scribe/internal/lock"
	"github.com/venkatofl/scribe/internal/scan"
	"github.com/venkatofl/scribe/internal/traffic"
)

// Version is the build version, overridable via -ldflags.
var Version = "0.1.0-dev"

// Exit codes. A dedicated code for "differences found" lets CI distinguish a
// failed check from a crashed tool.
const (
	exitOK    = 0
	exitError = 1
	exitUsage = 2
	exitDiff  = 3
)

// Run dispatches a subcommand and returns a process exit code.
func Run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		usage(stderr)
		return exitUsage
	}
	switch args[0] {
	case "scan":
		if err := runScan(ctx, args[1:], stdout, stderr); err != nil {
			fmt.Fprintf(stderr, "scribe: %v\n", err)
			return exitError
		}
		return exitOK
	case "diff":
		code, err := runDiff(ctx, args[1:], stdout, stderr)
		if err != nil {
			fmt.Fprintf(stderr, "scribe: %v\n", err)
			if code == exitOK {
				code = exitError
			}
		}
		return code
	case "lock":
		code, err := runLock(ctx, args[1:], stdout, stderr)
		if err != nil {
			fmt.Fprintf(stderr, "scribe: %v\n", err)
			if code == exitOK {
				code = exitError
			}
		}
		return code
	case "capture":
		code, err := runCapture(ctx, args[1:], stdout, stderr)
		if err != nil {
			fmt.Fprintf(stderr, "scribe: %v\n", err)
			if code == exitOK {
				code = exitError
			}
		}
		return code
	case "emit":
		code, err := runEmit(ctx, args[1:], stdout, stderr)
		if err != nil {
			fmt.Fprintf(stderr, "scribe: %v\n", err)
			if code == exitOK {
				code = exitError
			}
		}
		return code
	case "review":
		code, err := runReview(ctx, args[1:], stdout, stderr)
		if err != nil {
			fmt.Fprintf(stderr, "scribe: %v\n", err)
			if code == exitOK {
				code = exitError
			}
		}
		return code
	case "version", "--version", "-v":
		fmt.Fprintf(stdout, "scribe %s\n", Version)
		return exitOK
	case "help", "--help", "-h":
		usage(stdout)
		return exitOK
	default:
		fmt.Fprintf(stderr, "scribe: unknown command %q\n\n", args[0])
		usage(stderr)
		return exitUsage
	}
}

func usage(w io.Writer) {
	fmt.Fprint(w, `scribe - derive an OpenAPI spec from source code

Usage:
  scribe scan [path] [flags]
  scribe diff [path] -baseline <spec> [flags]
  scribe review [path] [flags]
  scribe lock init [path] [flags]
  scribe capture -target <url> [flags]
  scribe emit <target> [flags]
  scribe version

Commands:
  scan      Parse a source tree and emit OpenAPI 3.1 with confidence scores
  diff      Fail when the committed spec and the code disagree
  review    Resolve unknown facts in a local web UI
  lock      Manage reviewed corrections (scribe.lock)
  capture   Proxy live traffic to a HAR file for use with "scan -traffic"
  emit      Generate SDKs, mocks, docs, and MCP servers from the spec

Exit codes:
  0  success        1  error        2  usage        3  differences found

Run "scribe <command> -h" for command flags.
`)
}

type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error {
	for _, part := range strings.Split(v, ",") {
		if part = strings.TrimSpace(part); part != "" {
			*s = append(*s, part)
		}
	}
	return nil
}

func runScan(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("scan", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var (
		out           = fs.String("out", "-", "output file, or - for stdout")
		format        = fs.String("format", "", "output format: json or yaml (inferred from -out)")
		title         = fs.String("title", "", "API title (defaults to the directory name)")
		apiVersion    = fs.String("api-version", "0.0.0", "API version string")
		minConfidence = fs.Float64("min-confidence", 0, "drop facts scored below this threshold (0-1)")
		annotate      = fs.Bool("annotate", true, "include x-scribe-confidence and x-scribe-source extensions")
		quiet         = fs.Bool("quiet", false, "suppress the summary report")
		listFw        = fs.Bool("list-frameworks", false, "list supported frameworks and exit")
		lockPath      = fs.String("lock", "", "path to scribe.lock (default: <path>/scribe.lock)")
		trafficPath   = fs.String("traffic", "", "HAR file or directory of HAR files to reconcile against")
		addShadow     = fs.Bool("add-shadow-endpoints", false, "add endpoints that traffic proves exist but the scan missed")
		doEnrich      = fs.Bool("enrich", false, "describe operations using local docs and an Ollama model")
		docsRoot      = fs.String("docs", "", "directory to read documentation from (default: the scanned path)")
		modelID       = fs.String("model", "llama3.2", "Ollama model to use for enrichment")
		ollamaURL     = fs.String("ollama-url", "http://localhost:11434", "Ollama base URL")
		enrichTimeout = fs.Duration("enrich-timeout", 90*time.Second, "per-request timeout for the model")
		skips         stringList
		frameworks    stringList
	)
	fs.Var(&skips, "skip", "additional directory names to skip (repeatable)")
	fs.Var(&frameworks, "framework", "force a framework instead of auto-detecting (repeatable)")

	fs.Usage = func() {
		fmt.Fprint(stderr, "Usage: scribe scan [path] [flags]\n\nFlags:\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(permute(fs, args)); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	if *listFw {
		for _, e := range extract.Registered() {
			fmt.Fprintf(stdout, "%s\t%s\n", e.Name(), strings.Join(e.Extensions(), " "))
		}
		return nil
	}

	root := "."
	if fs.NArg() > 0 {
		root = fs.Arg(0)
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	if info, err := os.Stat(abs); err != nil || !info.IsDir() {
		return fmt.Errorf("%s is not a directory", root)
	}

	if *title == "" {
		*title = filepath.Base(abs)
	}

	opts := scan.Options{
		Root:        abs,
		Title:       *title,
		Version:     *apiVersion,
		Skips:       skips,
		Frameworks:  frameworks,
		LockPath:    *lockPath,
		DocsRoot:    *docsRoot,
		TrafficPath: *trafficPath,
		Traffic:     traffic.ReconcileOptions{AddUnknownEndpoints: *addShadow},
	}
	if *doEnrich {
		client := enrich.NewOllama(*ollamaURL, *modelID, *enrichTimeout)
		if err := client.Ping(ctx); err != nil {
			return err
		}
		opts.Model = client
	}

	report, err := scan.Run(ctx, opts)
	if err != nil {
		return err
	}
	if len(report.Frameworks) == 0 {
		return fmt.Errorf("no supported framework detected in %s (try -framework, or -list-frameworks to see options)", root)
	}

	doc := openapi.Render(report.API, openapi.Options{
		MinConfidence: ir.Confidence(*minConfidence),
		Annotate:      *annotate,
	})

	data, err := marshal(doc, chooseFormat(*format, *out))
	if err != nil {
		return err
	}
	if *out == "-" {
		if _, err := stdout.Write(data); err != nil {
			return err
		}
	} else if err := os.WriteFile(*out, data, 0o644); err != nil {
		return fmt.Errorf("write %s: %w", *out, err)
	}

	if !*quiet {
		writeSummary(stderr, report, *out)
	}
	return nil
}

// permute reorders args so flags precede positional arguments, because the
// stdlib flag package stops parsing at the first non-flag argument.
func permute(fs *flag.FlagSet, args []string) []string {
	var flags, positional []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			positional = append(positional, args[i+1:]...)
			break
		}
		if a == "-" || !strings.HasPrefix(a, "-") {
			positional = append(positional, a)
			continue
		}
		flags = append(flags, a)
		name := strings.TrimLeft(a, "-")
		if strings.Contains(name, "=") {
			continue
		}
		if f := fs.Lookup(name); f != nil && !isBoolFlag(f) && i+1 < len(args) {
			i++
			flags = append(flags, args[i])
		}
	}
	return append(flags, positional...)
}

func isBoolFlag(f *flag.Flag) bool {
	b, ok := f.Value.(interface{ IsBoolFlag() bool })
	return ok && b.IsBoolFlag()
}

func chooseFormat(format, out string) string {
	if format != "" {
		return strings.ToLower(format)
	}
	switch strings.ToLower(filepath.Ext(out)) {
	case ".yaml", ".yml":
		return "yaml"
	default:
		return "json"
	}
}

func marshal(doc map[string]any, format string) ([]byte, error) {
	switch format {
	case "json":
		return openapi.MarshalJSON(doc)
	case "yaml", "yml":
		return openapi.MarshalYAML(doc)
	default:
		return nil, fmt.Errorf("unsupported format %q (want json or yaml)", format)
	}
}

// writeSummary prints the human-facing scan report: what was found, how sure we
// are, and what needs review.
func writeSummary(w io.Writer, report *scan.Report, out string) {
	api := report.API
	fmt.Fprintf(w, "\nscanned %d files  ·  %s  ·  %d operations  ·  mean confidence %.0f%%\n",
		report.FilesRead, strings.Join(report.Frameworks, ", "),
		len(api.Operations), float64(api.MeanConfidence())*100)

	if report.DocSections > 0 {
		fmt.Fprintf(w, "enriched %d of %d operations from %d doc sections\n",
			report.Enriched, len(api.Operations), report.DocSections)
	}
	if t := report.Traffic; t != nil {
		fmt.Fprintf(w, "observed %d exchanges  ·  %d matched, %d unmatched  ·  refined %d facts\n",
			t.Exchanges, t.Matched, t.Unmatched, t.Refined)
	}
	if report.LockApplied {
		fmt.Fprintf(w, "applied reviewed overrides from %s\n", lock.DefaultName)
	}
	fmt.Fprintln(w)

	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, op := range api.Operations {
		fmt.Fprintf(tw, "  %s\t%-7s\t%s\t%s\n",
			badge(op.Confidence), op.Method, op.Path, source(op.From))
	}
	tw.Flush()

	if len(api.Findings) > 0 {
		counts := map[ir.Severity]int{}
		for _, f := range api.Findings {
			counts[f.Severity]++
		}
		fmt.Fprintf(w, "\n%d findings need review (%d error, %d warn, %d info)\n",
			len(api.Findings), counts[ir.SeverityError], counts[ir.SeverityWarn], counts[ir.SeverityInfo])
		for _, f := range topFindings(api.Findings, 8) {
			loc := ""
			if at := f.At.Location(); at != "" {
				loc = " (" + at + ")"
			}
			fmt.Fprintf(w, "  %-5s %s%s\n", f.Severity, f.Message, loc)
		}
		if len(api.Findings) > 8 {
			fmt.Fprintf(w, "  ... and %d more in x-scribe-findings\n", len(api.Findings)-8)
		}
	}

	if out != "-" {
		fmt.Fprintf(w, "\nwrote %s\n", out)
	}
}

func badge(c ir.Confidence) string {
	switch {
	case c >= 0.9:
		return "[high]"
	case c >= 0.6:
		return "[med ]"
	default:
		return "[low ]"
	}
}

func source(ps []ir.Provenance) string {
	if len(ps) == 0 {
		return ""
	}
	return ps[0].Location()
}

func topFindings(fs []ir.Finding, n int) []ir.Finding {
	sorted := append([]ir.Finding(nil), fs...)
	rank := map[ir.Severity]int{ir.SeverityError: 0, ir.SeverityWarn: 1, ir.SeverityInfo: 2}
	sort.SliceStable(sorted, func(i, j int) bool { return rank[sorted[i].Severity] < rank[sorted[j].Severity] })
	if len(sorted) > n {
		sorted = sorted[:n]
	}
	return sorted
}
