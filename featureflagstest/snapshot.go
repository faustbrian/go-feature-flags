package featureflagstest

import (
	"context"
	"slices"
	"testing"

	featureflags "github.com/faustbrian/go-feature-flags/v2"
)

// Snapshot returns a validated snapshot that pins each key to its value. Pass
// it to the code under test as a dependency, in place of a provider-backed
// snapshot; nothing global or context-scoped is changed.
//
// Every key becomes an active definition of its value's type with no
// strategies, so evaluation returns the pinned value with ReasonDefault and no
// variant for any subject. Evaluating a key with another type, or a key that
// is not pinned, fails as it does against a provider snapshot. Snapshot fails
// t when a key or value is invalid under featureflags.DefaultLimits.
//
// The snapshot is untenanted: any Context.Tenant, including an empty one,
// evaluates. Production snapshots from a Provider or Fleet are tenant-bound,
// so use SnapshotForTenant when a test must catch a missing or wrong tenant.
func Snapshot(t testing.TB, values map[string]featureflags.Value) featureflags.Snapshot {
	t.Helper()
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	definitions := make([]featureflags.Definition, 0, len(keys))
	for _, key := range keys {
		value := values[key]
		definitions = append(definitions, featureflags.Definition{
			Key:       key,
			Type:      value.Type(),
			Default:   value,
			Lifecycle: featureflags.LifecycleActive,
		})
	}
	snapshot, err := featureflags.NewSnapshot(definitions, featureflags.DefaultLimits())
	if err != nil {
		t.Fatalf("featureflagstest: invalid pinned snapshot: %v", err)
	}
	return snapshot
}

// SnapshotForTenant returns a pinned snapshot bound to tenant, built through
// the memory provider exactly as production snapshots are. Evaluation with any
// other Context.Tenant fails with featureflags.ErrTenantMismatch, so a test
// catches code that passes a missing or wrong tenant. Values pin as in
// Snapshot; SnapshotForTenant fails t when tenant, a key or a value is invalid.
func SnapshotForTenant(t testing.TB, tenant string, values map[string]featureflags.Value) featureflags.Snapshot {
	t.Helper()
	ctx := context.Background()
	provider := featureflags.NewMemoryProvider(featureflags.DefaultLimits())
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		value := values[key]
		if _, err := provider.Create(ctx, tenant, featureflags.Definition{
			Key:       key,
			Type:      value.Type(),
			Default:   value,
			Lifecycle: featureflags.LifecycleActive,
		}, "featureflagstest"); err != nil {
			t.Fatalf("featureflagstest: invalid pinned snapshot: %v", err)
		}
	}
	snapshot, err := provider.Snapshot(ctx, tenant)
	if err != nil {
		t.Fatalf("featureflagstest: invalid pinned snapshot: %v", err)
	}
	return snapshot
}
