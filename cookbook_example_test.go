package featureflags_test

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	featureflags "github.com/faustbrian/go-feature-flags/v2"
)

// newCheckout is declared once; call sites evaluate it without repeating the
// key or choosing a value type.
var newCheckout = featureflags.BoolFlag("checkout.new")

// Stable progressive rollout: one PercentageStrategy with a permanent seed.
// Raising only the threshold keeps every subject that was already enabled.
func Example_percentageRollout() {
	ctx := context.Background()
	provider := featureflags.NewMemoryProvider(featureflags.DefaultLimits())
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
		panic(err)
	}
	enabled := func() map[string]bool {
		snapshot, err := provider.Snapshot(ctx, "tenant-a")
		if err != nil {
			panic(err)
		}
		subjects := make(map[string]bool)
		for index := range 1000 {
			subject := fmt.Sprintf("customer-%d", index)
			detail, err := newCheckout.Evaluate(snapshot, featureflags.Context{Tenant: "tenant-a", Subject: subject})
			if err != nil {
				panic(err)
			}
			if detail.Value {
				subjects[subject] = true
			}
		}
		return subjects
	}
	atTen := enabled()

	if _, err := provider.Update(ctx, "tenant-a", rollout(50_000), created.Version, "release-bot"); err != nil {
		panic(err)
	}
	atFifty := enabled()
	kept := 0
	for subject := range atTen {
		if atFifty[subject] {
			kept++
		}
	}
	fmt.Printf("10%%: %d enabled\n50%%: %d enabled, %d of %d earlier subjects kept\n", len(atTen), len(atFifty), kept, len(atTen))
	// Output:
	// 10%: 94 enabled
	// 50%: 504 enabled, 94 of 94 earlier subjects kept
}

type checkoutConfig struct {
	MaxItems int      `json:"max_items"`
	Regions  []string `json:"regions"`
}

// Structured values decode into an application type through a typed handle.
func Example_structuredValue() {
	config := featureflags.StructuredFlag[checkoutConfig]("checkout.config")
	snapshot, err := featureflags.NewSnapshot([]featureflags.Definition{{
		Key:       config.Key(),
		Type:      featureflags.TypeStructured,
		Default:   featureflags.StructuredValue(json.RawMessage(`{"max_items":20,"regions":["eu","us"]}`)),
		Lifecycle: featureflags.LifecycleActive,
	}}, featureflags.DefaultLimits())
	if err != nil {
		panic(err)
	}
	detail, err := config.Evaluate(snapshot, featureflags.Context{Tenant: "tenant-a"})
	if err != nil {
		panic(err)
	}
	fmt.Println(detail.Value.MaxItems, detail.Value.Regions)
	// Output: 20 [eu us]
}

// Tenant allow list with emergency deny: deny entries win over allow entries.
func Example_tenantAllowList() {
	snapshot, err := featureflags.NewSnapshot([]featureflags.Definition{{
		Key:       newCheckout.Key(),
		Type:      featureflags.TypeBoolean,
		Default:   featureflags.BooleanValue(false),
		Variants:  map[string]featureflags.Value{"on": featureflags.BooleanValue(true)},
		Lifecycle: featureflags.LifecycleActive,
		Strategies: []featureflags.Strategy{featureflags.SetStrategy{
			Name:         "pilot-tenants",
			Variant:      "on",
			AllowTenants: []string{"tenant-a", "tenant-b"},
			DenyTenants:  []string{"tenant-b"}, // Emergency deny.
		}},
	}}, featureflags.DefaultLimits())
	if err != nil {
		panic(err)
	}
	for _, tenant := range []string{"tenant-a", "tenant-b", "tenant-c"} {
		detail, err := newCheckout.Evaluate(snapshot, featureflags.Context{Tenant: tenant})
		if err != nil {
			panic(err)
		}
		fmt.Println(tenant, detail.Value, detail.Reason)
	}
	// Output:
	// tenant-a true targeting_match
	// tenant-b false default
	// tenant-c false default
}

