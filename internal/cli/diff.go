package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"text/tabwriter"

	"github.com/venkatofl/scribe/internal/diff"
	"github.com/venkatofl/scribe/internal/ir"
	"github.com/venkatofl/scribe/internal/scan"
	"github.com/venkatofl/scribe/internal/spec"
)

func runDiff(ctx context.Context, args []string, stdout, stderr io.Writer) (int, error) {
	fs := flag.NewFlagSet("diff", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var (
		baseline   = fs.String("baseline", "", "path to the committed OpenAPI spec (required)")
		failOn     = fs.String("fail-on", "breaking", "exit non-zero on: breaking, any, none")
		format     = fs.String("format", "text", "report format: text or json")
		minConf    = fs.Float64("min-confidence", 0.6, "ignore facts derived from code below this confidence (0-1)")
		skips      stringList
		frameworks stringList
	)
	fs.Var(&skips, "skip", "additional directory names to skip (repeatable)")
	fs.Var(&frameworks, "framework", "force a framework instead of auto-detecting (repeatable)")

	fs.Usage = func() {
		fmt.Fprint(stderr, "Usage: scribe diff [path] -baseline <spec> [flags]\n\nFlags:\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(permute(fs, args)); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK, nil
		}
		return exitUsage, err
	}
	if *baseline == "" {
		fs.Usage()
		return exitUsage, errors.New("-baseline is required")
	}

	root := "."
	if fs.NArg() > 0 {
		root = fs.Arg(0)
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return exitError, err
	}

	base, err := spec.Load(*baseline)
	if err != nil {
		return exitError, err
	}

	report, err := scan.Run(ctx, scan.Options{
		Root:       abs,
		Title:      base.Title,
		Version:    base.Version,
		Skips:      skips,
		Frameworks: frameworks,
	})
	if err != nil {
		return exitError, err
	}
	if len(report.Frameworks) == 0 {
		return exitError, fmt.Errorf("no supported framework detected in %s", root)
	}

	result := diff.Compare(base, report.API, diff.Options{MinConfidence: ir.Confidence(*minConf)})

	switch strings.ToLower(*format) {
	case "json":
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(result); err != nil {
			return exitError, err
		}
	case "text":
		writeDiffReport(stdout, result, *baseline, report)
	default:
		return exitUsage, fmt.Errorf("unsupported format %q (want text or json)", *format)
	}

	return diffExitCode(result, *failOn)
}

func diffExitCode(result diff.Result, failOn string) (int, error) {
	switch strings.ToLower(failOn) {
	case "none":
		return exitOK, nil
	case "any":
		if !result.Empty() {
			return exitDiff, nil
		}
		return exitOK, nil
	case "breaking":
		if result.HasBreaking() {
			return exitDiff, nil
		}
		return exitOK, nil
	default:
		return exitUsage, fmt.Errorf("unsupported -fail-on %q (want breaking, any, or none)", failOn)
	}
}

func writeDiffReport(w io.Writer, result diff.Result, baselinePath string, report *scan.Report) {
	fmt.Fprintf(w, "\ncomparing %s against %d files (%s)\n",
		filepath.Base(baselinePath), report.FilesRead, strings.Join(report.Frameworks, ", "))

	if result.Empty() {
		fmt.Fprintf(w, "\nspec and code agree\n")
		return
	}

	for _, class := range []diff.Class{diff.Breaking, diff.Drift, diff.Additive} {
		changes := changesOf(result, class)
		if len(changes) == 0 {
			continue
		}
		fmt.Fprintf(w, "\n%s (%d)\n", strings.ToUpper(string(class)), len(changes))
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		for _, c := range changes {
			fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\n", marker(class), subject(c), c.Message, c.At)
		}
		tw.Flush()
	}
	fmt.Fprintf(w, "\n%s\n", result.Summary())
}

func changesOf(result diff.Result, class diff.Class) []diff.Change {
	var out []diff.Change
	for _, c := range result.Changes {
		if c.Class == class {
			out = append(out, c)
		}
	}
	return out
}

func marker(c diff.Class) string {
	switch c {
	case diff.Breaking:
		return "x"
	case diff.Drift:
		return "!"
	default:
		return "+"
	}
}

func subject(c diff.Change) string {
	subject := c.Operation
	if c.Subject != "" {
		if subject == "" {
			return c.Subject
		}
		return subject + " [" + c.Subject + "]"
	}
	return subject
}
