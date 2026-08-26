package lock_test

import (
	"path/filepath"
	"testing"

	"github.com/venkatofl/scribe/internal/ir"
	"github.com/venkatofl/scribe/internal/lock"
)

func load(t *testing.T) *lock.File {
	t.Helper()
	f, err := lock.Load(filepath.Join("../../testdata/flask", lock.DefaultName))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return f
}

func api() *ir.API {
	list := ir.Operation{
		Method: "GET", Path: "/v2/catalog/items",
		Params: []ir.Param{{Name: "page", In: ir.InQuery, Schema: &ir.Schema{Type: "string"}}},
	}
	list.Confidence = ir.Certain

	create := ir.Operation{Method: "POST", Path: "/v2/catalog/items"}
	create.Confidence = ir.Certain

	health := ir.Operation{Method: "GET", Path: "/healthz"}
	health.Confidence = ir.Certain

	return &ir.API{
		Operations: []ir.Operation{list, create, health},
		Components: map[string]*ir.Schema{},
		Findings: []ir.Finding{
			{Kind: "untyped_body", Severity: ir.SeverityWarn, Operation: "POST /v2/catalog/items"},
			{Kind: "unknown_response", Severity: ir.SeverityWarn, Operation: "GET /healthz"},
		},
	}
}

func TestMissingLockFileIsNotAnError(t *testing.T) {
	f, err := lock.Load(filepath.Join(t.TempDir(), "scribe.lock"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(f.Operations) != 0 {
		t.Error("expected an empty lock file")
	}
}

func TestIgnoreRemovesOperations(t *testing.T) {
	a := api()
	load(t).Apply(a, "scribe.lock")

	for _, op := range a.Operations {
		if op.Key() == "GET /healthz" {
			t.Fatal("ignored operation was not removed")
		}
	}
	if len(a.Operations) != 2 {
		t.Errorf("operations = %d, want 2", len(a.Operations))
	}
}

func TestOverridesWinAndAreMarkedHuman(t *testing.T) {
	a := api()
	load(t).Apply(a, "scribe.lock")

	var create *ir.Operation
	for i := range a.Operations {
		if a.Operations[i].Key() == "POST /v2/catalog/items" {
			create = &a.Operations[i]
		}
	}
	if create == nil {
		t.Fatal("POST operation missing")
	}
	if create.Summary != "Create a catalog item" {
		t.Errorf("summary = %q", create.Summary)
	}
	if create.RequestBody == nil || create.RequestBody.Ref != "CatalogItem" {
		t.Errorf("request body = %+v, want ref CatalogItem", create.RequestBody)
	}
	if create.Confidence != ir.Certain {
		t.Errorf("confidence = %v, want Certain for human input", create.Confidence)
	}

	var human bool
	for _, p := range create.From {
		if p.Source == ir.SourceHuman {
			human = true
		}
	}
	if !human {
		t.Error("override was not attributed to the human source")
	}
}

func TestParamTypeCorrection(t *testing.T) {
	a := api()
	load(t).Apply(a, "scribe.lock")

	for _, op := range a.Operations {
		if op.Key() != "GET /v2/catalog/items" {
			continue
		}
		p := op.Params[0]
		if p.Schema.Type != "integer" {
			t.Errorf("page type = %q, want integer", p.Schema.Type)
		}
		if !p.Required {
			t.Error("page should be required after the override")
		}
		return
	}
	t.Fatal("GET operation missing")
}

func TestModelsCanBeIntroduced(t *testing.T) {
	a := api()
	load(t).Apply(a, "scribe.lock")

	m, ok := a.Components["CatalogItem"]
	if !ok {
		t.Fatal("CatalogItem was not added")
	}
	if m.Properties["price"].Format != "double" {
		t.Errorf("price format = %q", m.Properties["price"].Format)
	}
	if len(m.Required) != 2 {
		t.Errorf("required = %v, want two fields", m.Required)
	}
}

func TestCorrectedFindingsAreResolved(t *testing.T) {
	a := api()
	load(t).Apply(a, "scribe.lock")

	for _, f := range a.Findings {
		if f.Kind == "untyped_body" {
			t.Error("finding should be resolved by the requestBody override")
		}
		if f.Operation == "GET /healthz" {
			t.Error("findings for ignored operations should be dropped")
		}
	}
}
