package featureflags

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sync"
	"sync/atomic"
	"time"
)

const (
	maxFleetIdentityLength          = 128
	maxFleetWaiters                 = 65_536
	maxFleetProviderLoads           = 1_024
	maxFleetConcurrentProviderLoads = 1_024
	maxFleetInvalidationStreams     = 10_000
)

var (
	// ErrNoUsableSnapshot identifies feature flag fleet has no usable snapshot.
	ErrNoUsableSnapshot = errors.New("feature flag fleet has no usable snapshot")
	// ErrMalformedSnapshot identifies feature flag fleet snapshot is malformed.
	ErrMalformedSnapshot = errors.New("feature flag fleet snapshot is malformed")
	// ErrSnapshotStale identifies feature flag fleet snapshot is too stale.
	ErrSnapshotStale = errors.New("feature flag fleet snapshot is too stale")
	// ErrSnapshotFuture identifies feature flag fleet snapshot source time exceeds allowed
	// clock skew.
	ErrSnapshotFuture = errors.New("feature flag fleet snapshot source time exceeds allowed clock skew")
	// ErrUnsafeFlagPolicy identifies feature flag fleet policy is unsafe for a security-
	// sensitive flag.
	ErrUnsafeFlagPolicy = errors.New("feature flag fleet policy is unsafe for a security-sensitive flag")
	// ErrRefreshLoadLimit identifies feature flag fleet provider load limit exceeded.
	ErrRefreshLoadLimit = errors.New("feature flag fleet provider load limit exceeded")
	// ErrRefreshWaiterLimit identifies feature flag fleet refresh waiter limit exceeded.
	ErrRefreshWaiterLimit = errors.New("feature flag fleet refresh waiter limit exceeded")
	// ErrFleetStopped identifies feature flag fleet is stopped.
	ErrFleetStopped = errors.New("feature flag fleet is stopped")
	// ErrSnapshotReordered identifies feature flag fleet snapshot is older than the active
	// revision.
	ErrSnapshotReordered = errors.New("feature flag fleet snapshot is older than the active revision")
	// ErrInvalidInvalidation identifies feature flag fleet invalidation is invalid.
	ErrInvalidInvalidation = errors.New("feature flag fleet invalidation is invalid")
	// ErrInvalidationStreams identifies feature flag fleet invalidation stream limit
	// exceeded.
	ErrInvalidationStreams = errors.New("feature flag fleet invalidation stream limit exceeded")
)

// SnapshotCandidate carries a complete graph and source metadata. Custom loaders
// must identify the complete state without revision reuse and supply authoritative
// source time. ProviderSnapshotLoader instead uses fetch time and canonical export
// identity, with its documented ordering limitations. Fleet validates the graph
// before activation, not the authenticity of this metadata.
type SnapshotCandidate struct {
	// Snapshot is the complete tenant-bound graph; custom strategies must remain immutable.
	Snapshot Snapshot
	// Revision is opaque complete-state identity, not an ordered counter or authenticated
	// digest.
	Revision string
	// Provenance is visible source identity, bounded but not authenticated/redacted.
	Provenance string
	// SourceTime is source age metadata; ProviderSnapshotLoader stamps fetch time.
	SourceTime time.Time
}

// SnapshotLoader loads one complete replacement candidate. Implementations
// must not return partial state as a successful candidate.
type SnapshotLoader interface {
	// Load loads complete state with the supplied context; implementations must bound work.
	Load(context.Context, string) (SnapshotCandidate, error)
}

// SnapshotLoadFunc adapts a function to SnapshotLoader.
type SnapshotLoadFunc func(context.Context, string) (SnapshotCandidate, error)

// Load loads complete state with the supplied context; implementations must bound work.
func (function SnapshotLoadFunc) Load(ctx context.Context, tenant string) (SnapshotCandidate, error) {
	return function(ctx, tenant)
}

// ProviderSnapshotLoader adapts the native Provider contract and derives a
// canonical-export revision from the fully validated snapshot, including group
// attachment precedence. Custom nonportable strategies or authoritative commit
// timestamps need a provider-owned SnapshotLoader.
type ProviderSnapshotLoader struct {
	provider   Provider
	clock      CacheClock
	provenance string
}

// NewProviderSnapshotLoader constructs a provider adapter with bounded public
// provenance metadata.
func NewProviderSnapshotLoader(provider Provider, clock CacheClock, provenance string) (*ProviderSnapshotLoader, error) {
	if provider == nil || clock == nil || provenance == "" || cmp.Compare(len(provenance), maxFleetIdentityLength) == 1 {
		return nil, fmt.Errorf("provider loader dependencies and provenance are invalid")
	}
	return &ProviderSnapshotLoader{provider: provider, clock: clock, provenance: provenance}, nil
}

// Load returns a complete candidate without a second provider read. SourceTime
// is fetch time, not authoritative commit time; only portable strategies export.
func (loader *ProviderSnapshotLoader) Load(ctx context.Context, tenant string) (SnapshotCandidate, error) {
	snapshot, err := loader.provider.Snapshot(ctx, tenant)
	if err != nil {
		return SnapshotCandidate{}, err
	}
	definitions := make([]Definition, 0, len(snapshot.definitions))
	for _, definition := range snapshot.definitions {
		definitions = append(definitions, definition)
	}
	groups := make([]GroupDefinition, 0, len(snapshot.groups))
	for _, group := range snapshot.groups {
		groups = append(groups, group)
	}
	document, err := Export(definitions, groups, snapshot.limits)
	if err != nil {
		return SnapshotCandidate{}, err
	}
	digest := sha256.Sum256(document)
	return SnapshotCandidate{
		Snapshot: snapshot, Revision: fmt.Sprintf("%x", digest),
		Provenance: loader.provenance, SourceTime: loader.clock.Now().Round(0),
	}, nil
}

// SnapshotCache is an optional durable or distributed last-known-good store.
// Cache ownership and shutdown remain with the caller.
type SnapshotCache interface {
	// Load loads complete state with the supplied context; implementations must bound work.
	Load(context.Context, string) (SnapshotCandidate, bool, error)
	// Store stores the complete candidate; storage ownership remains external.
	Store(context.Context, string, SnapshotCandidate) error
}

// InvalidationWatcher delivers one tenant's invalidations in source order.
// Next must unblock when its context is cancelled. Reconnection, retry, and
// transport ownership remain with the implementation.
type InvalidationWatcher interface {
	// Next returns the next hint or error and must unblock on cancellation.
	Next(context.Context, string) (Invalidation, error)
}

// InvalidationWatchFunc adapts a function to InvalidationWatcher.
type InvalidationWatchFunc func(context.Context, string) (Invalidation, error)

// Next returns the next hint or error and must unblock on cancellation.
func (function InvalidationWatchFunc) Next(ctx context.Context, tenant string) (Invalidation, error) {
	return function(ctx, tenant)
}

// RefreshOperation is one complete provider load.
type RefreshOperation func(context.Context) (SnapshotCandidate, error)

// RefreshExecutor composes caller-owned retry, breaker, bulkhead, throttle,
// concurrency-limit, cache, and shared-budget policies around provider work.
// Fleet still enforces MaxProviderLoads even if an executor retries.
type RefreshExecutor interface {
	// Execute runs operation attempts synchronously; no calls may outlive this method.
	Execute(context.Context, RefreshOperation) (SnapshotCandidate, error)
}

