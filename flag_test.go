package featureflags_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	featureflags "github.com/faustbrian/go-feature-flags/v2"
)

type checkoutLimits struct {
	MaxItems int      `json:"max_items"`
	Regions  []string `json:"regions"`
}

func handleSnapshot(t *testing.T) featureflags.Snapshot {
	t.Helper()
	structured := func(raw string) featureflags.Value { return featureflags.StructuredValue(json.RawMessage(raw)) }
	snapshot, err := featureflags.NewSnapshot([]featureflags.Definition{
		{
			Key:       "checkout.redesign",
			Type:      featureflags.TypeBoolean,
			Default:   featureflags.BooleanValue(false),
			Variants:  map[string]featureflags.Value{"on": featureflags.BooleanValue(true)},
			Lifecycle: featureflags.LifecycleActive,
			Strategies: []featureflags.Strategy{featureflags.SetStrategy{
				Name: "beta-subjects", Variant: "on", AllowSubjects: []string{"beta-user"},
			}},
		},
		{Key: "banner.text", Type: featureflags.TypeString, Default: featureflags.StringValue("hello"), Lifecycle: featureflags.LifecycleActive},
		{Key: "cart.max", Type: featureflags.TypeInteger, Default: featureflags.IntegerValue(25), Lifecycle: featureflags.LifecycleActive},
		{Key: "sample.rate", Type: featureflags.TypeFloat, Default: featureflags.FloatValue(0.25), Lifecycle: featureflags.LifecycleActive},
		{Key: "fee.rate", Type: featureflags.TypeDecimal, Default: featureflags.DecimalValue("1.50"), Lifecycle: featureflags.LifecycleActive},
		{
			Key:       "checkout.limits",
			Type:      featureflags.TypeStructured,
			Default:   structured(`{"max_items":10,"regions":["eu"],"added_later":true}`),
			Lifecycle: featureflags.LifecycleActive,
		},
		{
			Key:       "checkout.broken",
			Type:      featureflags.TypeStructured,
			Default:   structured(`{"max_items":"ten"}`),
			Lifecycle: featureflags.LifecycleActive,
		},
	}, featureflags.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func TestTypedHandlesEvaluateWithoutKeysOrTypesAtCallSite(t *testing.T) {
	t.Parallel()

	snapshot := handleSnapshot(t)
	context := featureflags.Context{Tenant: "tenant-a", Subject: "beta-user"}

	redesign := featureflags.BoolFlag("checkout.redesign")
	boolean, err := redesign.Evaluate(snapshot, context)
	if err != nil {
		t.Fatal(err)
	}
	want, err := snapshot.Boolean("checkout.redesign", context)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(boolean, want) || !boolean.Value || boolean.Variant != "on" ||
		boolean.Reason != featureflags.ReasonTargetingMatch || boolean.MatchedStrategy != "beta-subjects" {
		t.Fatalf("BoolFlag.Evaluate() = %+v, Snapshot.Boolean() = %+v", boolean, want)
	}
	other, err := redesign.Evaluate(snapshot, featureflags.Context{Tenant: "tenant-a", Subject: "someone"})
	if err != nil || other.Value || other.Reason != featureflags.ReasonDefault {
		t.Fatalf("BoolFlag.Evaluate(unmatched) = %+v, %v", other, err)
	}

	if detail, err := featureflags.StringFlag("banner.text").Evaluate(snapshot, context); err != nil || detail.Value != "hello" {
		t.Fatalf("StringFlag.Evaluate() = %+v, %v", detail, err)
	}
	if detail, err := featureflags.IntegerFlag("cart.max").Evaluate(snapshot, context); err != nil || detail.Value != 25 {
		t.Fatalf("IntegerFlag.Evaluate() = %+v, %v", detail, err)
	}
	if detail, err := featureflags.FloatFlag("sample.rate").Evaluate(snapshot, context); err != nil || detail.Value != 0.25 {
		t.Fatalf("FloatFlag.Evaluate() = %+v, %v", detail, err)
	}
	if detail, err := featureflags.DecimalFlag("fee.rate").Evaluate(snapshot, context); err != nil || detail.Value != "1.50" {
		t.Fatalf("DecimalFlag.Evaluate() = %+v, %v", detail, err)
	}
	limits, err := featureflags.StructuredFlag[checkoutLimits]("checkout.limits").Evaluate(snapshot, context)
	if err != nil {
		t.Fatal(err)
	}
	if limits.Value.MaxItems != 10 || !reflect.DeepEqual(limits.Value.Regions, []string{"eu"}) || limits.Reason != featureflags.ReasonDefault {
		t.Fatalf("StructuredFlag.Evaluate() = %+v", limits)
	}
	raw, err := featureflags.StructuredFlag[json.RawMessage]("checkout.limits").Evaluate(snapshot, context)
	if err != nil || !json.Valid(raw.Value) || !strings.Contains(string(raw.Value), "added_later") {
		t.Fatalf("StructuredFlag[json.RawMessage].Evaluate() = %s, %v", raw.Value, err)
	}
}

func TestTypedHandleKeyAndType(t *testing.T) {
	t.Parallel()

	tests := []struct {
		key  string
		typ  featureflags.Type
		got  func() (string, featureflags.Type)
		name string
	}{
		{name: "bool", key: "a", typ: featureflags.TypeBoolean, got: func() (string, featureflags.Type) { f := featureflags.BoolFlag("a"); return f.Key(), f.Type() }},
		{name: "string", key: "b", typ: featureflags.TypeString, got: func() (string, featureflags.Type) { f := featureflags.StringFlag("b"); return f.Key(), f.Type() }},
		{name: "integer", key: "c", typ: featureflags.TypeInteger, got: func() (string, featureflags.Type) { f := featureflags.IntegerFlag("c"); return f.Key(), f.Type() }},
		{name: "float", key: "d", typ: featureflags.TypeFloat, got: func() (string, featureflags.Type) { f := featureflags.FloatFlag("d"); return f.Key(), f.Type() }},
		{name: "decimal", key: "e", typ: featureflags.TypeDecimal, got: func() (string, featureflags.Type) { f := featureflags.DecimalFlag("e"); return f.Key(), f.Type() }},
		{name: "structured", key: "f", typ: featureflags.TypeStructured, got: func() (string, featureflags.Type) {
			f := featureflags.StructuredFlag[checkoutLimits]("f")
			return f.Key(), f.Type()
		}},
	}
	for _, test := range tests {
		key, typ := test.got()
		if key != test.key || typ != test.typ {
			t.Errorf("%s: Key() = %q, Type() = %q, want %q, %q", test.name, key, typ, test.key, test.typ)
		}
	}
}

func TestTypedHandleFailures(t *testing.T) {
	t.Parallel()

	snapshot := handleSnapshot(t)
	context := featureflags.Context{Tenant: "tenant-a", Subject: "beta-user"}

	if _, err := featureflags.BoolFlag("missing").Evaluate(snapshot, context); !errors.Is(err, featureflags.ErrNotFound) {
		t.Fatalf("Evaluate(missing) error = %v, want ErrNotFound", err)
	}
	if detail, err := featureflags.StringFlag("checkout.redesign").Evaluate(snapshot, context); err == nil || !strings.Contains(err.Error(), "want string") || detail.Value != "" {
		t.Fatalf("Evaluate(wrong type) = %+v, %v", detail, err)
	}
	if _, err := featureflags.DecimalFlag("banner.text").Evaluate(snapshot, context); err == nil {
		t.Fatal("DecimalFlag evaluated a string feature")
	}
	detail, err := featureflags.StructuredFlag[checkoutLimits]("checkout.broken").Evaluate(snapshot, context)
	if err == nil || !strings.Contains(err.Error(), `feature "checkout.broken"`) || !strings.Contains(err.Error(), "featureflags_test.checkoutLimits") {
		t.Fatalf("Evaluate(undecodable) error = %v", err)
	}
	if !reflect.DeepEqual(detail, featureflags.Detail[checkoutLimits]{}) {
		t.Fatalf("Evaluate(undecodable) detail = %+v, want zero", detail)
	}
	var zero featureflags.Flag[bool]
	if _, err := zero.Evaluate(snapshot, context); err == nil || !strings.Contains(err.Error(), "not initialized") {
		t.Fatalf("zero Flag Evaluate() error = %v", err)
	}
	limits := featureflags.DefaultLimits()
	if _, err := featureflags.BoolFlag("checkout.redesign").Evaluate(snapshot, featureflags.Context{
		Tenant:  "tenant-a",
		Subject: strings.Repeat("x", limits.MaxContextValueBytes+1),
	}); !errors.Is(err, featureflags.ErrContextLimit) {
		t.Fatalf("Evaluate(oversized context) error = %v, want ErrContextLimit", err)
	}
}

func TestTypedHandleKeepsProviderTenantBinding(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	provider := featureflags.NewMemoryProvider(featureflags.DefaultLimits())
	if _, err := provider.Create(ctx, "tenant-a", featureflags.Definition{
		Key:       "checkout.redesign",
		Type:      featureflags.TypeBoolean,
		Default:   featureflags.BooleanValue(true),
		Lifecycle: featureflags.LifecycleActive,
	}, "test"); err != nil {
		t.Fatal(err)
	}
	snapshot, err := provider.Snapshot(ctx, "tenant-a")
	if err != nil {
		t.Fatal(err)
	}
	flag := featureflags.BoolFlag("checkout.redesign")
	if _, err := flag.Evaluate(snapshot, featureflags.Context{Tenant: "tenant-b"}); !errors.Is(err, featureflags.ErrTenantMismatch) {
		t.Fatalf("Evaluate(other tenant) error = %v, want ErrTenantMismatch", err)
	}
	if detail, err := flag.Evaluate(snapshot, featureflags.Context{Tenant: "tenant-a"}); err != nil || !detail.Value || detail.Version != 1 {
		t.Fatalf("Evaluate(bound tenant) = %+v, %v", detail, err)
	}
}
