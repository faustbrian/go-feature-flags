# Cookbook

[Documentation index](README.md)

Each recipe's code is an excerpt of a compiler-checked example or test. The
full runnable version, with its verified output, is named under the block.
Run root examples with `go test -run '<name>' .` from the repository root;
recipes backed by another package name it, as in
`go test -run '<name>' ./featureflagstest`.

## Typed flag handles

Declare each flag once as a typed handle. Call sites then evaluate it without
repeating the key or choosing a value type, and a definition of another type
is an error rather than a coerced value. `Evaluate` accepts a `Snapshot` or a
`*Fleet`; through a Fleet it keeps the Fleet's freshness check and degraded
policies.

```go
var newCheckout = featureflags.BoolFlag("checkout.new")

detail, err := newCheckout.Evaluate(snapshot, featureflags.Context{
    Tenant:  "tenant-a",
    Subject: "customer-123",
})
if err != nil {
    return err
}
if detail.Value {
    // Serve the new checkout.
}
```

`StringFlag`, `IntegerFlag`, `FloatFlag` and `DecimalFlag` work the same way.
`StructuredFlag[T]` decodes a JSON value into `T`; see
[structured values](#structured-values). Runnable version:
`Example_requestConsistentEvaluation` in
[cookbook_example_test.go](../cookbook_example_test.go).

## Stable progressive rollout

Create one `PercentageStrategy` with a permanent seed and raise only its
threshold. Changing the seed reshuffles assignments. Evaluate with a stable,
opaque subject and the correct tenant.

```go
rollout := func(threshold uint32) featureflags.Definition {
    return featureflags.Definition{
        Key:       newCheckout.Key(),
        Type:      featureflags.TypeBoolean,
        Default:   featureflags.BooleanValue(false),
        Variants:  map[string]featureflags.Value{"on": featureflags.BooleanValue(true)},
        Lifecycle: featureflags.LifecycleActive,
        Strategies: []featureflags.Strategy{featureflags.PercentageStrategy{
            Name:      "progressive",
            Variant:   "on",
            Seed:      "checkout-new-2026",
            Threshold: threshold, // Exclusive ceiling out of 100000.
        }},
    }
}
created, err := provider.Create(ctx, "tenant-a", rollout(10_000), "release-bot")
if err != nil {
    return err
}
// Later: widen to 50% without changing the seed.
_, err = provider.Update(ctx, "tenant-a", rollout(50_000), created.Version, "release-bot")
```

Every subject enabled at 10% stays enabled at 50%. Runnable version:
`Example_percentageRollout`.

## Structured values

Store JSON configuration as a structured value and decode it into an
application type through `StructuredFlag[T]`. JSON fields unknown to `T` are
ignored, and fields of `T` that are missing or renamed in the JSON decode to
zero values, so check required fields. A JSON `null` or a value that does not
decode into `T` is an evaluation error.

```go
type checkoutConfig struct {
    MaxItems int      `json:"max_items"`
    Regions  []string `json:"regions"`
}

var config = featureflags.StructuredFlag[checkoutConfig]("checkout.config")

detail, err := config.Evaluate(snapshot, featureflags.Context{Tenant: "tenant-a"})
if err != nil {
    return err
}
limit := detail.Value.MaxItems
```

Runnable version: `Example_structuredValue`.

## Tenant allow list with emergency deny

Use `SetStrategy`. Deny entries take precedence over allow entries. Keep list
sizes within limits; large dynamic audiences belong in an application-owned
deterministic custom strategy or a precomputed typed fact.

```go
featureflags.SetStrategy{
    Name:         "pilot-tenants",
    Variant:      "on",
    AllowTenants: []string{"tenant-a", "tenant-b"},
    DenyTenants:  []string{"tenant-b"}, // Emergency deny wins.
}
```

With this strategy, `tenant-a` matches and `tenant-b` and `tenant-c` get the
default. Runnable version: `Example_tenantAllowList`.

## Weekly regional release

Use `ScheduleStrategy` with an IANA timezone and pass the request's explicit
decision time in `Context.Time`. Test daylight-saving transitions for the
chosen location. Do not rely on the machine timezone.

```go
featureflags.ScheduleStrategy{
    Name:     "helsinki-business-hours",
    Variant:  "on",
    Location: "Europe/Helsinki",
    Windows: []featureflags.WeeklyWindow{{
        Weekday:     time.Monday,
        StartMinute: 9 * 60,
        EndMinute:   17 * 60,
    }},
}

detail, err := newCheckout.Evaluate(snapshot, featureflags.Context{
    Tenant: "tenant-a",
    Time:   requestTime, // Never time.Now() inside the strategy.
})
```

Runnable version: `Example_weeklySchedule`.

## Request-consistent evaluation

Acquire one tenant snapshot at request entry, then reuse it for every flag and
batch. Do not reacquire snapshots between prerequisite and dependent reads.

```go
snapshot, err := provider.Snapshot(ctx, "tenant-a") // Once per request.
if err != nil {
    return err
}
request := featureflags.Context{Tenant: "tenant-a", Subject: "customer-123"}
enabled, err := newCheckout.Evaluate(snapshot, request)
if err != nil {
    return err
}
text, err := banner.Evaluate(snapshot, request)
```

Runnable version: `Example_requestConsistentEvaluation`.

## Scheduled activation

Stage the full replacement definition with its expected version. An
application-owned scheduler calls `ApplyScheduled(ctx, tenant, now, actor)`.
On shutdown, cancel and join that scheduler before closing the provider.

```go
definition.Default = featureflags.BooleanValue(true)
_, err := provider.StageUpdate(ctx, "tenant-a", definition, created.Version, launch, "release-bot")
if err != nil {
    return err
}

// In the scheduler loop, with the scheduler's own clock:
applied, err := provider.ApplyScheduled(ctx, "tenant-a", now, "scheduler")
```

Nothing is applied before `launch`. Runnable version:
`Example_scheduledActivation`.

## Pinning flags in application tests

Build a fixed snapshot with `featureflagstest.SnapshotForTenant` and pass it
to the code under test as a dependency. Nothing global or context-scoped
changes, so tests stay parallel-safe. The snapshot is tenant-bound like a
production one, so code that passes a missing or wrong tenant fails with
`ErrTenantMismatch`. `featureflagstest.Snapshot` is the untenanted variant for
code that has no tenant.

```go
func TestCheckoutPage(t *testing.T) {
    snapshot := featureflagstest.SnapshotForTenant(t, "tenant-a", map[string]featureflags.Value{
        "checkout.new": featureflags.BooleanValue(true),
        "ui.theme":     featureflags.StringValue("dark"),
    })
    page := renderCheckout(snapshot, "customer-1")
    // Assert on page.
}
```

Every pinned key evaluates to its value with `ReasonDefault` for any subject.
An invalid tenant, key or value fails the test. Runnable versions:
`go test -run 'TestSnapshotForTenantIsTenantBound|TestSnapshotPinsValuesForCodeUnderTest' ./featureflagstest`
([featureflagstest/snapshot_test.go](../featureflagstest/snapshot_test.go)).

## Provider conformance

Custom durable backends implement `DocumentBackend`, then wrap it with
`NewDurableProvider`. Run `featureflagstest.RunProvider` against isolated state
to prove management semantics.

```go
func TestProviderConformance(t *testing.T) {
    featureflagstest.RunProvider(t, func(t *testing.T) featureflags.Provider {
        t.Helper()
        return newIsolatedProvider(t) // Fresh state; register cleanup with t.
    })
}
```

Runnable version: `go test -run TestProviderConformance ./memory`
([memory/conformance_test.go](../memory/conformance_test.go)).
