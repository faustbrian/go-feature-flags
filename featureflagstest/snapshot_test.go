package featureflagstest_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"

	featureflags "github.com/faustbrian/go-feature-flags/v2"
	"github.com/faustbrian/go-feature-flags/v2/featureflagstest"
)

var (
	newCheckout = featureflags.BoolFlag("checkout.new")
	theme       = featureflags.StringFlag("ui.theme")
	pricing     = featureflags.StructuredFlag[pricingConfig]("pricing.config")
)

type pricingConfig struct {
	Currency string `json:"currency"`
}

// checkoutPage stands in for application code that receives its snapshot as
// a dependency.
func checkoutPage(snapshot featureflags.Snapshot, subject string) (string, error) {
	context := featureflags.Context{Tenant: "tenant-a", Subject: subject}
	enabled, err := newCheckout.Evaluate(snapshot, context)
	if err != nil {
		return "", err
	}
	selected, err := theme.Evaluate(snapshot, context)
	if err != nil {
		return "", err
	}
	config, err := pricing.Evaluate(snapshot, context)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("new=%t theme=%s currency=%s", enabled.Value, selected.Value, config.Value.Currency), nil
}

func TestSnapshotPinsValuesForCodeUnderTest(t *testing.T) {
	t.Parallel()

	snapshot := featureflagstest.Snapshot(t, map[string]featureflags.Value{
		"checkout.new":   featureflags.BooleanValue(true),
		"ui.theme":       featureflags.StringValue("dark"),
		"pricing.config": featureflags.StructuredValue(json.RawMessage(`{"currency":"EUR"}`)),
	})
	for _, subject := range []string{"", "customer-1", "customer-2"} {
		got, err := checkoutPage(snapshot, subject)
		if err != nil {
			t.Fatal(err)
		}
		if got != "new=true theme=dark currency=EUR" {
			t.Fatalf("checkoutPage(%q) = %q", subject, got)
		}
	}
	detail, err := newCheckout.Evaluate(snapshot, featureflags.Context{Tenant: "any-tenant"})
	if err != nil || detail.Reason != featureflags.ReasonDefault || detail.Variant != "" {
		t.Fatalf("Evaluate() = %+v, %v", detail, err)
	}

	empty := featureflagstest.Snapshot(t, nil)
	if _, err := newCheckout.Evaluate(empty, featureflags.Context{}); !errors.Is(err, featureflags.ErrNotFound) {
		t.Fatalf("Evaluate(unpinned) error = %v, want ErrNotFound", err)
	}
	if _, err := featureflags.IntegerFlag("checkout.new").Evaluate(snapshot, featureflags.Context{}); err == nil {
		t.Fatal("pinned boolean evaluated as an integer")
	}
}

func TestSnapshotCopiesPinnedValues(t *testing.T) {
	t.Parallel()

	raw := json.RawMessage(`{"currency":"EUR"}`)
	values := map[string]featureflags.Value{"pricing.config": featureflags.StructuredValue(raw)}
	snapshot := featureflagstest.Snapshot(t, values)
	copy(raw, `{"currency":"USD"}`)
	values["pricing.config"] = featureflags.StructuredValue(json.RawMessage(`{"currency":"SEK"}`))
	detail, err := pricing.Evaluate(snapshot, featureflags.Context{})
	if err != nil || detail.Value.Currency != "EUR" {
		t.Fatalf("Evaluate() after caller mutation = %+v, %v", detail, err)
	}
}

