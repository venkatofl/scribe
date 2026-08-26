package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/venkatofl/scribe/internal/ir"
	"github.com/venkatofl/scribe/internal/lock"
	"github.com/venkatofl/scribe/internal/scan"
)

func runLock(ctx context.Context, args []string, stdout, stderr io.Writer) (int, error) {
	if len(args) == 0 {
		lockUsage(stderr)
		return exitUsage, errors.New("missing subcommand")
	}
	switch args[0] {
	case "init":
		return runLockInit(ctx, args[1:], stdout, stderr)
	case "help", "-h", "--help":
		lockUsage(stdout)
		return exitOK, nil
	default:
		lockUsage(stderr)
		return exitUsage, fmt.Errorf("unknown lock subcommand %q", args[0])
	}
}

func lockUsage(w io.Writer) {
	fmt.Fprint(w, `Usage: scribe lock init [path] [flags]

Generates a scribe.lock skeleton containing a stub for every fact the scan
could not determine confidently. Fill in the TODO values, then re-run
"scribe scan" to have them applied.
`)
}

func runLockInit(ctx context.Context, args []string, stdout, stderr io.Writer) (int, error) {
	fs := flag.NewFlagSet("lock init", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var (
		out        = fs.String("out", "", "output file (default: <path>/scribe.lock, - for stdout)")
		force      = fs.Bool("force", false, "overwrite an existing lock file, preserving its values but not its comments")
		all        = fs.Bool("all", false, "stub every operation, not just the uncertain ones")
		threshold  = fs.Float64("threshold", 0.6, "stub any fact scored below this confidence (0-1)")
		skips      stringList
		frameworks stringList
	)
	fs.Var(&skips, "skip", "additional directory names to skip (repeatable)")
	fs.Var(&frameworks, "framework", "force a framework instead of auto-detecting (repeatable)")

	fs.Usage = func() {
		fmt.Fprint(stderr, "Usage: scribe lock init [path] [flags]\n\nFlags:\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(permute(fs, args)); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK, nil
		}
		return exitUsage, err
	}

	root := "."
	if fs.NArg() > 0 {
		root = fs.Arg(0)
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return exitError, err
	}
	if info, err := os.Stat(abs); err != nil || !info.IsDir() {
		return exitError, fmt.Errorf("%s is not a directory", root)
	}

	target := *out
	if target == "" {
		target = filepath.Join(abs, lock.DefaultName)
	}

	// Reviewed values are always carried over, even when writing to stdout.
	source := target
	if source == "-" {
		source = filepath.Join(abs, lock.DefaultName)
	}
	existing, err := lock.Load(source)
	if err != nil {
		return exitError, err
	}
	if target != "-" && !*force {
		if _, err := os.Stat(target); err == nil {
			return exitError, fmt.Errorf("%s already exists; pass -force to regenerate it", target)
		}
	}

	// The raw scan is what needs review; applying the lock first would hide the
	// very facts we are asking about.
	report, err := scan.Run(ctx, scan.Options{
		Root:       abs,
		Title:      filepath.Base(abs),
		Skips:      skips,
		Frameworks: frameworks,
		NoLock:     true,
	})
	if err != nil {
		return exitError, err
	}
	if len(report.Frameworks) == 0 {
		return exitError, fmt.Errorf("no supported framework detected in %s", root)
	}

	data, err := lock.Generate(report.API, existing, lock.GenerateOptions{
		Threshold: ir.Confidence(*threshold),
		All:       *all,
	})
	if err != nil {
		return exitError, err
	}

	if target == "-" {
		_, err = stdout.Write(data)
		return exitOK, err
	}
	if err := os.WriteFile(target, data, 0o644); err != nil {
		return exitError, fmt.Errorf("write %s: %w", target, err)
	}

	stubs := lock.CountStubs(data)
	fmt.Fprintf(stderr, "\nwrote %s\n%d values need review across %d operations\n",
		target, stubs, len(report.API.Operations))
	return exitOK, nil
}