// RefreshExecuteFunc adapts a function to RefreshExecutor.
type RefreshExecuteFunc func(context.Context, RefreshOperation) (SnapshotCandidate, error)

// Execute runs operation attempts synchronously; no calls may outlive this method.
func (function RefreshExecuteFunc) Execute(ctx context.Context, operation RefreshOperation) (SnapshotCandidate, error) {
	return function(ctx, operation)
}

// FleetFailureClassifier maps caller-owned resilience rejection errors into a
// bounded fleet status code. Fleet-owned validation and cancellation errors
// always retain their built-in classification.
type FleetFailureClassifier interface {
	// Classify returns a supported bounded failure code without retaining raw errors.
	Classify(error) FleetFailureCode
}

// FleetFailureClassifyFunc adapts a function to FleetFailureClassifier.
type FleetFailureClassifyFunc func(error) FleetFailureCode

// Classify returns a supported bounded failure code without retaining raw errors.
func (function FleetFailureClassifyFunc) Classify(err error) FleetFailureCode {
	return function(err)
}

// FleetSleeper provides cancelable refresh scheduling.
type FleetSleeper interface {
	// Sleep waits a delay and must stop on cancellation.
	Sleep(context.Context, time.Duration) error
}

// FleetJitter derives a bounded delay for one replica and refresh sequence.
type FleetJitter interface {
	// Delay returns a deterministic delay within the inclusive requested bound.
	Delay(string, uint64, time.Duration) (time.Duration, error)
}

type systemFleetSleeper struct{}

