# ADR-0003: Zero-escalation generated delegated RBAC and persona roles

- **Status:** Accepted
- **Date:** 2026-12-29

## Context

Kubernetes RBAC prevents a controller from creating a `ClusterRole` whose permissions exceed its own unless the controller holds `bind` or `escalate` — both of which are high-severity privilege-escalation vectors that security reviews reject. At the same time, cluster administrators need a clean separation between platform providers who register ACK service controllers (and configure `IAMRoleSelector`) and application tenants who create AWS resources (`Bucket`, `Queue`, `DBInstance`, etc.) in their own namespaces.

## Decision

- **No `bind`, `escalate`, or wildcards (`*`):** `cmd/lockfile-sync` computes the exact, deduplicated union of every `*.services.k8s.aws` rule across all pinned ACK services and generates `internal/controller/zz_generated_lockfile_rbac.go` → `config/rbac/role.yaml`. `TestManagerRBACCoversAllServicesWithoutEscalation` fails CI if any service rule is uncovered or if any wildcard, `bind`, `escalate`, or unexpected namespace rule appears.
- **Two-persona RBAC model:**
  - Static `ClusterRole/ack-service-provider` and `ClusterRole/ack-service-viewer` shipped in the bundle for platform operators managing `ACKServiceController` and `IAMRoleSelector`.
  - Dynamic opt-in per-service tenant roles `ClusterRole/ack-<service>-editor` and `ClusterRole/ack-<service>-viewer` reconciled for each enabled service, granting access to `<service>.services.k8s.aws` resources and `FieldExport` only — never `IAMRoleSelector` and never carrying `aggregate-to-edit`/`aggregate-to-admin` labels.

## Consequences

- **Positive:** Eliminates `bind`/`escalate` entirely while maintaining exact least-privilege delegation across all 73+ services and preventing tenants from escalating via `IAMRoleSelector`.
- **Trade-offs:** Adding a new ACK service requires regenerating `zz_generated_lockfile_rbac.go` and `config/rbac/role.yaml` (automated inside `cmd/lockfile-sync`).
