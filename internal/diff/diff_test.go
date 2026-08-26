package diff_test

import (
	"context"
	"testing"

	"github.com/venkatofl/scribe/internal/diff"
	"github.com/venkatofl/scribe/internal/emit/openapi"
	"github.com/venkatofl/scribe/internal/ir"
	"github.com/venkatofl/scribe/internal/scan"
	"github.com/venkatofl/scribe/internal/spec"
)

// baselineFrom scans a fixture and round-trips it through the OpenAPI emitter
// and loader, so the loader is exercised exactly as it is in `scribe diff`.
func baselineFrom(t *testing.T, root string) *ir.API {
	t.Helper()
	api := scanFixture(t, root)
	doc := openapi.Render(api, openapi.Options{Annotate: true})
	data, err := openapi.MarshalYAML(doc)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	loaded, err := spec.Parse(data, "baseline.yaml")
	if err != nil {
		t.Fatalf("parse baseline: %v", err)
	}
	return loaded
}

func scanFixture(t *testing.T, root string) *ir.API {
	t.Helper()
	rep, err := scan.Run(context.Background(), scan.Options{Root: root, Title: "orders", Version: "1.0.0"})
	if err != nil {
		t.Fatalf("scan %s: %v", root, err)
	}
	return rep.API
}

func kinds(r diff.Result) map[string]diff.Change {
	out := map[string]diff.Change{}
	for _, c := range r.Changes {
		out[c.Kind+"|"+c.Operation+c.Subject] = c
	}
	return out
}

func TestRoundTripHasNoDifferences(t *testing.T) {
	base := baselineFrom(t, "../../testdata/fastapi")
	code := scanFixture(t, "../../testdata/fastapi")

	r := diff.Compare(base, code, diff.Options{MinConfidence: 0.6})
	if !r.Empty() {
		t.Fatalf("expected spec and code to agree, got %d changes: %+v", len(r.Changes), r.Changes)
	}
}

func TestDetectsBreakingChanges(t *testing.T) {
	base := baselineFrom(t, "../../testdata/fastapi")
	code := scanFixture(t, "../../testdata/fastapi_v2")

	r := diff.Compare(base, code, diff.Options{MinConfidence: 0.6})
	got := kinds(r)

	want := []string{
		"removed_operation|DELETE /v1/orders/{order_id}",
		"added_required_param|GET /v1/orderstenant_id",
		"removed_field|Order.customer_email",
		"field_type_changed|Order.total",
	}
	for _, key := range want {
		c, ok := got[key]
		if !ok {
			t.Errorf("missing change %q; got %v", key, keysOf(got))
			continue
		}
		if c.Class != diff.Breaking {
			t.Errorf("change %q class = %q, want breaking", key, c.Class)
		}
	}
	if !r.HasBreaking() {
		t.Error("HasBreaking() = false, want true")
	}
}

func TestDetectsAdditiveChanges(t *testing.T) {
	base := baselineFrom(t, "../../testdata/fastapi")
	code := scanFixture(t, "../../testdata/fastapi_v2")

	got := kinds(diff.Compare(base, code, diff.Options{MinConfidence: 0.6}))

	c, ok := got["undocumented_operation|POST /v1/orders/{order_id}/refunds"]
	if !ok {
		t.Fatalf("new endpoint not reported; got %v", keysOf(got))
	}
	if c.Class != diff.Additive {
		t.Errorf("class = %q, want additive", c.Class)
	}
}

// Express handlers yield low-confidence guesses; those must not be asserted as
// differences, otherwise every CI run fails on noise.
func TestLowConfidenceFactsAreIgnored(t *testing.T) {
	base := baselineFrom(t, "../../testdata/express")
	code := scanFixture(t, "../../testdata/express")

	strict := diff.Compare(base, code, diff.Options{MinConfidence: 0.6})
	if !strict.Empty() {
		t.Fatalf("round trip should agree, got: %+v", strict.Changes)
	}
}

func TestSummaryCountsByClass(t *testing.T) {
	base := baselineFrom(t, "../../testdata/fastapi")
	code := scanFixture(t, "../../testdata/fastapi_v2")

	r := diff.Compare(base, code, diff.Options{MinConfidence: 0.6})
	if r.Count(diff.Breaking) < 4 {
		t.Errorf("breaking count = %d, want at least 4", r.Count(diff.Breaking))
	}
	if r.Summary() == "no differences" {
		t.Error("Summary() reported no differences despite breaking changes")
	}
}

func keysOf(m map[string]diff.Change) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
