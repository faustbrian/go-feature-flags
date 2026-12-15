package featureflags

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

// TestFlagEvaluatesThroughFleetPolicies proves a handle keeps the Fleet's
// freshness check and per-flag degraded policies instead of bypassing them
// through the retained snapshot.
func TestFlagEvaluatesThroughFleetPolicies(t *testing.T) {
	now := time.Date(2026, 8, 9, 10, 0, 0, 0, time.UTC)
	clock := &fleetTestClock{now: now}
	loader := &fleetTestLoader{candidates: []SnapshotCandidate{{
		Snapshot:   fleetBooleanSnapshot(t, "tenant-a", "checkout", false),
		Revision:   "7",
		Provenance: "primary",
		SourceTime: now,
	}}}
	config := validFleetConfig(clock, loader)
	config.Policies = map[string]FlagPolicy{
		"checkout": {Mode: DegradedDefault, Default: BooleanValue(true)},
	}
	fleet, err := NewFleet(config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fleet.Bootstrap(context.Background()); err != nil {
		t.Fatal(err)
	}
	checkout := BoolFlag("checkout")
	request := Context{Tenant: "tenant-a"}

	fresh, err := checkout.Evaluate(fleet, request)
	if err != nil {
		t.Fatal(err)
	}
	direct, err := fleet.Boolean("checkout", request)
	if err != nil || !reflect.DeepEqual(fresh, direct) || fresh.Value || fresh.Reason != ReasonDefault {
		t.Fatalf("fresh Evaluate() = %+v, Fleet.Boolean() = %+v, %v", fresh, direct, err)
	}
	if _, err := checkout.Evaluate(fleet, Context{Tenant: "tenant-b"}); !errors.Is(err, ErrTenantMismatch) {
		t.Fatalf("Evaluate(other tenant) error = %v, want ErrTenantMismatch", err)
	}

	clock.Set(now.Add(config.FreshFor + time.Second))
	degraded, err := checkout.Evaluate(fleet, request)
	if err != nil || !degraded.Value || degraded.Reason != ReasonDegradedDefault {
		t.Fatalf("stale Evaluate() = %+v, %v, want degraded default true", degraded, err)
	}
	if _, err := BoolFlag("unconfigured").Evaluate(fleet, request); !errors.Is(err, ErrSnapshotStale) {
		t.Fatalf("stale Evaluate(no policy) error = %v, want ErrSnapshotStale", err)
	}
	if _, err := StringFlag("checkout").Evaluate(fleet, request); !errors.Is(err, ErrInvalidValue) {
		t.Fatalf("stale Evaluate(wrong type) error = %v, want ErrInvalidValue", err)
	}
}
