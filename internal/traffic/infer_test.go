package traffic_test

import (
	"testing"

	"github.com/venkatofl/scribe/internal/ir"
	"github.com/venkatofl/scribe/internal/traffic"
)

func node(t *testing.T, docs ...string) *traffic.Node {
	t.Helper()
	n := traffic.NewNode()
	for _, d := range docs {
		if !n.ObserveJSON([]byte(d)) {
			t.Fatalf("failed to observe %q", d)
		}
	}
	return n
}

func schemaOf(t *testing.T, n *traffic.Node) *ir.Schema {
	t.Helper()
	return n.Schema(ir.Provenance{Source: ir.SourceTraffic}, traffic.InferOptions{})
}

func TestInfersScalarTypes(t *testing.T) {
	s := schemaOf(t, node(t, `{"count":3,"ratio":1.5,"ok":true,"name":"ada"}`))

	want := map[string]string{"count": "integer", "ratio": "number", "ok": "boolean", "name": "string"}
	for field, kind := range want {
		if got := s.Properties[field]; got == nil || got.Type != kind {
			t.Errorf("%s = %+v, want type %s", field, got, kind)
		}
	}
}

// A whole number seen once must not lock the field to integer forever.
func TestIntegerWidensToNumber(t *testing.T) {
	s := schemaOf(t, node(t, `{"total":10}`, `{"total":10.5}`))

	if s.Properties["total"].Type != "number" {
		t.Errorf("total = %q, want number once a fractional value appears", s.Properties["total"].Type)
	}
}

func TestDetectsNullability(t *testing.T) {
	s := schemaOf(t, node(t, `{"note":"hi"}`, `{"note":null}`))

	if !s.Properties["note"].Nullable {
		t.Error("note should be nullable after a null was observed")
	}
}

func TestRequiredOnlyWhenAlwaysPresent(t *testing.T) {
	s := schemaOf(t, node(t, `{"a":1,"b":2}`, `{"a":1}`))

	if len(s.Required) != 1 || s.Required[0] != "a" {
		t.Errorf("required = %v, want only a", s.Required)
	}
}

func TestEnumInferredFromRepeatedValues(t *testing.T) {
	n := traffic.NewNode()
	for _, v := range []string{"paid", "pending", "paid", "shipped", "pending", "paid"} {
		n.Observe(v)
	}
	s := schemaOf(t, n)

	if len(s.Enum) != 3 {
		t.Fatalf("enum = %v, want three distinct values", s.Enum)
	}
}

// Values that never repeat are free text, not an enumeration.
func TestNoEnumForUniqueValues(t *testing.T) {
	n := traffic.NewNode()
	for _, v := range []string{"a", "b", "c", "d", "e", "f"} {
		n.Observe(v)
	}
	if s := schemaOf(t, n); len(s.Enum) != 0 {
		t.Errorf("enum = %v, want none for all-unique values", s.Enum)
	}
}

func TestStringFormatsDetected(t *testing.T) {
	cases := map[string][]string{
		"uuid":      {"3f6b1c2e-9a41-4d55-8c77-1b2a3d4e5f60", "7c2d8e10-4b33-42aa-9f10-22ab33cd44ef"},
		"date-time": {"2026-08-01T10:00:00Z", "2026-08-02T11:30:00Z"},
		"email":     {"ada@example.com", "grace@example.com"},
	}
	for want, values := range cases {
		n := traffic.NewNode()
		for _, v := range values {
			n.Observe(v)
		}
		if got := schemaOf(t, n).Format; got != want {
			t.Errorf("format = %q, want %q", got, want)
		}
	}
}

// One sample is far weaker evidence than twenty.
func TestConfidenceScalesWithSampleCount(t *testing.T) {
	one := schemaOf(t, node(t, `{"a":1}`))
	many := node(t, `{"a":1}`, `{"a":2}`, `{"a":3}`, `{"a":4}`, `{"a":5}`)

	if one.Confidence >= schemaOf(t, many).Confidence {
		t.Errorf("single-sample confidence %v should be below multi-sample", one.Confidence)
	}
}

func TestMatchPrefersFewestWildcards(t *testing.T) {
	ops := []ir.Operation{
		{Method: "GET", Path: "/users/{id}"},
		{Method: "GET", Path: "/users/me"},
	}
	idx, _ := traffic.Match(ops, "GET", "/users/me")
	if idx != 1 {
		t.Errorf("matched %d, want the literal /users/me", idx)
	}
}

func TestMatchBindsPathVariables(t *testing.T) {
	ops := []ir.Operation{{Method: "GET", Path: "/orders/{orderId}/items/{itemId}"}}

	idx, binds := traffic.Match(ops, "GET", "/orders/42/items/7")
	if idx != 0 {
		t.Fatalf("no match")
	}
	if binds["orderId"] != "42" || binds["itemId"] != "7" {
		t.Errorf("bindings = %v", binds)
	}
}

func TestMatchRejectsDifferentSegmentCounts(t *testing.T) {
	ops := []ir.Operation{{Method: "GET", Path: "/orders/{id}"}}

	if idx, _ := traffic.Match(ops, "GET", "/orders/42/items"); idx >= 0 {
		t.Error("a longer path must not match a shorter template")
	}
	if idx, _ := traffic.Match(ops, "POST", "/orders/42"); idx >= 0 {
		t.Error("method must be part of the match")
	}
}

func TestTemplatizeReplacesIdentifiers(t *testing.T) {
	cases := map[string]string{
		"/orders/42/refunds":                           "/orders/{id}/refunds",
		"/orders/3f6b1c2e-9a41-4d55-8c77-1b2a3d4e5f60": "/orders/{id}",
		"/health": "/health",
	}
	for in, want := range cases {
		if got := traffic.Templatize(in); got != want {
			t.Errorf("Templatize(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseHARRejectsNonHAR(t *testing.T) {
	if _, err := traffic.ParseHAR([]byte(`{"hello":"world"}`), "x.json"); err == nil {
		t.Error("expected an error for a document with no entries")
	}
}

func TestHARRoundTrip(t *testing.T) {
	original := []traffic.Exchange{{
		Method: "POST", Path: "/items",
		Query:    map[string][]string{"dry": {"true"}},
		ReqMime:  "application/json",
		ReqBody:  []byte(`{"sku":"A"}`),
		Status:   201,
		RespMime: "application/json",
		RespBody: []byte(`{"id":1}`),
	}}

	data, err := traffic.MarshalHAR(original)
	if err != nil {
		t.Fatalf("MarshalHAR: %v", err)
	}
	parsed, err := traffic.ParseHAR(data, "round.har")
	if err != nil {
		t.Fatalf("ParseHAR: %v", err)
	}
	if len(parsed) != 1 {
		t.Fatalf("entries = %d, want 1", len(parsed))
	}
	got := parsed[0]
	if got.Method != "POST" || got.Path != "/items" || got.Status != 201 {
		t.Errorf("round trip lost data: %+v", got)
	}
	if string(got.RespBody) != `{"id":1}` {
		t.Errorf("response body = %q", got.RespBody)
	}
	if got.Query["dry"][0] != "true" {
		t.Errorf("query = %v", got.Query)
	}
}

func TestLoadFromFixture(t *testing.T) {
	ex, err := traffic.Load("../../testdata/traffic/orders.har")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(ex) != 12 {
		t.Errorf("exchanges = %d, want 12", len(ex))
	}
}
