package lock_test

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/venkatofl/scribe/internal/ir"
	"github.com/venkatofl/scribe/internal/lock"
)

func uncertainAPI() *ir.API {
	weakSchema := &ir.Schema{Type: "string"}
	weakSchema.Confidence = ir.Weak

	strongSchema := &ir.Schema{Type: "integer"}
	strongSchema.Confidence = ir.Strong

	op := ir.Operation{
		Method: "POST", Path: "/items",
		Params: []ir.Param{
			{Name: "guessed", In: ir.InQuery, Schema: weakSchema, Tracked: ir.Tracked{Confidence: ir.Moderate}},
			{Name: "known", In: ir.InPath, Required: true, Schema: strongSchema, Tracked: ir.Tracked{Confidence: ir.Certain}},
		},
		RequestBody: &ir.Schema{Type: "object", Tracked: ir.Tracked{Confidence: ir.Weak}},
		Responses: []ir.Response{
			{Status: 200, Description: "OK", Tracked: ir.Tracked{Confidence: ir.Unknown}},
			{Status: 400, Description: "Bad Request", Tracked: ir.Tracked{Confidence: ir.Strong}},
		},
		Tracked: ir.Tracked{Confidence: ir.Certain},
	}

	return &ir.API{
		Title:      "items",
		Operations: []ir.Operation{op},
		Components: map[string]*ir.Schema{},
		Findings: []ir.Finding{
			{Kind: "untyped_body", Severity: ir.SeverityWarn, Operation: "POST /items", Message: "body shape unknown"},
		},
	}
}

func generate(t *testing.T, api *ir.API, existing *lock.File, opts lock.GenerateOptions) (string, *lock.File) {
	t.Helper()
	data, err := lock.Generate(api, existing, opts)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	var parsed lock.File
	if err := yaml.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("generated file does not parse: %v\n%s", err, data)
	}
	return string(data), &parsed
}

func TestGenerateStubsOnlyUncertainFacts(t *testing.T) {
	_, f := generate(t, uncertainAPI(), nil, lock.GenerateOptions{})

	op, ok := f.Operations["POST /items"]
	if !ok {
		t.Fatal("POST /items was not stubbed")
	}
	if _, ok := op.Params["guessed"]; !ok {
		t.Error("low-confidence param was not stubbed")
	}
	if _, ok := op.Params["known"]; ok {
		t.Error("high-confidence param should not be stubbed")
	}
	if _, ok := op.Responses["200"]; !ok {
		t.Error("unknown response was not stubbed")
	}
	if _, ok := op.Responses["400"]; ok {
		t.Error("well-known response should not be stubbed")
	}
	if op.RequestBody == nil {
		t.Error("weak request body was not stubbed")
	}
}

func TestGenerateIncludesFindingsAsComments(t *testing.T) {
	text, _ := generate(t, uncertainAPI(), nil, lock.GenerateOptions{})

	if !strings.Contains(text, "# warn: body shape unknown") {
		t.Errorf("finding was not surfaced as a comment:\n%s", text)
	}
	if !strings.Contains(text, "version: 1") {
		t.Errorf("version should be an integer, got:\n%s", text)
	}
}

func TestGenerateEmitsNothingWhenEverythingIsKnown(t *testing.T) {
	api := uncertainAPI()
	op := &api.Operations[0]
	op.Params[0].Confidence = ir.Certain
	op.Params[0].Schema.Confidence = ir.Certain
	op.RequestBody.Confidence = ir.Strong
	op.Responses[0].Confidence = ir.Strong
	api.Findings = nil

	_, f := generate(t, api, nil, lock.GenerateOptions{})
	if len(f.Operations) != 0 {
		t.Errorf("operations = %v, want none when nothing needs review", f.Operations)
	}
}

func TestGenerateAllStubsEverything(t *testing.T) {
	api := uncertainAPI()
	api.Operations[0].Params[0].Confidence = ir.Certain
	api.Operations[0].Params[0].Schema.Confidence = ir.Certain

	_, f := generate(t, api, nil, lock.GenerateOptions{All: true})
	op := f.Operations["POST /items"]
	if _, ok := op.Params["known"]; !ok {
		t.Error("-all should stub even confident params")
	}
	if op.Summary == nil {
		t.Error("-all should stub a missing summary")
	}
}

func TestGeneratePreservesExistingOverrides(t *testing.T) {
	summary := "Create an item"
	existing := &lock.File{
		Version: 1,
		Ignore:  []string{"GET /healthz"},
		Operations: map[string]lock.Operation{
			"POST /items": {Summary: &summary},
		},
		Models: map[string]lock.Model{
			"Item": {Required: []string{"sku"}},
		},
	}

	_, f := generate(t, uncertainAPI(), existing, lock.GenerateOptions{})

	if got := f.Operations["POST /items"]; got.Summary == nil || *got.Summary != summary {
		t.Errorf("reviewed summary was lost: %+v", got)
	}
	if len(f.Ignore) != 1 || f.Ignore[0] != "GET /healthz" {
		t.Errorf("ignore list = %v, want it preserved", f.Ignore)
	}
	if _, ok := f.Models["Item"]; !ok {
		t.Error("reviewed model was lost")
	}
}

func TestGenerateStubsUnresolvedModelRefs(t *testing.T) {
	api := uncertainAPI()
	api.Operations[0].RequestBody = &ir.Schema{Ref: "CreateItem", Tracked: ir.Tracked{Confidence: ir.Strong}}

	_, f := generate(t, api, nil, lock.GenerateOptions{})
	if _, ok := f.Models["CreateItem"]; !ok {
		t.Errorf("unresolved ref was not stubbed; models = %v", f.Models)
	}
}

func TestGeneratedStubsRoundTripThroughApply(t *testing.T) {
	api := uncertainAPI()
	data, err := lock.Generate(api, nil, lock.GenerateOptions{})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	// Simulate a reviewer filling in the placeholders.
	filled := strings.ReplaceAll(string(data), "TODO", "filled")

	var f lock.File
	if err := yaml.Unmarshal([]byte(filled), &f); err != nil {
		t.Fatalf("parse filled lock: %v", err)
	}
	f.Apply(api, "scribe.lock")

	op := api.Operations[0]
	if op.Responses[0].Description != "filled" {
		t.Errorf("response description = %q, want the reviewed value", op.Responses[0].Description)
	}
	for _, p := range op.Params {
		if p.Name == "guessed" && p.Confidence != ir.Certain {
			t.Errorf("reviewed param confidence = %v, want Certain", p.Confidence)
		}
	}
}

func TestCountStubs(t *testing.T) {
	data, err := lock.Generate(uncertainAPI(), nil, lock.GenerateOptions{})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if n := lock.CountStubs(data); n == 0 {
		t.Error("CountStubs = 0, want the placeholders to be counted")
	}
}
