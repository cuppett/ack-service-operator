# ADR-0002: Enforced two-namespace `OwnNamespace` isolation and zero-credential manager

- **Status:** Accepted (amended by [ADR-0011](0011-rename-manager-namespace-to-ack-service-operator.md) — default manager namespace renamed from `ack-service-operator-system` to `ack-service-operator`)
- **Date:** 2026-12-30

## Context

Running the umbrella manager in the same namespace (`ack-system`) as managed ACK service controllers would place the manager's elevated RBAC beside AWS-facing controller pods, widening the blast radius if a child controller were compromised. Additionally, classic OLM's `AllNamespaces` OperatorGroup mirrors namespace CSV `permissions` into a `ClusterRole`, granting cluster-wide workload write rights unless constrained.

Finally, crashing in a tight `CrashLoopBackOff` on misconfigured namespace env vars hides diagnostic logs and generates unnecessary pod churn.

## Decision

Enforce a strict two-namespace split as the default and only supported topology:

- **Manager namespace:** `ack-service-operator-system` (`operatorframework.io/suggested-namespace: ack-service-operator-system`, `OwnNamespace` OperatorGroup; `AllNamespaces` kept supported in CSV for OLM v1 compatibility). CSV `permissions` in this namespace grant only `leases` and `events`.
- **Controllers namespace:** `ack-system` (`CONTROLLERS_NAMESPACE=ack-system`). All child `Deployment`, `ServiceAccount`, `ConfigMap`, `Service`, `PodDisruptionBudget`, `ServiceMonitor`, `Role`, and `RoleBinding` writes are confined strictly to `ack-system` via `config/rbac/controllers_namespace_rbac.yaml`.
- **Zero AWS credentials & locked egress:** The umbrella manager holds no AWS IAM role, never reads or caches `Secret`s, and ships `config/network-policy/manager-egress-policy.yaml` restricting manager egress to the Kubernetes API server and DNS only.
- **Non-crashlooping configuration guard:** If `OPERATOR_NAMESPACE == CONTROLLERS_NAMESPACE` or either is empty, the manager skips leader election, controller registration, and all cache watches, keeps `/healthz/live` green (`200 OK`) so the pod stays inspectable, and fails `/readyz` and `/healthz` (`500`).

## Consequences

- **Positive:** Distinct namespaces yield distinct OpenShift SELinux MCS labels and UID ranges between manager and child pods, zero cluster-wide workload write privileges on the manager, and clean diagnostics on misconfiguration.
- **Trade-offs:** Classic OLM does not create RBAC in a second namespace automatically; `controllers_namespace_rbac.yaml` must be applied during bootstrap (surfaced cleanly via `ControllersNamespaceRBACMissing` status condition if omitted).