func (systemFleetSleeper) Sleep(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer func() {
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
	}()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// DeterministicFleetJitter spreads replicas without ambient randomness.
type DeterministicFleetJitter struct{}

// Delay returns a stable value in the inclusive configured bound.
func (DeterministicFleetJitter) Delay(replica string, sequence uint64, maximum time.Duration) (time.Duration, error) {
	if replica == "" || cmp.Compare(len(replica), maxFleetIdentityLength) == 1 || sequence == 0 || cmp.Compare(maximum, time.Duration(0)) == -1 {
		return 0, fmt.Errorf("fleet jitter input is invalid")
	}
	if maximum == 0 {
		return 0, nil
	}
	hash := sha256.New()
	_, _ = hash.Write([]byte("go-feature-flags/fleet-jitter/v1"))
	_, _ = hash.Write([]byte(replica))
	var encoded [8]byte
	binary.BigEndian.PutUint64(encoded[:], sequence)
	_, _ = hash.Write(encoded[:])
	sum := hash.Sum(nil)
	// #nosec G115 -- negative maximum is rejected above; time.Duration is at most MaxInt64
	value := binary.BigEndian.Uint64(sum[:8]) % (uint64(maximum) + 1)
	// #nosec G115 -- the modulo result is in [0, maximum], within the duration range
	return time.Duration(value), nil
}

// DegradedMode defines the explicit per-flag behavior while no fresh snapshot
// is available.
type DegradedMode uint8

const (
	// DegradedFailClosed returns ErrSnapshotStale rather than a value.
	DegradedFailClosed DegradedMode = iota + 1
	// DegradedFailOpen synthesizes true only for boolean flags.
	DegradedFailOpen
	// DegradedDefault uses the explicitly configured validated typed default.
	DegradedDefault
	// DegradedLastKnownGood uses retained state only within its age bound.
	DegradedLastKnownGood
)

// FlagPolicy controls one flag during a provider outage or stale period.
type FlagPolicy struct {
	// Mode selects explicit degraded behavior; zero is invalid.
	Mode DegradedMode
	// Default is used for DegradedDefault and validated when evaluated.
	Default Value
	// MaxStaleness bounds last-known-good age; non-positive inherits the fleet maximum.
	MaxStaleness time.Duration
	// SecuritySensitive rejects fail-open/default modes, not authorization decisions.
	SecuritySensitive bool
}

// FleetConfig contains finite process-local limits. Clock must support
// concurrent calls; Fleet prevents a later clock rollback from reviving
// freshness. MaxProviderLoads limits attempts made by one executor call, while
// MaxConcurrentProviderLoads limits physical loader calls in one Fleet.
// MaxFutureSkew bounds future provider source time. Cluster- or pod-wide retry,
// concurrency, and load budgets belong in the shared RefreshExecutor. Fleet
// does not provide cluster-wide exclusion or authorization semantics.
type FleetConfig struct {
	// Tenant is the fixed nonempty tenant, bounded at 128 bytes.
	Tenant string
	// ReplicaID is nonempty jitter identity, bounded at 128 bytes.
	ReplicaID string
	// Loader is retained; concurrent calls must honor cancellation and bound work.
	Loader SnapshotLoader
	// Cache is optional caller-owned last-known-good storage; Fleet never closes it.
	Cache SnapshotCache
	// Watcher is optional caller-owned delivery; Next failure ends the watch loop.
	Watcher InvalidationWatcher
	// Executor is optional synchronous resilience; no work may outlive Execute.
	Executor RefreshExecutor
	// FailureClassifier is optional trusted classification; unknown results become provider
	// failure.
	FailureClassifier FleetFailureClassifier
	// Clock is retained; concurrent calls must be bounded and panic-free.
	Clock CacheClock
	// Sleeper is optional scheduling; nil selects a cancelable timer.
	Sleeper FleetSleeper
	// Jitter is optional scheduling; nil selects deterministic replica jitter.
	Jitter FleetJitter
	// RefreshInterval is the positive periodic base delay.
	RefreshInterval time.Duration
	// MinRefreshInterval is the positive local refresh floor, no greater than
	// RefreshInterval.
	MinRefreshInterval time.Duration
	// MaxRefreshJitter is the nonnegative inclusive periodic delay addition.
	MaxRefreshJitter time.Duration
	// LoadTimeout bounds derived load/cache contexts, not forced callback completion.
	LoadTimeout time.Duration
	// FreshFor is the positive inclusive fresh source age.
	FreshFor time.Duration
	// MaxStaleness is the inclusive admitted stale source age, at least FreshFor.
	MaxStaleness time.Duration
	// MaxFutureSkew permits nonnegative future source-clock skew.
	MaxFutureSkew time.Duration
	// ConvergenceWindow is a reporting window, not proof of remote convergence.
	ConvergenceWindow time.Duration
	// MaxWaiters bounds attached refresh followers, not the leader.
	MaxWaiters int
	// MaxProviderLoads bounds attempts per executor call, including rejected attempts.
	MaxProviderLoads int
	// MaxConcurrentProviderLoads bounds simultaneous physical loader calls in this Fleet
	// only.
	MaxConcurrentProviderLoads int
	// MaxInvalidationStreams bounds retained per-stream sequence entries.
	MaxInvalidationStreams int
	// MaxPolicies bounds configured per-flag degraded policies.
	MaxPolicies int
	// AllowEmptyBootstrap permits empty candidate graphs, including later refresh validation.
	AllowEmptyBootstrap bool
	// AllowStaleBootstrap permits bootstrap age beyond FreshFor up to MaxStaleness.
	AllowStaleBootstrap bool
	// Policies is copied at construction; Value defaults preserve immutable semantics.
	Policies map[string]FlagPolicy
}

// FleetState is the low-cardinality lifecycle state of one tenant fleet.
type FleetState string

const (
	// FleetCold reports no successful activation yet.
	FleetCold FleetState = "cold"
	// FleetReady reports an active snapshot within FreshFor.
	FleetReady FleetState = "ready"
	// FleetDegraded reports retained state older than FreshFor.
	FleetDegraded FleetState = "degraded"
	// FleetStopped rejects new lifecycle work, not snapshot evaluation.
	FleetStopped FleetState = "stopped"
)

// ActiveSnapshot is an immutable snapshot plus explicit age, revision, and
// provenance metadata.
type ActiveSnapshot struct {
	// Snapshot is the complete tenant-bound graph; custom strategies must remain immutable.
	Snapshot Snapshot
	// Revision is opaque complete-state identity, not an ordered counter or authenticated
	// digest.
	Revision string
	// Provenance is visible source identity, bounded but not authenticated/redacted.
	Provenance string
	// SourceTime is source age metadata; ProviderSnapshotLoader stamps fetch time.
	SourceTime time.Time
	// ActivatedAt is local activation time, not a provider commit time.
	ActivatedAt time.Time
}

// Age reports non-negative source age and tolerates wall-clock rollback.
func (snapshot ActiveSnapshot) Age(now time.Time) time.Duration {
	return boundedAge(now, snapshot.SourceTime)
}

// FleetFailureCode is a bounded low-cardinality operational failure.
type FleetFailureCode string

const (
	// FleetFailureNone is the no-failure stable classification.
	FleetFailureNone FleetFailureCode = ""
	// FleetFailureProvider is the provider failure stable classification.
	FleetFailureProvider FleetFailureCode = "provider_failure"
	// FleetFailureInvalidSnapshot is the invalid snapshot stable classification.
	FleetFailureInvalidSnapshot FleetFailureCode = "invalid_snapshot"
	// FleetFailureStaleSnapshot is the stale snapshot stable classification.
	FleetFailureStaleSnapshot FleetFailureCode = "stale_snapshot"
	// FleetFailureLoadLimit is the provider load limit stable classification.
	FleetFailureLoadLimit FleetFailureCode = "provider_load_limit"
	// FleetFailureWaiterLimit is the waiter limit stable classification.
	FleetFailureWaiterLimit FleetFailureCode = "waiter_limit"
	// FleetFailureCancelled is the cancelled stable classification.
	FleetFailureCancelled FleetFailureCode = "cancelled"
	// FleetFailureStopped is the stopped stable classification.
	FleetFailureStopped FleetFailureCode = "stopped"
	// FleetFailureScheduler is the scheduler failure stable classification.
	FleetFailureScheduler FleetFailureCode = "scheduler_failure"
	// FleetFailureCacheLoad is the cache load failure stable classification.
	FleetFailureCacheLoad FleetFailureCode = "cache_load_failure"
	// FleetFailureCacheStore is the cache store failure stable classification.
	FleetFailureCacheStore FleetFailureCode = "cache_store_failure"
	// FleetFailureRetryExhausted is the retry exhausted stable classification.
	FleetFailureRetryExhausted FleetFailureCode = "retry_exhausted"
	// FleetFailureCircuitOpen is the circuit open stable classification.
	FleetFailureCircuitOpen FleetFailureCode = "circuit_open"
	// FleetFailureBulkhead is the bulkhead rejected stable classification.
	FleetFailureBulkhead FleetFailureCode = "bulkhead_rejected"
	// FleetFailureThrottled is the throttled stable classification.
	FleetFailureThrottled FleetFailureCode = "throttled"
	// FleetFailureConcurrency is the concurrency rejected stable classification.
	FleetFailureConcurrency FleetFailureCode = "concurrency_rejected"
	// FleetFailureBudgetExhausted is the budget exhausted stable classification.
	FleetFailureBudgetExhausted FleetFailureCode = "budget_exhausted"
	// FleetFailureWatcher is the watcher failure stable classification.
	FleetFailureWatcher FleetFailureCode = "watcher_failure"
	// FleetFailureInvalidation is the invalidation failure stable classification.
	FleetFailureInvalidation FleetFailureCode = "invalidation_failure"
)

// FleetStatus is a bounded observable view. It never retains provider errors,
// flag values, or evaluation context.
type FleetStatus struct {
	// State is the lifecycle view with age-derived degradation.
	State FleetState
	// Revision is opaque complete-state identity, not an ordered counter or authenticated
	// digest.
	Revision string
	// Provenance is visible source identity, bounded but not authenticated/redacted.
	Provenance string
	// Age is nonnegative source age using the fleet rollback clamp.
	Age time.Duration
	// ProviderLoads counts physical loader calls and saturates at MaxUint64.
	ProviderLoads uint64
	// LastRefreshFailure is the latest classified refresh failure, not its raw cause.
	LastRefreshFailure FleetFailureCode
	// LastCacheFailure is the latest cache failure classification.
	LastCacheFailure FleetFailureCode
	// LastWatcherFailure is the latest watcher/delivery failure classification.
	LastWatcherFailure FleetFailureCode
	// InvalidationGaps counts observed sequence gaps, saturating at MaxUint64.
	InvalidationGaps uint64
	// ConvergenceDeadline is the latest requested local convergence deadline.
	ConvergenceDeadline time.Time
	// ConvergenceBreached reports an unmet revision after deadline, not transport proof.
	ConvergenceBreached bool
	// Refreshing reports a current coalesced refresh flight.
	Refreshing bool
	// WatcherRunning reports the local loop, not remote subscription health.
	WatcherRunning bool
	// RefreshWaiters counts attached followers, excluding the leader.
	RefreshWaiters int
}

// Invalidation is a tenant- and stream-scoped causal refresh hint.
type Invalidation struct {
	// Tenant must equal the fixed fleet tenant.
	Tenant string
	// Stream is a bounded ordering namespace, not authenticated identity.
	Stream string
	// Sequence is positive monotonic metadata supplied by the caller.
	Sequence uint64
	// Revision is opaque complete-state identity, not an ordered counter or authenticated
	// digest.
	Revision string
	// ObservedAt is caller-supplied observation time, not a trusted timestamp.
	ObservedAt time.Time
}

// InvalidationDisposition classifies an invalidation delivery.
type InvalidationDisposition string

const (
	// InvalidationCurrent reports a gap-free hint for the active revision.
	InvalidationCurrent InvalidationDisposition = "current"
	// InvalidationDuplicate reports the retained stream sequence, without refresh.
	InvalidationDuplicate InvalidationDisposition = "duplicate"
	// InvalidationReordered reports an older stream sequence, without refresh.
	InvalidationReordered InvalidationDisposition = "reordered"
	// InvalidationRefreshed reports activation of the requested hint revision.
	InvalidationRefreshed InvalidationDisposition = "refreshed"
	// InvalidationPending reports an unmet hint, including deferred or failed refresh.
	InvalidationPending InvalidationDisposition = "pending"
)

// InvalidationResult reports causal and bounded-convergence state.
type InvalidationResult struct {
	// Disposition classifies processing of this hint or refresh.
	Disposition InvalidationDisposition
	// Gap reports skipped sequence numbers relative to retained history.
	Gap bool
	// PreviousSequence is the retained last sequence before the hint.
	PreviousSequence uint64
	// ActiveRevision is the observed revision, possibly not the requested one.
	ActiveRevision string
	// Delay is nonnegative caller-observation age.
	Delay time.Duration
	// ConvergenceDeadline is set for a newly pending revision, not duplicate/current hints.
	ConvergenceDeadline time.Time
}

type invalidationStream struct{ last uint64 }

// RefreshDisposition identifies whether a refresh activated provider state or
// was bounded without another provider load.
type RefreshDisposition string

const (
	// RefreshActivated reports a replacement with a different active revision.
	RefreshActivated RefreshDisposition = "activated"
	// RefreshUnchanged includes same-revision activation with renewed source age.
	RefreshUnchanged RefreshDisposition = "unchanged"
	// RefreshDeferred reports admission inside MinRefreshInterval, without a load.
	RefreshDeferred RefreshDisposition = "deferred"
)

// RefreshResult is the active state after one refresh request.
type RefreshResult struct {
	// Active is the active or previous state; inspect the refresh error.
	Active ActiveSnapshot
	// Disposition classifies processing of this hint or refresh.
	Disposition RefreshDisposition
	// Coalesced marks a follower result; the leader is false.
	Coalesced bool
}

// result/err are published before done closes. mu owns flight/waiter admission;
// the leader finishes work outside mu so follower cancellation can detach.
type refreshFlight struct {
	done   chan struct{}
	result RefreshResult
	err    error
}

// Fleet owns one tenant's synchronized active snapshot and refresh lifecycle.
// Use NewFleet; zero/nil Fleet is unusable. Trusted callbacks run synchronously
// without panic recovery and must cooperate with cancellation. Config resources
// remain caller-owned. Shutdown bounds waiting, not forced callback completion;
// evaluation remains available after stop subject to age/per-flag policy.
type Fleet struct {
	config FleetConfig

	clockMu             sync.Mutex
	lastObservedAt      time.Time
	mu                  sync.RWMutex
	active              ActiveSnapshot
	hasActive           bool
	state               FleetState
	lastRefreshFailure  FleetFailureCode
	lastCacheFailure    FleetFailureCode
	lastWatcherFailure  FleetFailureCode
	providerLoads       atomic.Uint64
	refresh             *refreshFlight
	waiters             int
	lastRefreshAt       time.Time
	closed              bool
	refreshWG           sync.WaitGroup
	invalidations       map[string]invalidationStream
	invalidationGaps    uint64
	convergence         time.Time
	convergenceRevision string
	lifecycleCtx        context.Context
	lifecycleCancel     context.CancelFunc
	runCancel           context.CancelFunc
	runWG               sync.WaitGroup
	started             bool
	starting            bool
	watcherRunning      bool
	loadSlots           chan struct{}
	loadWG              sync.WaitGroup
	bootstrapWG         sync.WaitGroup
	shutdownOnce        sync.Once
	shutdownDone        chan struct{}
}

// NewFleet validates finite configuration bounds and policy modes, copies the
// policy map and starts no goroutines. Dependencies are retained; use non-nil,
// cooperative implementations. Default Value/type validity is checked during
// degraded evaluation rather than construction.
func NewFleet(config FleetConfig) (*Fleet, error) {
	if config.Tenant == "" || cmp.Compare(len(config.Tenant), maxFleetIdentityLength) == 1 {
		return nil, fmt.Errorf("fleet tenant must be non-empty and at most %d bytes", maxFleetIdentityLength)
	}
	if config.ReplicaID == "" || cmp.Compare(len(config.ReplicaID), maxFleetIdentityLength) == 1 {
		return nil, fmt.Errorf("fleet replica id must be non-empty and at most %d bytes", maxFleetIdentityLength)
	}
	if config.Loader == nil || config.Clock == nil {
		return nil, fmt.Errorf("fleet loader and clock are required")
	}
	if config.Sleeper == nil {
		config.Sleeper = systemFleetSleeper{}
	}
	if config.Jitter == nil {
		config.Jitter = DeterministicFleetJitter{}
	}
	if cmp.Compare(config.RefreshInterval, time.Duration(0)) != 1 {
		return nil, fmt.Errorf("fleet time bounds are invalid")
	}
	if cmp.Compare(config.MinRefreshInterval, time.Duration(0)) != 1 {
		return nil, fmt.Errorf("fleet time bounds are invalid")
	}
	if cmp.Compare(config.MinRefreshInterval, config.RefreshInterval) == 1 {
		return nil, fmt.Errorf("fleet time bounds are invalid")
	}
	if cmp.Compare(config.MaxRefreshJitter, time.Duration(0)) == -1 {
		return nil, fmt.Errorf("fleet time bounds are invalid")
	}
	if cmp.Compare(config.MaxFutureSkew, time.Duration(0)) == -1 {
		return nil, fmt.Errorf("fleet time bounds are invalid")
	}
	if cmp.Compare(config.LoadTimeout, time.Duration(0)) != 1 {
		return nil, fmt.Errorf("fleet time bounds are invalid")
	}
	if cmp.Compare(config.FreshFor, time.Duration(0)) != 1 {
		return nil, fmt.Errorf("fleet time bounds are invalid")
	}
	if cmp.Compare(config.MaxStaleness, config.FreshFor) == -1 {
		return nil, fmt.Errorf("fleet time bounds are invalid")
	}
	if cmp.Compare(config.MaxRefreshJitter, time.Duration(math.MaxInt64)-config.RefreshInterval) == 1 {
		return nil, fmt.Errorf("fleet refresh bound overflows time.Duration")
	}
	refreshBound := config.RefreshInterval + config.MaxRefreshJitter
	if cmp.Compare(config.LoadTimeout, time.Duration(math.MaxInt64)-refreshBound) == 1 {
		return nil, fmt.Errorf("fleet refresh bound overflows time.Duration")
	}
	refreshBound += config.LoadTimeout
	if cmp.Compare(config.ConvergenceWindow, refreshBound) == -1 {
		return nil, fmt.Errorf("fleet convergence window is shorter than the refresh bound")
	}
	if cmp.Compare(config.MaxWaiters, 0) != 1 || cmp.Compare(config.MaxProviderLoads, 0) != 1 ||
		cmp.Compare(config.MaxConcurrentProviderLoads, 0) != 1 || cmp.Compare(config.MaxInvalidationStreams, 0) != 1 ||
		cmp.Compare(config.MaxPolicies, 0) != 1 {
		return nil, fmt.Errorf("fleet resource bounds must be positive")
	}
	if cmp.Compare(config.MaxWaiters, maxFleetWaiters) == 1 || cmp.Compare(config.MaxProviderLoads, maxFleetProviderLoads) == 1 ||
		cmp.Compare(config.MaxConcurrentProviderLoads, maxFleetConcurrentProviderLoads) == 1 ||
		cmp.Compare(config.MaxInvalidationStreams, maxFleetInvalidationStreams) == 1 ||
		cmp.Compare(config.MaxPolicies, DefaultLimits().MaxFeatures) == 1 {
		return nil, fmt.Errorf("fleet resource bounds exceed supported maxima")
	}
	if cmp.Compare(len(config.Policies), config.MaxPolicies) == 1 {
		return nil, fmt.Errorf("fleet policy count exceeds %d", config.MaxPolicies)
	}
	policies := make(map[string]FlagPolicy, len(config.Policies))
	for key, policy := range config.Policies {
		if key == "" || cmp.Compare(len(key), DefaultLimits().MaxKeyBytes) == 1 {
			return nil, fmt.Errorf("fleet policy feature key is invalid")
		}
		if policy.Mode < DegradedFailClosed || policy.Mode > DegradedLastKnownGood {
			return nil, fmt.Errorf("fleet policy for %q has an invalid degraded mode", key)
		}
		if policy.SecuritySensitive && (policy.Mode == DegradedFailOpen || policy.Mode == DegradedDefault) {
			return nil, fmt.Errorf("%w: %s", ErrUnsafeFlagPolicy, key)
		}
		if policy.Mode == DegradedLastKnownGood {
			if policy.MaxStaleness <= 0 {
				policy.MaxStaleness = config.MaxStaleness
			}
			if policy.MaxStaleness > config.MaxStaleness {
				return nil, fmt.Errorf("fleet policy for %q exceeds maximum staleness", key)
			}
		}
		policies[key] = policy
	}
	config.Policies = policies

	lifecycleCtx, lifecycleCancel := context.WithCancel(context.Background())
	return &Fleet{
		config: config, state: FleetCold,
		invalidations: make(map[string]invalidationStream),
		lifecycleCtx:  lifecycleCtx, lifecycleCancel: lifecycleCancel,
		loadSlots: make(chan struct{}, config.MaxConcurrentProviderLoads), shutdownDone: make(chan struct{}),
	}, nil
}

// Bootstrap synchronously loads and validates the primary provider, then
// falls back to a bounded cached last-known-good candidate when configured.
func (fleet *Fleet) Bootstrap(ctx context.Context) (ActiveSnapshot, error) {
	if ctx == nil {
		return ActiveSnapshot{}, fmt.Errorf("bootstrap context is required")
	}
	fleet.mu.Lock()
	if fleet.closed {
		fleet.mu.Unlock()
		return ActiveSnapshot{}, ErrFleetStopped
	}
	fleet.bootstrapWG.Add(1)
	fleet.mu.Unlock()
	defer fleet.bootstrapWG.Done()

	bootstrapCtx, cancel := context.WithCancel(ctx)
	stopLifecycle := context.AfterFunc(fleet.lifecycleCtx, cancel) //nolint:contextcheck // AfterFunc watches the fleet lifecycle to cancel the bootstrap context, which derives from ctx.
	defer func() {
		stopLifecycle()
		cancel()
	}()
	candidate, primaryErr := fleet.load(bootstrapCtx)
	if primaryErr == nil {
		active, err := fleet.activate(candidate, fleet.config.AllowStaleBootstrap)
		if err == nil {
			if fleet.config.Cache != nil {
				cacheCtx, cacheCancel := fleet.boundedContext(bootstrapCtx)
				storeErr := fleet.config.Cache.Store(cacheCtx, fleet.config.Tenant, candidate)
				cacheCancel()
				if storeErr != nil {
					fleet.setCacheFailure(FleetFailureCacheStore)
				} else {
					fleet.setCacheFailure(FleetFailureNone)
				}
			}
			return active, nil
		}
		primaryErr = err
	}
	primaryFailure := fleet.classifyRefreshFailure(primaryErr)

	if fleet.config.Cache != nil {
		cacheCtx, cacheCancel := fleet.boundedContext(bootstrapCtx)
		cached, found, cacheErr := fleet.config.Cache.Load(cacheCtx, fleet.config.Tenant)
		cacheCancel()
		if cacheErr != nil {
			fleet.setCacheFailure(FleetFailureCacheLoad)
		} else {
			fleet.setCacheFailure(FleetFailureNone)
			if found {
				active, err := fleet.activate(cached, fleet.config.AllowStaleBootstrap)
				if err == nil {
					fleet.mu.Lock()
					fleet.lastRefreshFailure = primaryFailure
					fleet.mu.Unlock()
					return active, nil
				}
				cacheErr = err
				fleet.setCacheFailure(classifyFleetFailure(cacheErr))
			}
		}
		if cacheErr != nil {
			primaryErr = errors.Join(primaryErr, cacheErr)
		}
	}
	fleet.mu.Lock()
	fleet.lastRefreshFailure = primaryFailure
	fleet.mu.Unlock()
	return ActiveSnapshot{}, errors.Join(ErrNoUsableSnapshot, primaryErr)
}

func (fleet *Fleet) load(ctx context.Context) (SnapshotCandidate, error) {
	fleet.mu.Lock()
	if fleet.closed {
		fleet.mu.Unlock()
		return SnapshotCandidate{}, ErrFleetStopped
	}
	fleet.loadWG.Add(1)
	fleet.mu.Unlock()
	defer fleet.loadWG.Done()
	loadCtx, cancel := fleet.boundedContext(ctx)
	defer cancel()
	var calls atomic.Uint64
	operation := func(operationCtx context.Context) (SnapshotCandidate, error) {
		// #nosec G115 -- NewFleet validates and copies MaxProviderLoads in [1, 1024]
		if calls.Add(1) > uint64(fleet.config.MaxProviderLoads) {
			return SnapshotCandidate{}, ErrRefreshLoadLimit
		}
		if operationCtx == nil {
			return SnapshotCandidate{}, fmt.Errorf("refresh operation context is required")
		}
		providerCtx, providerCancel := context.WithCancel(loadCtx)
		stopOperation := context.AfterFunc(operationCtx, providerCancel)
		defer func() {
			stopOperation()
			providerCancel()
		}()
		select {
		case fleet.loadSlots <- struct{}{}:
			defer func() { <-fleet.loadSlots }()
		case <-providerCtx.Done():
			return SnapshotCandidate{}, providerCtx.Err()
		}
		if err := operationCtx.Err(); err != nil {
			return SnapshotCandidate{}, err
		}
		incrementSaturating(&fleet.providerLoads)
		return fleet.config.Loader.Load(providerCtx, fleet.config.Tenant)
	}
	if fleet.config.Executor != nil {
		return fleet.config.Executor.Execute(loadCtx, operation)
	}
	return operation(loadCtx)
}

// Start bootstraps synchronously, then owns exactly one periodic refresher.
// The context controls both startup and the refresher lifetime; cancellation
// stops the fleet.
func (fleet *Fleet) Start(ctx context.Context) (ActiveSnapshot, error) {
	if ctx == nil {
		return ActiveSnapshot{}, fmt.Errorf("start context is required")
	}
	fleet.mu.Lock()
	if fleet.closed {
		fleet.mu.Unlock()
		return ActiveSnapshot{}, ErrFleetStopped
	}
	if fleet.started || fleet.starting {
		fleet.mu.Unlock()
		return ActiveSnapshot{}, fmt.Errorf("feature flag fleet already started")
	}
	fleet.starting = true
	fleet.mu.Unlock()
	active, err := fleet.Bootstrap(ctx)
	fleet.mu.Lock()
	fleet.starting = false
	if err != nil {
		fleet.mu.Unlock()
		return ActiveSnapshot{}, err
	}
	if fleet.closed {
		fleet.mu.Unlock()
		return ActiveSnapshot{}, ErrFleetStopped
	}
	runCtx, cancel := context.WithCancel(ctx)
	fleet.runCancel = cancel
	fleet.started = true
	fleet.runWG.Add(1)
	fleet.startWatcherLocked(runCtx)
	fleet.mu.Unlock()
	go fleet.refreshLoop(runCtx)
	return active, nil
}

func (fleet *Fleet) startWatcherLocked(ctx context.Context) {
	watcher := fleet.config.Watcher
	if watcher == nil {
		return
	}
	fleet.runWG.Add(1)
	fleet.watcherRunning = true
	go fleet.watchLoop(ctx, watcher)
}

func (fleet *Fleet) watchLoop(ctx context.Context, watcher InvalidationWatcher) {
	defer func() {
		fleet.mu.Lock()
		fleet.watcherRunning = false
		fleet.mu.Unlock()
		fleet.runWG.Done()
	}()
	for {
		event, err := watcher.Next(ctx, fleet.config.Tenant)
		if err != nil {
			if ctx.Err() == nil {
				fleet.recordWatcherFailure(FleetFailureWatcher)
			}
			return
		}
		if _, err := fleet.Invalidate(ctx, event); err != nil {
			if ctx.Err() != nil {
				return
			}
			fleet.recordWatcherFailure(fleet.classifyWatcherFailure(err))
			continue
		}
		fleet.recordWatcherFailure(FleetFailureNone)
	}
}

func (fleet *Fleet) refreshLoop(ctx context.Context) {
	defer fleet.runWG.Done()
	for sequence := uint64(1); ; sequence++ {
		jitter, err := fleet.config.Jitter.Delay(fleet.config.ReplicaID, sequence, fleet.config.MaxRefreshJitter)
		if err != nil || cmp.Compare(jitter, time.Duration(0)) == -1 ||
			cmp.Compare(jitter, fleet.config.MaxRefreshJitter) == 1 {
			fleet.recordRefreshFailure(FleetFailureScheduler)
			fleet.markStopped()
			return
		}
		if err := fleet.config.Sleeper.Sleep(ctx, fleet.config.RefreshInterval+jitter); err != nil {
			if ctx.Err() == nil {
				fleet.recordRefreshFailure(FleetFailureScheduler)
			}
			fleet.markStopped()
			return
		}
		if _, err := fleet.Refresh(ctx); errors.Is(err, ErrRefreshWaiterLimit) {
			fleet.recordRefreshFailure(fleet.classifyRefreshFailure(err))
		}
	}
}

func (fleet *Fleet) recordRefreshFailure(failure FleetFailureCode) {
	now := fleet.now()
	fleet.mu.Lock()
	fleet.lastRefreshFailure = failure
	fleet.degradeIfStaleLocked(now)
	fleet.mu.Unlock()
}

func (fleet *Fleet) recordWatcherFailure(failure FleetFailureCode) {
	now := fleet.now()
	fleet.mu.Lock()
	fleet.lastWatcherFailure = failure
	fleet.degradeIfStaleLocked(now)
	fleet.mu.Unlock()
}

func (fleet *Fleet) classifyWatcherFailure(err error) FleetFailureCode {
	if errors.Is(err, ErrInvalidInvalidation) || errors.Is(err, ErrInvalidationStreams) {
		return FleetFailureInvalidation
	}
	return fleet.classifyRefreshFailure(err)
}

func (fleet *Fleet) degradeIfStaleLocked(now time.Time) {
	if fleet.closed {
		return
	}
	if !fleet.hasActive {
		return
	}
	if cmp.Compare(fleet.active.Age(now), fleet.config.FreshFor) == 1 {
		fleet.state = FleetDegraded
	}
}

func classifyFleetFailure(err error) FleetFailureCode {
	switch {
	case err == nil:
		return FleetFailureNone
	case errors.Is(err, ErrMalformedSnapshot), errors.Is(err, ErrNoUsableSnapshot), errors.Is(err, ErrSnapshotFuture),
		errors.Is(err, ErrSnapshotReordered):
		return FleetFailureInvalidSnapshot
	case errors.Is(err, ErrSnapshotStale):
		return FleetFailureStaleSnapshot
	case errors.Is(err, ErrRefreshLoadLimit):
		return FleetFailureLoadLimit
	case errors.Is(err, ErrRefreshWaiterLimit):
		return FleetFailureWaiterLimit
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return FleetFailureCancelled
	case errors.Is(err, ErrFleetStopped):
		return FleetFailureStopped
	default:
		return FleetFailureProvider
	}
}

func (fleet *Fleet) classifyRefreshFailure(err error) FleetFailureCode {
	builtIn := classifyFleetFailure(err)
	if builtIn != FleetFailureProvider || fleet.config.FailureClassifier == nil {
		return builtIn
	}
	classified := fleet.config.FailureClassifier.Classify(err)
	switch classified {
	case FleetFailureProvider, FleetFailureRetryExhausted, FleetFailureCircuitOpen,
		FleetFailureBulkhead, FleetFailureThrottled, FleetFailureConcurrency,
		FleetFailureBudgetExhausted:
		return classified
	case FleetFailureNone, FleetFailureInvalidSnapshot, FleetFailureStaleSnapshot, FleetFailureLoadLimit,
		FleetFailureWaiterLimit, FleetFailureCancelled, FleetFailureStopped, FleetFailureScheduler,
		FleetFailureCacheLoad, FleetFailureCacheStore, FleetFailureWatcher, FleetFailureInvalidation:
	}
	return FleetFailureProvider
}

func (fleet *Fleet) markStopped() {
	fleet.mu.Lock()
	if fleet.closed {
		fleet.mu.Unlock()
		return
	}
	fleet.closed = true
	fleet.state = FleetStopped
	runCancel := fleet.runCancel
	lifecycleCancel := fleet.lifecycleCancel
	fleet.mu.Unlock()
	if runCancel != nil {
		runCancel()
	}
	lifecycleCancel()
}

// Shutdown cancels provider work, stops the refresher and watcher, and joins
// all fleet work without closing caller-owned providers, caches, or watchers.
func (fleet *Fleet) Shutdown(ctx context.Context) error {
	if ctx == nil {
		return fmt.Errorf("shutdown context is required")
	}
	fleet.markStopped()
	fleet.shutdownOnce.Do(func() {
		go func() {
			fleet.runWG.Wait()
			fleet.refreshWG.Wait()
			fleet.loadWG.Wait()
			fleet.bootstrapWG.Wait()
			close(fleet.shutdownDone)
		}()
	})
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-fleet.shutdownDone:
		return nil
	}
}

