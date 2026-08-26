package review_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/venkatofl/scribe/internal/ir"
	"github.com/venkatofl/scribe/internal/lock"
	"github.com/venkatofl/scribe/internal/review"
)

func testAPI() *ir.API {
	weak := &ir.Schema{Type: "string"}
	weak.Confidence = ir.Weak

	op := ir.Operation{
		Method: "POST", Path: "/items",
		Params: []ir.Param{
			{Name: "guessed", In: ir.InQuery, Schema: weak, Tracked: ir.Tracked{Confidence: ir.Moderate}},
		},
		Responses:   []ir.Response{{Status: 200, Description: "OK", Tracked: ir.Tracked{Confidence: ir.Unknown}}},
		RequestBody: &ir.Schema{Type: "object", Tracked: ir.Tracked{Confidence: ir.Weak}},
		Tracked:     ir.Tracked{Confidence: ir.Certain, From: []ir.Provenance{{Source: ir.SourceAST, File: "main.go", Line: 12}}},
	}
	health := ir.Operation{Method: "GET", Path: "/health", Tracked: ir.Tracked{Confidence: ir.Certain}}

	return &ir.API{
		Title:      "items",
		Operations: []ir.Operation{op, health},
		Components: map[string]*ir.Schema{},
		Findings: []ir.Finding{
			{Kind: "untyped_body", Severity: ir.SeverityWarn, Operation: "POST /items", Message: "body shape unknown"},
			{Kind: "no_docs", Severity: ir.SeverityInfo, Message: "no documentation found"},
		},
	}
}

func newServer(t *testing.T, existing *lock.File) (*review.Server, string, *httptest.Server) {
	t.Helper()
	lockPath := filepath.Join(t.TempDir(), "scribe.lock")
	srv, err := review.New(testAPI(), existing, lockPath, "/repo", []string{"go"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return srv, lockPath, ts
}

func get(t *testing.T, ts *httptest.Server, path, token string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, ts.URL+path, nil)
	if token != "" {
		req.Header.Set("X-Scribe-Token", token)
	}
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	return resp
}

func TestIndexIsServedWithoutToken(t *testing.T) {
	_, _, ts := newServer(t, nil)

	resp := get(t, ts, "/", "")
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if csp := resp.Header.Get("Content-Security-Policy"); csp == "" {
		t.Error("index should carry a CSP header")
	}
}

// The server writes files on the developer's machine, so a page on another
// origin must not be able to drive it.
func TestAPIRequiresToken(t *testing.T) {
	_, _, ts := newServer(t, nil)

	resp := get(t, ts, "/api/state", "")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("status = %d, want 403 without a token", resp.StatusCode)
	}

	resp2 := get(t, ts, "/api/state", "wrong-token")
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusForbidden {
		t.Errorf("status = %d, want 403 for a bad token", resp2.StatusCode)
	}
}

func TestNonLoopbackHostRejected(t *testing.T) {
	srv, _, ts := newServer(t, nil)

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/state", nil)
	req.Header.Set("X-Scribe-Token", srv.Token())
	req.Host = "evil.example.com"

	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("status = %d, want 403 for a non-loopback Host", resp.StatusCode)
	}
}

