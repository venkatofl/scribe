package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/venkatofl/scribe/internal/emit"
)

func runEmit(ctx context.Context, args []string, stdout, stderr io.Writer) (int, error) {
	if len(args) == 0 {
		emitUsage(stderr)
		return exitUsage, errors.New("missing target")
	}
	switch args[0] {
	case "list":
		writeTargets(stdout)
		return exitOK, nil
	case "help", "-h", "--help":
		emitUsage(stdout)
		return exitOK, nil
	}
	return runEmitTarget(ctx, args[0], args[1:], stdout, stderr)
}

func emitUsage(w io.Writer) {
	fmt.Fprint(w, `Usage: scribe emit <target> [flags]
       scribe emit list

Runs an external generator against a spec produced by "scribe scan".
Scribe does not generate this code itself; it delegates to the established tool
for each target.

`)
	writeTargets(w)
}

func writeTargets(w io.Writer) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintf(tw, "TARGET\tSUMMARY\tTOOL\tINSTALLED\n")
	for _, t := range emit.Targets() {
		installed := "no"
		if t.Available() {
			installed = "yes"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", t.Name, t.Summary, t.Tool, installed)
	}
	tw.Flush()
}

func runEmitTarget(ctx context.Context, name string, args []string, stdout, stderr io.Writer) (int, error) {
	target, err := emit.Lookup(name)
	if err != nil {
		return exitUsage, err
	}

	fs := flag.NewFlagSet("emit "+name, flag.ContinueOnError)
	fs.SetOutput(stderr)

	var (
		spec  = fs.String("spec", "openapi.yaml", "OpenAPI document to generate from")
		out   = fs.String("out", "./generated/"+name, "output directory")
		lang  = fs.String("lang", "typescript-axios", "openapi-generator language for the sdk target")
		port  = fs.Int("port", 4010, "port for targets that serve, such as mock and docs")
		print = fs.Bool("print", false, "print the command instead of running it")
	)

	fs.Usage = func() {
		fmt.Fprintf(stderr, "Usage: scribe emit %s [flags]\n\n%s\nTool: %s\n\nFlags:\n",
			name, target.Summary, target.Tool)
		fs.PrintDefaults()
	}
	if err := fs.Parse(permute(fs, args)); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK, nil
		}
		return exitUsage, err
	}

	cfg := emit.Config{
		Spec:  *spec,
		Out:   *out,
		Lang:  *lang,
		Port:  *port,
		Extra: fs.Args(),
	}

	if *print {
		fmt.Fprintln(stdout, strings.Join(target.Command(cfg), " "))
		return exitOK, nil
	}

	fmt.Fprintf(stderr, "\n%s\n  %s\n\n", target.Summary, strings.Join(target.Command(cfg), " "))
	if err := target.Run(ctx, cfg, os.Stdout, os.Stderr); err != nil {
		return exitError, err
	}
	return exitOK, nil
}
