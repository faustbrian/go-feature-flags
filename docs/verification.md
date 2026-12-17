# Verification

[Documentation index](README.md)

This matrix ties the release-blocking feature-flag risks to executable evidence.
All commands run against the current source; CI provides PostgreSQL and Valkey
service containers for the integration tests.

| Risk | Executable evidence |
|---|---|
| Native value types, lifecycle defaults, variants, and strict typing | `TestSnapshotEvaluatesEveryNativeValueTypeWithoutCoercion`, `TestValueAccessAndEqualityCoverEveryType`, `TestEveryTypedEvaluatorRejectsWrongDefinitionType` |
| Strategy truth tables, time boundaries, schedules, and missing input | `TestStrategyValidationAndScheduleTruthTable`, `TestTimeWindowStrategyUsesExplicitHalfOpenBoundaries`, `TestScheduleStrategyEvaluatesInConfiguredTimeZone`, `TestFactAndPercentageStrategiesCoverMissingInput` |
| Ordered feature and group precedence | `TestFeatureStrategiesUseFirstMatchPrecedence`, `TestGroupStrategiesTakePrecedenceOverFeatureStrategies`, mutation cases `strategy_precedence` and `group_precedence` |
| Stable unbiased tenant bucketing | `TestBucketPortableCompatibilityVectors`, `TestPercentageStrategyKeepsTenantAssignmentsIndependent`, `FuzzBucketIsStableAndBounded`, mutation cases `bucket_boundary` and `rollout_boundary` |
| Dependency and group cycles or excessive depth | `TestNewSnapshotRejectsDependencyCycle`, `TestNewSnapshotWithGroupsRejectsInheritanceCycle`, `TestSnapshotConstructionRejectsEveryGraphFailure`, `TestGroupConstructionRejectsEveryInvalidShape` |
| Huge definitions, contexts, imports, batches, and diagnostics | `TestDefinitionValidationRejectsEveryBoundedCollectionAndReference`, `TestContextValidationRejectsEveryCardinalityAndSizeBound`, `TestSnapshotBatchEvaluatesMixedTypesWithinConfiguredBound`, `FuzzDefinitionValidationNeverPanics`, `FuzzContextEvaluationNeverPanics`, `FuzzImportNeverPanics` |
| Oversized tenant and OpenFeature work before storage | `TestProvidersRejectOversizedTenantBeforeRetentionOrStorage`, `TestProviderRejectsHostileContextBeforeNativeSnapshot`, and `TestNewRejectsTypedNilNativeProvider` |
| Cross-tenant evaluation or management | `TestMemoryProviderUpdateIsTenantScopedAndOptimistic`, shared provider conformance `tenant isolation`, OpenFeature cross-tenant context test, mutation case `tenant_binding` |
| Atomic snapshots and split-brain provider updates | `TestSnapshotsRemainConsistentDuringConcurrentUpdates`, shared provider conformance `immutable snapshots and audit`, `TestDurableProviderSharesAtomicStateAcrossInstances` |
| Stale cache, provider outage, and clock rollback | `TestCachedProviderFailOpenIsBoundedByOutageStaleness`, `TestCachedProviderFailClosedAndMutationErrorsPreserveState`, `TestCacheConfigurationAndEvictionBoundaries` |
| Concurrent evaluator, provider, cache, refresh, watcher delivery, and shutdown access | `TestCachedProviderIsRaceSafeDuringRefreshUpdateAndShutdown`, `TestFleetConcurrentEvaluationActivationAndInvalidation`, `TestFleetWatcherDeliversCausalInvalidationsAndJoinsShutdown`, the shared race and leak gates, `TestNoGoroutineLeaks` |
| Fleet bootstrap, immutable activation, stale policy, and provider outage | `TestFleetBootstrapUsesValidatedPrimarySnapshot`, `TestFleetBootstrapDefinesEmptyStaleMalformedAndUnavailableSources`, `TestFleetRefreshNeverPartiallyActivatesMalformedReplacement` |
| Duplicate, delayed, reordered, lost, future-clock, and cross-revision invalidation | `TestFleetInvalidationClassifiesGapsDuplicatesReorderingAndRevisions`, `TestFleetConvergenceDeadlineUsesBoundedLocalReceiptTime`, and the Kubernetes fleet simulation |
| Refresh storms, provider amplification, waiters, cache deadlines, and shutdown | `TestFleetRefreshCoalescesProviderLoadAndBoundsWaiters`, `TestFleetExecutorCannotExceedProviderLoadBudget`, `TestFleetKubernetesConcurrentColdPodsBoundSharedOverloadAndRecover`, `TestFleetStartJittersRefreshAndShutdownJoinsRefresher`, `TestFleetShutdownCancelsAndJoinsRefreshCacheWork`, race and leak gates |
| Security-sensitive degraded behavior | `TestFleetRejectsUnsafeSecurityPolicy`, `TestFleetDegradedPoliciesPreserveSecurityAndStalenessBoundaries`, the `TestFleetSecuritySensitiveLastKnownGoodAcross*` matrix, and watcher failure tests cross every bounded failure class with fresh, degraded, maximum, and expired last-known-good windows |
| Management validation, optimistic concurrency, audit, groups, and import | The shared `featureflagstest.RunProvider` suite runs against memory, PostgreSQL, and Valkey |
| OpenFeature context, values, defaults, reasons, lifecycle, and events | The `openfeature` test package covers all compatible types, mapped facts and reasons, default preservation, fixed-tenant context, silent event behavior, and concurrent shutdown |
| OpenFeature native capability loss | `TestProviderMakesDecimalCapabilityLossExplicit` and `docs/openfeature.md` document decimal, management, groups, dependencies, staging, audit, cache, health, and event-stream limitations |

The language-neutral bucketing fixture at `testdata/bucketing-v1.json` freezes
the complete digest and bucket, not only an implementation-specific result. It
includes UTF-8, empty input, tenant separation, and length-framing ambiguity.

From the repository root, `scripts/check.sh` runs the same checks as CI:
`go vet`, race-enabled tests with the `integration` tag, glippy, govulncheck
and gosec. CI also runs a 10000-iteration fuzz smoke for each fuzz target,
gitleaks, apidiff against the pull request's base, dependency review and
CodeQL.

Run the benchmarks with `go test -run '^$' -bench Benchmark -benchmem
-benchtime=100ms .`, which reports `ns/op`, bytes per operation and
allocations per operation. Release
comparisons use at least ten independent `-count=10` samples from the same
corpus and environment and compare them with `benchstat`; a single benchmark
run is smoke evidence, not a statistically significant regression claim.

Feature flags remain product-rollout inputs, never authorization decisions.
No passing evaluator result weakens or replaces an independent authorization
check.