func (fleet *Fleet) activate(candidate SnapshotCandidate, allowStale bool) (ActiveSnapshot, error) {
	now := fleet.now()
	validated, err := fleet.validateCandidate(candidate, now, allowStale)
	if err != nil {
		return ActiveSnapshot{}, err
	}
	active := ActiveSnapshot{
		Snapshot: validated, Revision: candidate.Revision,
		Provenance: candidate.Provenance, SourceTime: candidate.SourceTime.Round(0),
		ActivatedAt: now.Round(0),
	}
	fleet.mu.Lock()
	if fleet.closed {
		fleet.mu.Unlock()
		return ActiveSnapshot{}, ErrFleetStopped
	}
	if fleet.hasActive && candidate.SourceTime.Before(fleet.active.SourceTime) {
		fleet.mu.Unlock()
		return ActiveSnapshot{}, ErrSnapshotReordered
	}
	fleet.active = active
	fleet.hasActive = true
	fleet.lastRefreshFailure = FleetFailureNone
	fleet.state = FleetReady
	if cmp.Compare(active.Age(now), fleet.config.FreshFor) == 1 {
		fleet.state = FleetDegraded
	}
	fleet.mu.Unlock()
	return active, nil
}

// Refresh coalesces concurrent callers, bounds waiters and provider attempts,
// and retains the current snapshot until a complete replacement validates.
// The leader context controls shared work; followers cancel only their waits.
// Cache Store errors do not undo activation. Same revision still refreshes age.
// Bootstrap calls are separately admitted, not coalesced with this flight.
func (fleet *Fleet) Refresh(ctx context.Context) (RefreshResult, error) {
	if ctx == nil {
		return RefreshResult{}, fmt.Errorf("refresh context is required")
	}
	now := fleet.now()
	fleet.mu.Lock()
	if fleet.closed {
		fleet.mu.Unlock()
		return RefreshResult{}, ErrFleetStopped
	}
	if flight := fleet.refresh; flight != nil {
		if fleet.waiters >= fleet.config.MaxWaiters {
			fleet.mu.Unlock()
			return RefreshResult{}, ErrRefreshWaiterLimit
		}
		fleet.waiters++
		fleet.mu.Unlock()
		select {
		case <-ctx.Done():
			fleet.mu.Lock()
			fleet.waiters--
			fleet.mu.Unlock()
			return RefreshResult{}, ctx.Err()
		case <-flight.done:
			fleet.mu.Lock()
			fleet.waiters--
			fleet.mu.Unlock()
			result := flight.result
			result.Coalesced = true
			return result, flight.err
		}
	}
	if !fleet.lastRefreshAt.IsZero() && boundedAge(now, fleet.lastRefreshAt) < fleet.config.MinRefreshInterval {
		active := fleet.active
		fleet.mu.Unlock()
		return RefreshResult{Active: active, Disposition: RefreshDeferred}, nil
	}
	flight := &refreshFlight{done: make(chan struct{})}
	fleet.refresh = flight
	fleet.lastRefreshAt = now
	fleet.refreshWG.Add(1)
	fleet.mu.Unlock()

	result, err := fleet.performRefresh(ctx)
	completedAt := fleet.now()
	failure := fleet.classifyRefreshFailure(err)
	fleet.mu.Lock()
	if err != nil {
		intentionalStop := false
		if fleet.closed {
			intentionalStop = errors.Is(err, context.Canceled) || errors.Is(err, ErrFleetStopped)
		}
		if !intentionalStop {
			fleet.lastRefreshFailure = failure
		}
		fleet.degradeIfStaleLocked(completedAt)
	}
	flight.result = result
	flight.err = err
	fleet.refresh = nil
	close(flight.done)
	fleet.mu.Unlock()
	fleet.refreshWG.Done()
	return result, err
}

