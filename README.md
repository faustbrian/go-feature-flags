# feature-flags

[![CI](https://github.com/faustbrian/go-feature-flags/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/faustbrian/go-feature-flags/actions/workflows/ci.yml)
[![CodeQL](https://img.shields.io/badge/CodeQL-required-blue)](https://github.com/faustbrian/go-feature-flags/actions/workflows/ci.yml)
[![Documentation](https://img.shields.io/badge/docs-structural_checks_in_CI-blue)](docs/)
[![Go Reference](https://pkg.go.dev/badge/github.com/faustbrian/go-feature-flags/v2.svg)](https://pkg.go.dev/github.com/faustbrian/go-feature-flags/v2)
[![Release](https://img.shields.io/github/v/release/faustbrian/go-feature-flags?sort=semver)](https://github.com/faustbrian/go-feature-flags/releases)
[![Go](https://img.shields.io/badge/go-1.27.0-00ADD8?logo=go)](https://go.dev/)
[![License](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

Deterministic, tenant-safe feature management and rollout evaluation for Go.
The native API supports richer policies than OpenFeature; the OpenFeature
provider is an optional interoperability adapter.

The v2 source requires Go 1.27.0 or later. Production code stays at the
repository root on main; the `/v2` suffix is Go's major-version module identity,
not a version-specific source directory or branch. The legacy v1.0.0 release
supports Go 1.26.6. The public v2.0.0 release is available at the major-version
module path shown below. The prepared v2.0.1 patch is not published by this
metadata change. Once its public tag and module artifacts are available, select
`github.com/faustbrian/go-feature-flags/v2@v2.0.1` for the targeting and cache
publication repairs. See [patch adoption](docs/migration.md#v201-patch-adoption)
for the required handling of previously sorted group attachments.

## Installation

```sh
go get github.com/faustbrian/go-feature-flags/v2@v2.0.0
```

## Quick start

Declare flags once as typed handles and evaluate them against a snapshot:

```go
var newCheckout = featureflags.BoolFlag("checkout.new")

snapshot, err := provider.Snapshot(ctx, "tenant-a")
if err != nil {
    return err
}
detail, err := newCheckout.Evaluate(snapshot, featureflags.Context{
    Tenant:  "tenant-a",
    Subject: "customer-123",
})
```

`Evaluate` also accepts a `*Fleet`, keeping its freshness check and degraded
policies. In tests, pin values with `featureflagstest.SnapshotForTenant` and
pass the snapshot to the code under test:

```go
snapshot := featureflagstest.SnapshotForTenant(t, "tenant-a", map[string]featureflags.Value{
    "checkout.new": featureflags.BooleanValue(true),
})
```

See the [compiler-checked quick start](example_test.go) for a complete native
provider example. Percentage rollout, structured values and every other recipe
have runnable code in the [cookbook](docs/cookbook.md).

## Packages

| Package | Purpose |
|---|---|
| root | native values, strategies, snapshots, providers, cache, fleet refresh, import/export |
| `memory` | shared conformance test for the in-process provider |
| `postgres` | atomic PostgreSQL document backend and provider |
| `valkey` | atomic Valkey document backend and provider |
| `openfeature` | fixed-tenant OpenFeature provider adapter |
| `featureflagstest` | provider conformance suite for custom backends and pinned snapshots for application tests |

## Guarantees and boundaries

- Evaluation uses only caller-supplied context; there is no global client,
  hidden clock, or context scraping. `Fleet` is an explicit optional refresher.
- Snapshots deep-copy definitions and bind one tenant for request consistency.
- Every management mutation uses optimistic feature or group versions.
- Memory, PostgreSQL, and Valkey share the same provider contract.
- Cache fallback is explicitly fail-open or fail-closed and time-bounded.
- Fleet startup, jitter, provider load, watcher delivery, invalidation
  convergence, degraded evaluation, and shutdown are explicit and bounded.
- Feature flags are not authentication or authorization controls.

See [the native reference](docs/native-api.md),
[provider operations](docs/providers.md), [OpenFeature mapping](docs/openfeature.md),
[verification](docs/verification.md),
[fleet and Kubernetes operation](docs/fleet.md),
[cookbook](docs/cookbook.md), [compatibility](docs/compatibility.md),
[migration guidance](docs/migration.md), [troubleshooting](docs/faq.md),
[support](SUPPORT.md), [security policy](SECURITY.md), [license](LICENSE), and
[release history](CHANGELOG.md).

See the versioned [Golib ecosystem index](https://github.com/faustbrian/go-library-tools/blob/v1.8.4/docs/ecosystem/README.md)
and its [Persistence and durability family](https://github.com/faustbrian/go-library-tools/blob/v1.8.4/docs/ecosystem/design-language.md#package-families-and-selection)
for the shared design language this module follows.

## Development

```sh
make check
make cohesion
```

The bounded local contract uses the published tool pinned in `.golib.yaml`,
including disposable PostgreSQL/Valkey fixtures, the `integration` tag and a
targeted fleet lifecycle race. Base-free checks run fuzz seeds; changed-source
CI selects active smoke. `make check-full` retains the explicit full campaigns.
See [contributor verification](CONTRIBUTING.md#verification) for isolated tests,
tool installation and release rehearsal.

The minimum source toolchain is Go 1.27.0.

## License

MIT.

Continue with the [documentation index](docs/README.md).