func TestSnapshotFailsTestForInvalidPins(t *testing.T) {
	t.Parallel()

	tests := map[string]map[string]featureflags.Value{
		"empty key":          {"": featureflags.BooleanValue(true)},
		"untyped value":      {"checkout.new": {}},
		"invalid json":       {"pricing.config": featureflags.StructuredValue(json.RawMessage(`{"currency":`))},
		"invalid decimal":    {"fee.rate": featureflags.DecimalValue("not-a-number")},
		"key over the limit": {strings.Repeat("k", featureflags.DefaultLimits().MaxKeyBytes+1): featureflags.BooleanValue(true)},
	}
	for name, values := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			recorder := &fatalRecorder{TB: t}
			recorder.run(func(tb testing.TB) { featureflagstest.Snapshot(tb, values) })
			if !recorder.failed || !strings.Contains(recorder.message, "invalid pinned snapshot") {
				t.Fatalf("Snapshot() failed = %t, message = %q", recorder.failed, recorder.message)
			}
		})
	}
}

func TestSnapshotForTenantIsTenantBound(t *testing.T) {
	t.Parallel()

	snapshot := featureflagstest.SnapshotForTenant(t, "tenant-a", map[string]featureflags.Value{
		"checkout.new":   featureflags.BooleanValue(true),
		"ui.theme":       featureflags.StringValue("dark"),
		"pricing.config": featureflags.StructuredValue(json.RawMessage(`{"currency":"EUR"}`)),
	})
	got, err := checkoutPage(snapshot, "customer-1")
	if err != nil || got != "new=true theme=dark currency=EUR" {
		t.Fatalf("checkoutPage() = %q, %v", got, err)
	}
	detail, err := newCheckout.Evaluate(snapshot, featureflags.Context{Tenant: "tenant-a"})
	if err != nil || detail.Reason != featureflags.ReasonDefault || detail.Version != 1 {
		t.Fatalf("Evaluate(bound tenant) = %+v, %v", detail, err)
	}
	for _, tenant := range []string{"tenant-b", ""} {
		if _, err := newCheckout.Evaluate(snapshot, featureflags.Context{Tenant: tenant}); !errors.Is(err, featureflags.ErrTenantMismatch) {
			t.Fatalf("Evaluate(tenant %q) error = %v, want ErrTenantMismatch", tenant, err)
		}
	}
	untenanted := featureflagstest.Snapshot(t, map[string]featureflags.Value{"checkout.new": featureflags.BooleanValue(true)})
	if _, err := newCheckout.Evaluate(untenanted, featureflags.Context{Tenant: "tenant-b"}); err != nil {
		t.Fatalf("untenanted Snapshot rejected a tenant: %v", err)
	}
}

func TestSnapshotForTenantFailsTestForInvalidInput(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		tenant string
		values map[string]featureflags.Value
	}{
		"missing tenant":     {tenant: "", values: nil},
		"missing tenant pin": {tenant: "", values: map[string]featureflags.Value{"checkout.new": featureflags.BooleanValue(true)}},
		"untyped value":      {tenant: "tenant-a", values: map[string]featureflags.Value{"checkout.new": {}}},
		"invalid json":       {tenant: "tenant-a", values: map[string]featureflags.Value{"pricing.config": featureflags.StructuredValue(json.RawMessage(`{`))}},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			recorder := &fatalRecorder{TB: t}
			recorder.run(func(tb testing.TB) { featureflagstest.SnapshotForTenant(tb, test.tenant, test.values) })
			if !recorder.failed || !strings.Contains(recorder.message, "invalid pinned snapshot") {
				t.Fatalf("SnapshotForTenant() failed = %t, message = %q", recorder.failed, recorder.message)
			}
		})
	}
}

// fatalRecorder captures Fatalf and stops the helper goroutine the way
// testing.T does, so failure paths can be asserted without failing t.
type fatalRecorder struct {
	testing.TB
	failed  bool
	message string
}

func (r *fatalRecorder) Helper() {}

func (r *fatalRecorder) Fatalf(format string, arguments ...any) {
	r.failed = true
	r.message = fmt.Sprintf(format, arguments...)
	runtime.Goexit()
}

func (r *fatalRecorder) run(helper func(testing.TB)) {
	var done sync.WaitGroup
	done.Go(func() { helper(r) })
	done.Wait()
}
