package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"github.com/venkatofl/scribe/internal/lock"
	"github.com/venkatofl/scribe/internal/review"
	"github.com/venkatofl/scribe/internal/scan"
)

func runReview(ctx context.Context, args []string, stdout, stderr io.Writer) (int, error) {
	fs := flag.NewFlagSet("review", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var (
		listen     = fs.String("listen", "127.0.0.1:7777", "loopback address to serve the review UI on")
		lockPath   = fs.String("lock", "", "lock file to write (default: <path>/scribe.lock)")
		open       = fs.Bool("open", true, "open the UI in the default browser")
		skips      stringList
		frameworks stringList
	)
	fs.Var(&skips, "skip", "additional directory names to skip (repeatable)")
	fs.Var(&frameworks, "framework", "force a framework instead of auto-detecting (repeatable)")

	fs.Usage = func() {
		fmt.Fprint(stderr, "Usage: scribe review [path] [flags]\n\nFlags:\n")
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

	target := *lockPath
	if target == "" {
		target = filepath.Join(abs, lock.DefaultName)
	}
	existing, err := lock.Load(target)
	if err != nil {
		return exitError, err
	}

	// The raw scan is what needs review; applying the lock first would hide the
	// very facts we are asking about.
	report, err := scan.Run(ctx, scan.Options{
		Root: abs, Title: filepath.Base(abs),
		Skips: skips, Frameworks: frameworks, NoLock: true,
	})
	if err != nil {
		return exitError, err
	}
	if len(report.Frameworks) == 0 {
		return exitError, fmt.Errorf("no supported framework detected in %s", root)
	}

	srv, err := review.New(report.API, existing, target, abs, report.Frameworks)
	if err != nil {
		return exitError, err
	}

	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		return exitError, fmt.Errorf("listen on %s: %w", *listen, err)
	}
	url := srv.URL(listener.Addr().String())

	fmt.Fprintf(stderr, "\nreviewing %d operations from %s\n", len(report.API.Operations), abs)
	fmt.Fprintf(stderr, "writing answers to %s\n\n  %s\n\npress Ctrl-C to stop\n", target, url)
	if *open {
		openBrowser(url)
	}

	server := &http.Server{Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	errs := make(chan error, 1)
	go func() {
		if err := server.Serve(listener); err != nil && err != http.ErrServerClosed {
			errs <- err
		}
	}()

	select {
	case err := <-errs:
		return exitError, err
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = server.Shutdown(shutdownCtx)
	fmt.Fprintf(stdout, "%s\n", target)
	return exitOK, nil
}

// openBrowser is best-effort; failing to launch one is not an error.
func openBrowser(url string) {
	var cmd string
	var args []string
	switch runtime.GOOS {
	case "darwin":
		cmd = "open"
	case "windows":
		cmd, args = "rundll32", []string{"url.dll,FileProtocolHandler"}
	default:
		cmd = "xdg-open"
	}
	if path, err := exec.LookPath(cmd); err == nil {
		_ = exec.Command(path, append(args, url)...).Start()
	}
}
