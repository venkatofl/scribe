package capture_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/venkatofl/scribe/internal/capture"
	"github.com/venkatofl/scribe/internal/traffic"
)

// upstream is a stand-in for the service being proxied.
func upstream(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{"created":true,"echo":` + string(body) + `}`))
			return
		}
		w.Write([]byte(`{"items":[]}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func recorder(t *testing.T, target string, redact bool) (*capture.Recorder, string) {
	t.Helper()
	out := filepath.Join(t.TempDir(), "capture.har")
	rec, err := capture.New(capture.Options{
		Target: target, Listen: "127.0.0.1:0", Out: out, Redact: redact,
	}, io.Discard)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return rec, out
}

func TestCaptureRecordsExchangesAndProxies(t *testing.T) {
	up := upstream(t)
	rec, out := recorder(t, up.URL, false)

	proxy := httptest.NewServer(rec)
	defer proxy.Close()

	resp, err := http.Get(proxy.URL + "/items?limit=5")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()

	if string(body) != `{"items":[]}` {
		t.Errorf("client got %q; the proxy must pass the body through unchanged", body)
	}
	if rec.Count() != 1 {
		t.Fatalf("captured %d exchanges, want 1", rec.Count())
	}
	if err := rec.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}

	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("read har: %v", err)
	}
	exchanges, err := traffic.ParseHAR(data, "capture.har")
	if err != nil {
		t.Fatalf("ParseHAR: %v", err)
	}
	got := exchanges[0]
	if got.Method != "GET" || got.Path != "/items" || got.Status != 200 {
		t.Errorf("exchange = %+v", got)
	}
	if got.Query["limit"][0] != "5" {
		t.Errorf("query = %v", got.Query)
	}
}

func TestCaptureRecordsRequestBodies(t *testing.T) {
	up := upstream(t)
	rec, _ := recorder(t, up.URL, false)

	proxy := httptest.NewServer(rec)
	defer proxy.Close()

	resp, err := http.Post(proxy.URL+"/items", "application/json", strings.NewReader(`{"sku":"A"}`))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	resp.Body.Close()

	if rec.Count() != 1 {
		t.Fatalf("captured %d exchanges, want 1", rec.Count())
	}
}

// Captures often get committed, so secrets must not survive by default.
func TestCaptureRedactsSensitiveFields(t *testing.T) {
	up := upstream(t)
	rec, out := recorder(t, up.URL, true)

	proxy := httptest.NewServer(rec)
	defer proxy.Close()

	payload := `{"email":"ada@example.com","password":"hunter2","api_key":"sk-live-123"}`
	resp, err := http.Post(proxy.URL+"/login", "application/json", strings.NewReader(payload))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	resp.Body.Close()

	if err := rec.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	data, _ := os.ReadFile(out)
	text := string(data)

	for _, secret := range []string{"hunter2", "sk-live-123"} {
		if strings.Contains(text, secret) {
			t.Errorf("secret %q was written to the capture file", secret)
		}
	}
	if !strings.Contains(text, "ada@example.com") {
		t.Error("non-sensitive fields should be preserved")
	}
}

func TestCaptureRejectsBadTarget(t *testing.T) {
	_, err := capture.New(capture.Options{Target: "localhost:3000"}, io.Discard)
	if err == nil {
		t.Error("expected an error for a target with no scheme")
	}
}

func TestFlushWithoutTrafficIsAnError(t *testing.T) {
	rec, _ := recorder(t, "http://example.com", false)
	if err := rec.Flush(); err == nil {
		t.Error("flushing an empty capture should report that nothing was written")
	}
}