// Weekly regional release: an IANA zone and the request's explicit time.
func Example_weeklySchedule() {
	snapshot, err := featureflags.NewSnapshot([]featureflags.Definition{{
		Key:       newCheckout.Key(),
		Type:      featureflags.TypeBoolean,
		Default:   featureflags.BooleanValue(false),
		Variants:  map[string]featureflags.Value{"on": featureflags.BooleanValue(true)},
		Lifecycle: featureflags.LifecycleActive,
		Strategies: []featureflags.Strategy{featureflags.ScheduleStrategy{
			Name:     "helsinki-business-hours",
			Variant:  "on",
			Location: "Europe/Helsinki",
			Windows: []featureflags.WeeklyWindow{{
				Weekday:     time.Monday,
				StartMinute: 9 * 60,
				EndMinute:   17 * 60,
			}},
		}},
	}}, featureflags.DefaultLimits())
	if err != nil {
		panic(err)
	}
	for _, instant := range []string{"2026-12-14T08:30:00Z", "2026-12-14T16:30:00Z"} {
		decisionTime, err := time.Parse(time.RFC3339, instant)
		if err != nil {
			panic(err)
		}
		detail, err := newCheckout.Evaluate(snapshot, featureflags.Context{Tenant: "tenant-a", Time: decisionTime})
		if err != nil {
			panic(err)
		}
		fmt.Println(instant, detail.Value)
	}
	// Output:
	// 2026-12-14T08:30:00Z true
	// 2026-12-14T16:30:00Z false
}

// Request-consistent evaluation: acquire one snapshot at request entry and
// reuse it for every flag in the request.
func Example_requestConsistentEvaluation() {
	ctx := context.Background()
	provider := featureflags.NewMemoryProvider(featureflags.DefaultLimits())
	banner := featureflags.StringFlag("checkout.banner")
	for _, definition := range []featureflags.Definition{
		{Key: newCheckout.Key(), Type: featureflags.TypeBoolean, Default: featureflags.BooleanValue(true), Lifecycle: featureflags.LifecycleActive},
		{Key: banner.Key(), Type: featureflags.TypeString, Default: featureflags.StringValue("Free shipping"), Lifecycle: featureflags.LifecycleActive},
	} {
		if _, err := provider.Create(ctx, "tenant-a", definition, "release-bot"); err != nil {
			panic(err)
		}
	}

	snapshot, err := provider.Snapshot(ctx, "tenant-a") // Once per request.
	if err != nil {
		panic(err)
	}
	request := featureflags.Context{Tenant: "tenant-a", Subject: "customer-123"}
	enabled, err := newCheckout.Evaluate(snapshot, request)
	if err != nil {
		panic(err)
	}
	text, err := banner.Evaluate(snapshot, request)
	if err != nil {
		panic(err)
	}
	fmt.Println(enabled.Value, text.Value)
	// Output: true Free shipping
}

// Scheduled activation: stage the full replacement with its expected version;
// an application-owned scheduler applies due stages.
func Example_scheduledActivation() {
	ctx := context.Background()
	provider := featureflags.NewMemoryProvider(featureflags.DefaultLimits())
	definition := featureflags.Definition{
		Key:       newCheckout.Key(),
		Type:      featureflags.TypeBoolean,
		Default:   featureflags.BooleanValue(false),
		Lifecycle: featureflags.LifecycleActive,
	}
	created, err := provider.Create(ctx, "tenant-a", definition, "release-bot")
	if err != nil {
		panic(err)
	}
	launch := time.Date(2026, time.December, 21, 6, 0, 0, 0, time.UTC)
	definition.Default = featureflags.BooleanValue(true)
	if _, err := provider.StageUpdate(ctx, "tenant-a", definition, created.Version, launch, "release-bot"); err != nil {
		panic(err)
	}

	// The scheduler passes its own clock; nothing is applied before launch.
	for _, now := range []time.Time{launch.Add(-time.Minute), launch} {
		applied, err := provider.ApplyScheduled(ctx, "tenant-a", now, "scheduler")
		if err != nil {
			panic(err)
		}
		snapshot, err := provider.Snapshot(ctx, "tenant-a")
		if err != nil {
			panic(err)
		}
		detail, err := newCheckout.Evaluate(snapshot, featureflags.Context{Tenant: "tenant-a"})
		if err != nil {
			panic(err)
		}
		fmt.Println(len(applied), detail.Value)
	}
	// Output:
	// 0 false
	// 1 true
}