func (fleet *Fleet) performRefresh(ctx context.Context) (RefreshResult, error) {
	previous, existed := fleet.Current()
	candidate, err := fleet.load(ctx)
	if err != nil {
		return RefreshResult{Active: previous, Disposition: RefreshUnchanged}, err
	}
	active, err := fleet.activate(candidate, false)
	if err != nil {
		return RefreshResult{Active: previous, Disposition: RefreshUnchanged}, err
	}
	disposition := RefreshActivated
	if existed && previous.Revision == active.Revision {
		disposition = RefreshUnchanged
	}
	if fleet.config.Cache != nil {
		cacheCtx, cacheCancel := fleet.boundedContext(ctx)
		err := fleet.config.Cache.Store(cacheCtx, fleet.config.Tenant, candidate)
		cacheCancel()
		if err != nil {
			fleet.setCacheFailure(FleetFailureCacheStore)
		} else {
			fleet.setCacheFailure(FleetFailureNone)
		}
	}
	return RefreshResult{Active: active, Disposition: disposition}, nil
}

func (fleet *Fleet) setCacheFailure(failure FleetFailureCode) {
	fleet.mu.Lock()
	fleet.lastCacheFailure = failure
	fleet.mu.Unlock()
}

func (fleet *Fleet) boundedContext(parent context.Context) (context.Context, context.CancelFunc) {
	bounded, cancel := context.WithTimeout(parent, fleet.config.LoadTimeout)
	stopLifecycle := context.AfterFunc(fleet.lifecycleCtx, cancel)
	return bounded, func() {
		stopLifecycle()
		cancel()
	}
}

