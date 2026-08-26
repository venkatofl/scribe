// Package capture records live HTTP traffic through a reverse proxy so it can
// be replayed into the reconciliation stage.
package capture

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/venkatofl/scribe/internal/traffic"
)

// maxBody bounds how much of any single payload is retained.
const maxBody = 1 << 20

// Options configures a capture session.
type Options struct {
	Target  string
	Listen  string
	Out     string
	Redact  bool
	Verbose bool
}

// Recorder proxies to a target while accumulating exchanges.
type Recorder struct {
	opts      Options
	proxy     *httputil.ReverseProxy
	mu        sync.Mutex
	exchanges []traffic.Exchange
	log       io.Writer
}

// New builds a recorder for the given target.
func New(opts Options, log io.Writer) (*Recorder, error) {
	target, err := url.Parse(opts.Target)
	if err != nil || target.Scheme == "" || target.Host == "" {
		return nil, fmt.Errorf("invalid -target %q: expected something like http://localhost:3000", opts.Target)
	}

	r := &Recorder{opts: opts, log: log}
	r.proxy = &httputil.ReverseProxy{
		Director: func(req *http.Request) {
			req.URL.Scheme = target.Scheme
			req.URL.Host = target.Host
			req.Host = target.Host
		},
		ModifyResponse: r.record,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			http.Error(w, "scribe capture: upstream error: "+err.Error(), http.StatusBadGateway)
		},
	}
	return r, nil
}

// ServeHTTP buffers the request body so it can be both recorded and forwarded.
func (r *Recorder) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Body != nil {
		body, err := io.ReadAll(io.LimitReader(req.Body, maxBody))
		req.Body.Close()
		if err == nil {
			req.Body = io.NopCloser(bytes.NewReader(body))
			req = req.WithContext(context.WithValue(req.Context(), reqBodyKey{}, body))
		}
	}
	r.proxy.ServeHTTP(w, req)
}

type reqBodyKey struct{}

// record captures the exchange and restores the response body for the client.
func (r *Recorder) record(resp *http.Response) error {
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	resp.Body.Close()
	if err != nil {
		return err
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))

	reqBody, _ := resp.Request.Context().Value(reqBodyKey{}).([]byte)
	ex := traffic.Exchange{
		Method:   resp.Request.Method,
		Path:     resp.Request.URL.Path,
		Query:    resp.Request.URL.Query(),
		ReqMime:  resp.Request.Header.Get("Content-Type"),
		ReqBody:  r.clean(reqBody),
		Status:   resp.StatusCode,
		RespMime: resp.Header.Get("Content-Type"),
		RespBody: r.clean(body),
		Source:   "capture",
	}

	r.mu.Lock()
	r.exchanges = append(r.exchanges, ex)
	count := len(r.exchanges)
	r.mu.Unlock()

	if r.opts.Verbose {
		fmt.Fprintf(r.log, "  %-6s %s -> %d\n", ex.Method, ex.Path, ex.Status)
	} else if count%25 == 0 {
		fmt.Fprintf(r.log, "  captured %d exchanges\n", count)
	}
	return nil
}

// clean applies redaction so captured payloads are safe to commit.
func (r *Recorder) clean(body []byte) []byte {
	if !r.opts.Redact || len(body) == 0 {
		return body
	}
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		return body
	}
	redacted, err := json.Marshal(redact(v))
	if err != nil {
		return body
	}
	return redacted
}

// sensitiveKeys are redacted by default because captures often end up in a repo.
var sensitiveKeys = []string{
	"password", "passwd", "secret", "token", "authorization", "apikey", "api_key",
	"access_key", "private_key", "credit_card", "card_number", "cvv", "ssn",
}

func redact(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			if isSensitive(k) {
				out[k] = "[redacted]"
				continue
			}
			out[k] = redact(val)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, e := range t {
			out[i] = redact(e)
		}
		return out
	}
	return v
}

func isSensitive(key string) bool {
	lower := strings.ToLower(strings.NewReplacer("-", "", "_", "").Replace(key))
	for _, s := range sensitiveKeys {
		if lower == strings.ReplaceAll(s, "_", "") {
			return true
		}
	}
	return false
}

// Run proxies until the context is cancelled, then writes the HAR file.
func (r *Recorder) Run(ctx context.Context) error {
	server := &http.Server{
		Addr:              r.opts.Listen,
		Handler:           r,
		ReadHeaderTimeout: 10 * time.Second,
	}

	errs := make(chan error, 1)
	go func() {
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			errs <- err
		}
	}()

	fmt.Fprintf(r.log, "\ncapturing %s -> %s\n", r.opts.Listen, r.opts.Target)
	if !r.opts.Redact {
		fmt.Fprintf(r.log, "warning: redaction is off; captured bodies may contain secrets\n")
	}
	fmt.Fprintf(r.log, "press Ctrl-C to stop and write %s\n\n", r.opts.Out)

	select {
	case err := <-errs:
		return err
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = server.Shutdown(shutdownCtx)
	return r.Flush()
}

// Flush writes everything captured so far as a HAR file.
func (r *Recorder) Flush() error {
	r.mu.Lock()
	exchanges := append([]traffic.Exchange(nil), r.exchanges...)
	r.mu.Unlock()

	if len(exchanges) == 0 {
		return fmt.Errorf("no exchanges captured; nothing written to %s", r.opts.Out)
	}
	data, err := traffic.MarshalHAR(exchanges)
	if err != nil {
		return err
	}
	if err := os.WriteFile(r.opts.Out, data, 0o600); err != nil {
		return fmt.Errorf("write %s: %w", r.opts.Out, err)
	}
	fmt.Fprintf(r.log, "\nwrote %d exchanges to %s\n", len(exchanges), r.opts.Out)
	return nil
}

// Count reports how many exchanges have been captured.
func (r *Recorder) Count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.exchanges)
}
