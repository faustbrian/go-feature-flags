package featureflagstest

import (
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
// variant for any subject. The snapshot is not bound to a tenant, so any
// Context.Tenant evaluates. Evaluating a key with another type, or a key that
// is not pinned, fails as it does against a provider snapshot. Snapshot fails
// t when a key or value is invalid under featureflags.DefaultLimits.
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