func (fleet *Fleet) validateCandidate(candidate SnapshotCandidate, now time.Time, allowStale bool) (Snapshot, error) {
	if candidate.Revision == "" || cmp.Compare(len(candidate.Revision), maxFleetIdentityLength) == 1 {
		return Snapshot{}, ErrMalformedSnapshot
	}
	if candidate.Provenance == "" || cmp.Compare(len(candidate.Provenance), maxFleetIdentityLength) == 1 {
		return Snapshot{}, ErrMalformedSnapshot
	}
	if candidate.SourceTime.IsZero() || candidate.Snapshot.definitions == nil || candidate.Snapshot.groups == nil {
		return Snapshot{}, ErrMalformedSnapshot
	}
	if candidate.Snapshot.tenant != fleet.config.Tenant {
		return Snapshot{}, ErrMalformedSnapshot
	}
	if !fleet.config.AllowEmptyBootstrap && len(candidate.Snapshot.definitions) == 0 {
		return Snapshot{}, ErrNoUsableSnapshot
	}
	if candidate.SourceTime.After(now.Add(fleet.config.MaxFutureSkew)) {
		return Snapshot{}, ErrSnapshotFuture
	}
	age := boundedAge(now, candidate.SourceTime)
	if age > fleet.config.MaxStaleness || (!allowStale && age > fleet.config.FreshFor) {
		return Snapshot{}, ErrSnapshotStale
	}
	definitions := make([]Definition, 0, len(candidate.Snapshot.definitions))
	for _, definition := range candidate.Snapshot.definitions {
		definitions = append(definitions, definition)
	}
	groups := make([]GroupDefinition, 0, len(candidate.Snapshot.groups))
	for _, group := range candidate.Snapshot.groups {
		groups = append(groups, group)
	}
	validated, err := NewSnapshotWithGroups(definitions, groups, candidate.Snapshot.limits)
	if err != nil {
		return Snapshot{}, errors.Join(ErrMalformedSnapshot, err)
	}
	return validated.bindTenant(fleet.config.Tenant), nil
}