func TestStateFlagsFactsNeedingReview(t *testing.T) {
	srv, _, ts := newServer(t, nil)

	resp := get(t, ts, "/api/state", srv.Token())
	defer resp.Body.Close()

	var state struct {
		NeedsCount int `json:"needsCount"`
		Operations []struct {
			Key      string `json:"key"`
			Needs    int    `json:"needs"`
			Source   string `json:"source"`
			Findings []struct {
				Kind string `json:"kind"`
			} `json:"findings"`
		} `json:"operations"`
		Orphans []struct {
			Kind string `json:"kind"`
		} `json:"orphans"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&state); err != nil {
		t.Fatalf("decode: %v", err)
	}

	if state.NeedsCount != 3 {
		t.Errorf("needsCount = %d, want 3 (param, response, body)", state.NeedsCount)
	}
	// Operations needing attention sort first.
	if state.Operations[0].Key != "POST /items" {
		t.Errorf("first operation = %q, want the one needing review", state.Operations[0].Key)
	}
	if state.Operations[0].Source != "main.go:12" {
		t.Errorf("source = %q, want the AST citation", state.Operations[0].Source)
	}
	if len(state.Operations[0].Findings) != 1 {
		t.Errorf("findings = %v, want the operation-scoped one", state.Operations[0].Findings)
	}
	if len(state.Orphans) != 1 {
		t.Errorf("orphans = %v, want the API-wide finding", state.Orphans)
	}
}

func TestSaveWritesLockFile(t *testing.T) {
	srv, lockPath, ts := newServer(t, nil)

	payload := `{
		"ignore": ["GET /health"],
		"operations": {
			"POST /items": {
				"summary": "Create an item",
				"params": {"guessed": {"type": "integer", "description": "how many", "required": true, "set": true}},
				"responses": {"200": {"description": "The created item", "ref": "Item"}},
				"bodyRef": "CreateItem"
			}
		}
	}`

	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/lock", strings.NewReader(payload))
	req.Header.Set("X-Scribe-Token", srv.Token())
	req.Header.Set("Content-Type", "application/json")

	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d", resp.StatusCode)
	}

	f, err := lock.Load(lockPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(f.Ignore) != 1 || f.Ignore[0] != "GET /health" {
		t.Errorf("ignore = %v", f.Ignore)
	}
	op, ok := f.Operations["POST /items"]
	if !ok {
		t.Fatalf("operation override missing; got %v", f.Operations)
	}
	if op.Summary == nil || *op.Summary != "Create an item" {
		t.Errorf("summary = %v", op.Summary)
	}
	if p := op.Params["guessed"]; p.Type == nil || *p.Type != "integer" || p.Required == nil || !*p.Required {
		t.Errorf("param override = %+v", p)
	}
	if r := op.Responses["200"]; r.Ref == nil || *r.Ref != "Item" {
		t.Errorf("response override = %+v", r)
	}
	if op.RequestBody == nil || op.RequestBody.Ref == nil || *op.RequestBody.Ref != "CreateItem" {
		t.Errorf("body override = %+v", op.RequestBody)
	}
}

// Blank fields mean "no answer", not "set this to empty string".
func TestSaveDropsEmptyAnswers(t *testing.T) {
	srv, lockPath, ts := newServer(t, nil)

	payload := `{"ignore": [], "operations": {"POST /items": {"summary": "  ", "params": {}, "responses": {"200": {"description": "", "ref": ""}}}}}`
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/lock", strings.NewReader(payload))
	req.Header.Set("X-Scribe-Token", srv.Token())

	resp, _ := ts.Client().Do(req)
	resp.Body.Close()

	f, err := lock.Load(lockPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(f.Operations) != 0 {
		t.Errorf("operations = %v, want none when every field is blank", f.Operations)
	}
}

// The UI cannot edit models yet, so saving must not delete them.
func TestSavePreservesModels(t *testing.T) {
	existing := &lock.File{
		Version: 1,
		Models:  map[string]lock.Model{"Item": {Required: []string{"sku"}}},
	}
	srv, lockPath, ts := newServer(t, existing)

	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/lock", strings.NewReader(`{"ignore":[],"operations":{}}`))
	req.Header.Set("X-Scribe-Token", srv.Token())
	resp, _ := ts.Client().Do(req)
	resp.Body.Close()

	f, err := lock.Load(lockPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if _, ok := f.Models["Item"]; !ok {
		t.Errorf("models were dropped on save: %v", f.Models)
	}
}

func TestExistingOverridesArePrefilled(t *testing.T) {
	summary := "Already reviewed"
	existing := &lock.File{
		Version:    1,
		Operations: map[string]lock.Operation{"POST /items": {Summary: &summary}},
	}
	srv, _, ts := newServer(t, existing)

	resp := get(t, ts, "/api/state", srv.Token())
	defer resp.Body.Close()

	var state struct {
		Operations []struct {
			Key     string `json:"key"`
			Summary string `json:"summary"`
		} `json:"operations"`
	}
	json.NewDecoder(resp.Body).Decode(&state)

	for _, op := range state.Operations {
		if op.Key == "POST /items" && op.Summary != summary {
			t.Errorf("summary = %q, want the reviewed value", op.Summary)
		}
	}
}

func TestSavedFileHasHeaderAndParses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "scribe.lock")
	if err := lock.Save(path, &lock.File{Ignore: []string{"GET /x"}}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	data, _ := readFile(t, path)

	if !strings.HasPrefix(data, "# scribe.lock") {
		t.Errorf("missing header comment:\n%s", data)
	}
	var f lock.File
	if err := yaml.Unmarshal([]byte(data), &f); err != nil {
		t.Fatalf("saved file does not parse: %v", err)
	}
	if f.Version != 1 {
		t.Errorf("version = %d, want 1", f.Version)
	}
}

func readFile(t *testing.T, path string) (string, error) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b), nil
}
