package service_test

import (
	"context"
	"testing"

	"github.com/cuesoftinc/upstat/api/common/internal/service"
)

// PATCH /v1/slos/{id} (#384): fields left out keep their value, and the
// merged SLO must pass the same rules as create.
func TestUpdateSLO(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	owner := e.withOrg(t, "owner@example.com", "Acme")
	slo, err := e.s.CreateSLO(ctx, owner, service.SLOInput{Name: "API availability", SLISource: "check", Target: ptr(99.9)})
	if err != nil {
		t.Fatal(err)
	}

	got, err := e.s.UpdateSLO(ctx, owner, slo.ID, service.SLOPatch{Target: ptr(99.5), Window: ptr("7d")})
	if err != nil {
		t.Fatal(err)
	}
	if got.Target != 99.5 || got.Window != "7d" || got.Name != "API availability" || got.SLISource != "check" {
		t.Fatalf("update: %+v", got)
	}
	list, _ := e.s.ListSLOs(ctx, owner)
	if len(list) != 1 || list[0].Target != 99.5 || list[0].Window != "7d" {
		t.Fatalf("update not stored: %+v", list)
	}

	for name, patch := range map[string]service.SLOPatch{
		"target 100": {Target: ptr(100.0)},
		"target 0":   {Target: ptr(0.0)},
		"bad window": {Window: ptr("weekly")},
		"bad source": {SLISource: ptr("uptime")},
		"blank name": {Name: ptr("  ")},
	} {
		if _, err := e.s.UpdateSLO(ctx, owner, slo.ID, patch); code(err) != "bad_shape" {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if _, err := e.s.UpdateSLO(ctx, owner, slo.ID, service.SLOPatch{MonitorID: ptr("00000000-0000-0000-0000-000000000000")}); code(err) != "not_found" {
		t.Fatalf("unknown monitor: %v", err)
	}
	if _, err := e.s.UpdateSLO(ctx, owner, "00000000-0000-0000-0000-000000000000", service.SLOPatch{Target: ptr(99.0)}); code(err) != "not_found" {
		t.Fatalf("unknown slo: %v", err)
	}
	list, _ = e.s.ListSLOs(ctx, owner)
	if list[0].Target != 99.5 || list[0].Window != "7d" {
		t.Fatalf("a rejected update changed the SLO: %+v", list[0])
	}

	if _, err := e.s.InviteMember(ctx, owner, "member@example.com", "member"); err != nil {
		t.Fatal(err)
	}
	member := e.signIn(t, "member@example.com")
	if _, err := e.s.UpdateSLO(ctx, member, slo.ID, service.SLOPatch{Target: ptr(95.0)}); code(err) != "forbidden" {
		t.Fatalf("member edited an SLO: %v", err)
	}
}