// Current returns a copy of the current immutable active snapshot.
func (fleet *Fleet) Current() (ActiveSnapshot, bool) {
	fleet.mu.RLock()
	defer fleet.mu.RUnlock()
	return fleet.active, fleet.hasActive
}

// Status returns fresh age and lifecycle metadata.
func (fleet *Fleet) Status() FleetStatus {
	now := fleet.now()
	fleet.mu.RLock()
	status := FleetStatus{
		State: fleet.state, Revision: fleet.active.Revision,
		Provenance: fleet.active.Provenance, LastRefreshFailure: fleet.lastRefreshFailure,
		LastCacheFailure: fleet.lastCacheFailure, LastWatcherFailure: fleet.lastWatcherFailure,
		ProviderLoads: fleet.providerLoads.Load(), InvalidationGaps: fleet.invalidationGaps,
		ConvergenceDeadline: fleet.convergence, Refreshing: fleet.refresh != nil,
		WatcherRunning: fleet.watcherRunning, RefreshWaiters: fleet.waiters,
	}
	if fleet.hasActive {
		status.Age = fleet.active.Age(now)
		if status.State != FleetStopped && cmp.Compare(status.Age, fleet.config.FreshFor) == 1 {
			status.State = FleetDegraded
		}
	}
	if !status.ConvergenceDeadline.IsZero() && now.After(status.ConvergenceDeadline) {
		status.ConvergenceBreached = !fleet.hasActive || fleet.active.Revision != fleet.convergenceRevision
	}
	fleet.mu.RUnlock()
	return status
}

