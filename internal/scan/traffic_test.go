package scan_test

import (
	"context"
	"testing"

	"github.com/venkatofl/scribe/internal/ir"
	"github.com/venkatofl/scribe/internal/scan"
	"github.com/venkatofl/scribe/internal/traffic"
)

func withTraffic(t *testing.T, opts traffic.ReconcileOptions) *scan.Report {
	t.Helper()
	rep, err := scan.Run(context.Background(), scan.Options{
		Root:        "../../testdata/fastapi",
		Title:       "orders",
		TrafficPath: "../../testdata/traffic/orders.har",
		Traffic:     opts,
	})
	if err != nil {
		t.Fatalf("scan with traffic: %v", err)
	}
	return rep
}

func kindsOf(api *ir.API) map[string]bool {
	out := map[string]bool{}
	for _, f := range api.Findings {
		out[f.Kind] = true
	}
	return out
}

func TestTrafficStageRuns(t *testing.T) {
	rep := withTraffic(t, traffic.ReconcileOptions{})

	if rep.Traffic == nil {
		t.Fatal("traffic result missing from report")
	}
	if rep.Traffic.Exchanges != 12 || rep.Traffic.Matched != 11 || rep.Traffic.Unmatched != 1 {
		t.Errorf("traffic = %+v, want 12 exchanges with 11 matched", rep.Traffic)
	}
}

// The point of the traffic stage: values only observable at runtime.
func TestTrafficInfersEnumFromRealRequests(t *testing.T) {
	rep := withTraffic(t, traffic.ReconcileOptions{})

	op := find(t, rep.API, "GET /v1/orders")
	p := param(t, op, "status")
	if len(p.Schema.Enum) != 4 {
		t.Fatalf("enum = %v, want the four observed values", p.Schema.Enum)
	}
	var fromTraffic bool
	for _, prov := range p.Schema.From {
		if prov.Source == ir.SourceTraffic {
			fromTraffic = true
		}
	}
	if !fromTraffic {
		t.Error("inferred enum is not attributed to traffic")
	}
}

func TestTrafficSurfacesDriftFindings(t *testing.T) {
	rep := withTraffic(t, traffic.ReconcileOptions{})
	kinds := kindsOf(rep.API)

	for _, want := range []string{
		"undocumented_query_param", // clients send ?status=
		"undocumented_field",       // discount_cents in the payload
		"unexpected_null",          // total came back null
		"undocumented_status",      // a real 404
		"shadow_endpoint",          // /refunds exists in traffic only
		"unused_query_param",       // cursor is declared but never sent
		"never_observed",           // /health is never called
	} {
		if !kinds[want] {
			t.Errorf("missing finding %q; got %v", want, kinds)
		}
	}
}

// The Pydantic model is high-confidence, so traffic audits rather than rewrites.
func TestTrafficDoesNotOverwriteDeclaredSchemas(t *testing.T) {
	rep := withTraffic(t, traffic.ReconcileOptions{})

	op := find(t, rep.API, "GET /v1/orders/{order_id}")
	for _, r := range op.Responses {
		if r.Status == 200 && r.Schema.Ref != "Order" {
			t.Errorf("declared response schema = %+v, want the Order reference intact", r.Schema)
		}
	}
}

func TestTrafficFillsUnknownDeleteResponse(t *testing.T) {
	rep := withTraffic(t, traffic.ReconcileOptions{})

	op := find(t, rep.API, "DELETE /v1/orders/{order_id}")
	var has204 bool
	for _, r := range op.Responses {
		if r.Status == 204 {
			has204 = true
		}
	}
	if !has204 {
		t.Errorf("observed 204 was not recorded; responses = %+v", op.Responses)
	}
}

func TestAddShadowEndpointsOptIn(t *testing.T) {
	base := withTraffic(t, traffic.ReconcileOptions{})
	withShadow := withTraffic(t, traffic.ReconcileOptions{AddUnknownEndpoints: true})

	if len(withShadow.API.Operations) != len(base.API.Operations)+1 {
		t.Errorf("operations = %d, want one more than %d",
			len(withShadow.API.Operations), len(base.API.Operations))
	}
	find(t, withShadow.API, "POST /v1/orders/{id}/refunds")
}
