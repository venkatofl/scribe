package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/venkatofl/scribe/internal/capture"
)

func runCapture(ctx context.Context, args []string, stdout, stderr io.Writer) (int, error) {
	fs := flag.NewFlagSet("capture", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var (
		target  = fs.String("target", "", "upstream base URL to proxy to, e.g. http://localhost:3000 (required)")
		listen  = fs.String("listen", ":8099", "address to listen on")
		out     = fs.String("out", "capture.har", "HAR file to write on exit")
		redact  = fs.Bool("redact", true, "replace values of password/token/secret-like fields before writing")
		verbose = fs.Bool("verbose", false, "log every exchange as it is captured")
	)

	fs.Usage = func() {
		fmt.Fprint(stderr, "Usage: scribe capture -target <url> [flags]\n\nFlags:\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(permute(fs, args)); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK, nil
		}
		return exitUsage, err
	}
	if *target == "" {
		fs.Usage()
		return exitUsage, errors.New("-target is required")
	}

	rec, err := capture.New(capture.Options{
		Target:  *target,
		Listen:  *listen,
		Out:     *out,
		Redact:  *redact,
		Verbose: *verbose,
	}, stderr)
	if err != nil {
		return exitUsage, err
	}

	if err := rec.Run(ctx); err != nil {
		return exitError, err
	}
	fmt.Fprintf(stdout, "%s\n", *out)
	return exitOK, nil
}
