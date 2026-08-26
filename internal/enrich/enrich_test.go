package enrich_test

import (
	"context"
	"strings"
	"testing"

	"github.com/venkatofl/scribe/internal/enrich"
	"github.com/venkatofl/scribe/internal/ir"
)

// stubModel returns a canned response and records the prompts it received.
type stubModel struct {
	reply   string
	err     error
	prompts []string
}

func (s *stubModel) Name() string { return "stub" }

func (s *stubModel) Complete(_ context.Context, _, user string) (string, error) {
	s.prompts = append(s.prompts, user)
	return s.reply, s.err
}

func sampleAPI() *ir.API {
	op := ir.Operation{
		Method:      "GET",
		Path:        "/catalog/items",
		OperationID: "listItems",
		Params: []ir.Param{
			{Name: "q", In: ir.InQuery, Schema: &ir.Schema{Type: "string"}},
			{Name: "page", In: ir.InQuery, Schema: &ir.Schema{Type: "string"}},
		},
		Responses: []ir.Response{{Status: 200, Description: "OK"}},
	}
	op.Confidence = ir.Certain
	return &ir.API{Operations: []ir.Operation{op}}
}

func docs() []enrich.Section {
	return []enrich.Section{{
		Title: "GET /catalog/items",
		Body:  "Returns a paginated list of catalog items.\n\n- `q` full text search\n- `page` 1-based page number",
		File:  "README.md",
		Line:  3,
	}}
}

func TestEnrichmentAppliesDescriptions(t *testing.T) {
	api := sampleAPI()
	model := &stubModel{reply: `{
		"summary": "List catalog items",
		"description": "Returns a paginated list.",
		"tags": ["catalog"],
		"params": {"q": {"description": "Full text search", "example": "socks"}},
		"responses": {"200": {"description": "A page of items"}}
	}`}

	res, err := enrich.Run(context.Background(), model, api, docs(), enrich.Options{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Enriched != 1 {
		t.Fatalf("enriched = %d, want 1", res.Enriched)
	}

	op := api.Operations[0]
	if op.Summary != "List catalog items" {
		t.Errorf("summary = %q", op.Summary)
	}
	if op.Params[0].Description != "Full text search" {
		t.Errorf("param description = %q", op.Params[0].Description)
	}
	if op.Params[0].Schema.Example != "socks" {
		t.Errorf("param example = %q", op.Params[0].Schema.Example)
	}
	if op.Responses[0].Description != "A page of items" {
		t.Errorf("response description = %q", op.Responses[0].Description)
	}
}

// The model must never be able to widen the API surface.
func TestEnrichmentDiscardsHallucinatedFacts(t *testing.T) {
	api := sampleAPI()
	model := &stubModel{reply: `{
		"summary": "List items",
		"params": {"tenantId": {"description": "invented parameter"}},
		"responses": {"418": {"description": "invented status"}}
	}`}

	if _, err := enrich.Run(context.Background(), model, api, docs(), enrich.Options{}); err != nil {
		t.Fatalf("Run: %v", err)
	}

	op := api.Operations[0]
	if len(op.Params) != 2 {
		t.Errorf("params = %d, want 2; the model must not add parameters", len(op.Params))
	}
	for _, p := range op.Params {
		if p.Name == "tenantId" {
			t.Error("hallucinated parameter was accepted")
		}
	}
	if len(op.Responses) != 1 {
		t.Errorf("responses = %d, want 1; the model must not add status codes", len(op.Responses))
	}
}

// Descriptions derived from prose must not claim AST-level confidence.
func TestEnrichmentConfidenceStaysBelowAST(t *testing.T) {
	api := sampleAPI()
	model := &stubModel{reply: `{"params": {"q": {"description": "Search"}}}`}

	if _, err := enrich.Run(context.Background(), model, api, docs(), enrich.Options{}); err != nil {
		t.Fatalf("Run: %v", err)
	}

	p := api.Operations[0].Params[0]
	if p.Confidence >= ir.Strong {
		t.Errorf("confidence = %v, want below Strong for doc-derived facts", p.Confidence)
	}
	var fromDoc bool
	for _, prov := range p.From {
		if prov.Source == ir.SourceDoc {
			fromDoc = true
		}
	}
	if !fromDoc {
		t.Error("enriched param has no doc provenance")
	}
}

func TestUnmatchedOperationsAreReported(t *testing.T) {
	api := sampleAPI()
	api.Operations[0].Path = "/nothing/documented/here"
	model := &stubModel{reply: `{"summary": "should not be used"}`}

	res, err := enrich.Run(context.Background(), model, api, docs(), enrich.Options{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Skipped != 1 {
		t.Errorf("skipped = %d, want 1", res.Skipped)
	}
	if len(model.prompts) != 0 {
		t.Error("model was called for an operation with no matching docs")
	}
	if len(res.Findings) == 0 || res.Findings[0].Kind != "undocumented_operation" {
		t.Errorf("findings = %+v, want an undocumented_operation finding", res.Findings)
	}
}

func TestModelFailureIsNotFatal(t *testing.T) {
	api := sampleAPI()
	model := &stubModel{err: context.DeadlineExceeded}

	res, err := enrich.Run(context.Background(), model, api, docs(), enrich.Options{})
	if err != nil {
		t.Fatalf("Run should degrade gracefully, got: %v", err)
	}
	if len(res.Findings) == 0 || res.Findings[0].Kind != "enrichment_failed" {
		t.Errorf("findings = %+v, want an enrichment_failed finding", res.Findings)
	}
}

func TestPromptListsExistingFactsOnly(t *testing.T) {
	api := sampleAPI()
	model := &stubModel{reply: `{}`}

	if _, err := enrich.Run(context.Background(), model, api, docs(), enrich.Options{}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(model.prompts) != 1 {
		t.Fatalf("prompts = %d, want 1", len(model.prompts))
	}
	prompt := model.prompts[0]
	for _, want := range []string{"GET /catalog/items", "do not add to this list", "q (in: query"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt missing %q", want)
		}
	}
}

func TestLoadDocsSplitsOnHeadings(t *testing.T) {
	sections, err := enrich.LoadDocs("../../testdata/flask", nil)
	if err != nil {
		t.Fatalf("LoadDocs: %v", err)
	}
	var titles []string
	for _, s := range sections {
		titles = append(titles, s.Title)
	}
	if len(sections) < 3 {
		t.Fatalf("sections = %v, want the README split by heading", titles)
	}
	for _, want := range []string{"GET /catalog/items", "POST /catalog/items"} {
		var found bool
		for _, s := range sections {
			if s.Title == want {
				found = true
			}
		}
		if !found {
			t.Errorf("missing section %q; got %v", want, titles)
		}
	}
}
