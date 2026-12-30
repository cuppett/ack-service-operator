# ADR-0004: Non-destructive Server-Side Apply CRD ownership and fail-closed overlap guard

- **Status:** Accepted
- **Date:** 2026-12-28

## Context

In classic OLM, deleting a `Subscription` stops OLM tracking and deleting a `ClusterServiceVersion` removes the controller `Deployment` and generated RBAC, while standalone ACK CRDs carry no `ownerReferences` and remain intact so live AWS resources are not garbage-collected. Migrating live production services (S3, SQS, RDS) from standalone `ack-*-controller` installations onto `ack-service-operator` requires guaranteeing two invariants:

1. No CRD, application CR, or AWS resource is ever deleted during migration, disablement, or operator uninstall.
2. Two controllers for the same AWS service must never run concurrently and race against the AWS API.

## Decision

- **Non-destructive CRD lifecycle:** When `spec.crdManagement.mode` is `Apply` (default), `internal/crds` applies the service's pinned CRDs plus shared ACK CRDs (`FieldExport`, `IAMRoleSelector`) from the embedded lockfile via Server-Side Apply with **zero `ownerReferences`**. The manager's ClusterRole deliberately omits `delete` on `customresourcedefinitions`. Deleting or staging an `ACKServiceController` never deletes CRDs or application CRs.
- **Fail-closed overlap guard:** Before scaling any `Active` controller above zero replicas, `internal/overlap.Detector` scans cluster-wide for any competing standalone `Subscription`, `InstallPlan`, non-copied `ClusterServiceVersion` (`!olm.copiedFrom`), `Deployment`, or `Pod` (including terminating pods). On any match — or any unexpected API error — the controller fails closed at `0` replicas (`Ready=False`, `Reason=Blocked`). On vanilla Kubernetes without OLM CRDs, `meta.IsNoMatchError` skips OLM types and still checks `Deployment`s and `Pod`s.

## Consequences

- **Positive:** Enables reversible, zero-downtime live handovers (proven on ROSA for S3, SQS, and production RDS) with zero competing writers and zero risk of accidental CRD garbage collection.
- **Trade-offs:** Upgrading or retiring orphaned CRDs after full uninstall remains an explicit administrator action, matching upstream Kubernetes and OLM safety norms.
