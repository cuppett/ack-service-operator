# ADR-0006: Hardened controller-runtime cache and Red Hat Hardened Images

- **Status:** Accepted
- **Date:** 2026-12-30

## Context

Default `controller-runtime` caches lazily start cluster-wide list/watch informers on the first `Client.Get` or `Client.List` for any type — causing severe heap bloat and unnecessary API server load if a controller ever reads `Secret`, `ConfigMap`, `Pod`, `Namespace`, or `CustomResourceDefinition` objects across large multi-tenant OpenShift clusters. Separately, shipping a minimal, non-root, shell-less static container built from Red Hat Hardened Images minimizes CVE exposure and aligns with OpenShift security standards.

## Decision

- **Tightly scoped cache (`internal/controller/cache.go`):**
  - `DefaultNamespaces` restricted strictly to `CONTROLLERS_NAMESPACE` (`ack-system`).
  - `ByObject` label-filtered on `ack.cuppett.dev/managed-by=ack-service-operator` for managed child kinds (`Deployment`, `Service`, `PodDisruptionBudget`, `ServiceAccount`, `ConfigMap`, `Role`, `RoleBinding`, `ClusterRole`, `ClusterRoleBinding`).
  - `ReaderFailOnMissingInformer: true` prevents silent lazy creation of unexpected informers.
  - `DefaultTransform: cache.TransformStripManagedFields()` drops SSA `managedFields` from cached objects.
  - `DisableFor` explicitly bypasses the cache for `Secret`, `Namespace`, `Pod`, `CustomResourceDefinition`, and unstructured objects (`Unstructured: false`).
  - Verified by envtest suite `internal/controller/cache_test.go`.
- **Hardened multi-arch container & supply chain:** `Dockerfile` cross-compiles natively (`FROM --platform=$BUILDPLATFORM registry.access.redhat.com/hi/go:1.27`) and packages a static `CGO_ENABLED=0` binary on `registry.access.redhat.com/hi/static:latest` (`USER 65532:65532`, no shell, no glibc). `.github/workflows/release.yml` publishes `linux/amd64` + `linux/arm64` images with SLSA build provenance attestations.

## Consequences

- **Positive:** Constant, tiny manager memory footprint regardless of cluster size; minimal CVE surface (0 open Dependabot alerts); native multi-arch builds without slow QEMU emulation.
- **Trade-offs:** Any future controller code that queries a new Kubernetes kind must explicitly add it to `BuildCacheOptions` or `DisableFor` (enforced loudly at runtime and in envtest).