// Invalidate deterministically classifies duplicate, reordered, delayed, lost,
// and cross-revision events. It performs at most one coalesced refresh.
func (fleet *Fleet) Invalidate(ctx context.Context, event Invalidation) (InvalidationResult, error) {
	if ctx == nil {
		return InvalidationResult{}, fmt.Errorf("invalidation context is required")
	}
	now := fleet.now()
	if event.Tenant != fleet.config.Tenant || event.Stream == "" ||
		cmp.Compare(len(event.Stream), maxFleetIdentityLength) == 1 || event.Sequence == 0 ||
		event.Revision == "" || cmp.Compare(len(event.Revision), maxFleetIdentityLength) == 1 || event.ObservedAt.IsZero() {
		return InvalidationResult{}, ErrInvalidInvalidation
	}
	fleet.mu.Lock()
	stream, exists := fleet.invalidations[event.Stream]
	if !exists && len(fleet.invalidations) >= fleet.config.MaxInvalidationStreams {
		fleet.mu.Unlock()
		return InvalidationResult{}, ErrInvalidationStreams
	}
	result := InvalidationResult{
		PreviousSequence: stream.last,
		Delay:            boundedAge(now, event.ObservedAt),
		ActiveRevision:   fleet.active.Revision,
	}
	switch cmp.Compare(event.Sequence, stream.last) {
	case 0:
		result.Disposition = InvalidationDuplicate
		fleet.mu.Unlock()
		return result, nil
	case -1:
		result.Disposition = InvalidationReordered
		fleet.mu.Unlock()
		return result, nil
	}
	if stream.last == 0 {
		result.Gap = cmp.Compare(event.Sequence, uint64(1)) == 1
	} else {
		result.Gap = cmp.Compare(event.Sequence, stream.last+1) == 1
	}
	stream.last = event.Sequence
	fleet.invalidations[event.Stream] = stream
	if result.Gap {
		if fleet.invalidationGaps < math.MaxUint64 {
			fleet.invalidationGaps++
		}
	}
	if !result.Gap && fleet.hasActive && event.Revision == fleet.active.Revision {
		result.Disposition = InvalidationCurrent
		fleet.mu.Unlock()
		return result, nil
	}
	fleet.convergence = now.Add(fleet.config.ConvergenceWindow).Round(0)
	fleet.convergenceRevision = event.Revision
	result.ConvergenceDeadline = fleet.convergence
	fleet.mu.Unlock()

	refresh, err := fleet.Refresh(ctx)
	result.ActiveRevision = refresh.Active.Revision
	switch {
	case err != nil:
		result.Disposition = InvalidationPending
		return result, err
	case refresh.Disposition == RefreshDeferred:
		result.Disposition = InvalidationPending
		return result, nil
	case result.ActiveRevision != event.Revision:
		result.Disposition = InvalidationPending
		return result, nil
	}
	result.Disposition = InvalidationRefreshed
	return result, nil
}

// Boolean evaluates from the immutable current snapshot or applies the
// explicitly configured degraded policy for this flag.
func (fleet *Fleet) Boolean(key string, evaluationContext Context) (Detail[bool], error) {
	result, err := fleet.evaluate(key, TypeBoolean, evaluationContext)
	if err != nil {
		return Detail[bool]{}, err
	}
	value, _ := result.value.booleanValue()
	return detailOf(value, result), nil
}

// String evaluates a native string flag under the same fleet policy.
func (fleet *Fleet) String(key string, evaluationContext Context) (Detail[string], error) {
	result, err := fleet.evaluate(key, TypeString, evaluationContext)
	if err != nil {
		return Detail[string]{}, err
	}
	value, _ := result.value.stringValue(TypeString)
	return detailOf(value, result), nil
}

// Integer evaluates a native integer flag under the same fleet policy.
func (fleet *Fleet) Integer(key string, evaluationContext Context) (Detail[int64], error) {
	result, err := fleet.evaluate(key, TypeInteger, evaluationContext)
	if err != nil {
		return Detail[int64]{}, err
	}
	value, _ := result.value.integerValue()
	return detailOf(value, result), nil
}

// Float evaluates a native float flag under the same fleet policy.
func (fleet *Fleet) Float(key string, evaluationContext Context) (Detail[float64], error) {
	result, err := fleet.evaluate(key, TypeFloat, evaluationContext)
	if err != nil {
		return Detail[float64]{}, err
	}
	value, _ := result.value.floatValue()
	return detailOf(value, result), nil
}

// Decimal evaluates a native decimal flag under the same fleet policy.
func (fleet *Fleet) Decimal(key string, evaluationContext Context) (Detail[string], error) {
	result, err := fleet.evaluate(key, TypeDecimal, evaluationContext)
	if err != nil {
		return Detail[string]{}, err
	}
	value, _ := result.value.stringValue(TypeDecimal)
	return detailOf(value, result), nil
}

// Structured evaluates a native structured flag and returns owned bytes.
func (fleet *Fleet) Structured(key string, evaluationContext Context) (Detail[json.RawMessage], error) {
	result, err := fleet.evaluate(key, TypeStructured, evaluationContext)
	if err != nil {
		return Detail[json.RawMessage]{}, err
	}
	value, _ := result.value.structuredValue()
	return detailOf(value, result), nil
}

func (fleet *Fleet) evaluate(key string, expected Type, evaluationContext Context) (evaluationResult, error) {
	if evaluationContext.Tenant != fleet.config.Tenant {
		return evaluationResult{}, fmt.Errorf("fleet tenant %q: %w", fleet.config.Tenant, ErrTenantMismatch)
	}
	active, exists := fleet.Current()
	limits := DefaultLimits()
	if exists {
		limits = active.Snapshot.limits
	}
	if err := evaluationContext.validate(limits); err != nil {
		return evaluationResult{}, err
	}
	if exists && cmp.Compare(active.Age(fleet.now()), fleet.config.FreshFor) != 1 {
		return active.Snapshot.evaluate(key, expected, evaluationContext)
	}
	policy, configured := fleet.config.Policies[key]
	if !configured {
		return evaluationResult{}, ErrSnapshotStale
	}
	if policy.Mode == DegradedFailClosed {
		return evaluationResult{}, ErrSnapshotStale
	}
	switch policy.Mode {
	case DegradedFailOpen:
		if expected != TypeBoolean {
			return evaluationResult{}, ErrInvalidValue
		}
		return evaluationResult{value: BooleanValue(true), reason: ReasonDegradedFailOpen}, nil
	case DegradedDefault:
		if policy.Default.Type() != expected {
			return evaluationResult{}, ErrInvalidValue
		}
		if err := policy.Default.validate(limits); err != nil {
			return evaluationResult{}, err
		}
		return evaluationResult{value: policy.Default.clone(), reason: ReasonDegradedDefault}, nil
	case DegradedLastKnownGood:
		if !exists || cmp.Compare(active.Age(fleet.now()), policy.MaxStaleness) == 1 {
			return evaluationResult{}, ErrSnapshotStale
		}
		result, err := active.Snapshot.evaluate(key, expected, evaluationContext)
		if err != nil {
			return evaluationResult{}, err
		}
		result.reason = ReasonDegradedLastKnownGood
		return result, nil
	case DegradedFailClosed:
	}
	return evaluationResult{}, ErrSnapshotStale
}

func (fleet *Fleet) now() time.Time {
	observed := fleet.config.Clock.Now().Round(0)
	fleet.clockMu.Lock()
	if observed.Before(fleet.lastObservedAt) {
		observed = fleet.lastObservedAt
	} else {
		fleet.lastObservedAt = observed
	}
	fleet.clockMu.Unlock()
	return observed
}

func incrementSaturating(counter *atomic.Uint64) {
	for {
		current := counter.Load()
		if current == math.MaxUint64 {
			return
		}
		if counter.CompareAndSwap(current, current+1) {
			return
		}
	}
}
