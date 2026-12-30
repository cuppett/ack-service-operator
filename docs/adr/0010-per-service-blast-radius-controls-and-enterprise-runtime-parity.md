# ADR-0010: Per-service blast-radius controls and enterprise runtime parity

- **Status:** Accepted
- **Date:** 2026-12-30

## Context

Consolidating 73 independent operators into one umbrella introduces three predictable operational objections from OpenShift SREs and enterprise customers:

1. Version coupling — an umbrella upgrade bumps all enabled controllers together with no way to hold back or roll back a single regressed service.
2. Day-2 config drift — updating `ConfigMap`-backed flags without rolling the Pod silently leaves running controllers on stale configuration; enterprise clusters also require HTTP proxies, custom CAs, infra-node scheduling, and Prometheus scraping.
3. OperatorHub UX — installing via OperatorHub UI without first applying `controllers_namespace_rbac.yaml` produced an opaque `Forbidden` error.

## Decision

- **Per-service version escape hatch:** `spec.imageOverride` lets administrators pin or roll back one service controller (tag or digest) without blocking umbrella upgrades for the other 72 services, surfaced via `ConditionImageOverridden=True`.
- **Automatic config rollouts:** `internal/render` stamps a deterministic SHA-256 `ack.cuppett.dev/config-hash` annotation (covering all ConfigMap keys, proxy env, and IAM auth settings) onto every child Pod template.
- **Proxy & corporate/OpenShift CA parity:** Child controllers inherit `HTTP_PROXY`/`HTTPS_PROXY`/`NO_PROXY` from the manager environment (supporting OpenShift OLM proxy injection) with per-service `spec.workload.proxy` overrides, and support `spec.workload.trustedCABundle` (`sourceType: OpenShiftInjected | ConfigMap`) mounted without `subPath` so rotated CA bundles live-reload.
- **Scheduling, tuning & observability parity:** Expose `tolerations`, `affinity`, `priorityClassName`, bounded `podAnnotations`/`podLabels` (preserving reserved operator selector and SCC annotations), and `maxConcurrentSyncs` (`1`–`32`), always render ClusterIP `Service/ack-<svc>-managed-metrics` (`:8080/metrics`), and support opt-in `ServiceMonitor` (`monitoring.coreos.com/v1`, gracefully skipped when absent).
- **Actionable bootstrap UX:** `classifyReconcileError` translates `ack-system` `Forbidden` / missing-namespace errors into explicit `ControllersNamespaceRBACMissing` / `ControllersNamespaceMissing` conditions pointing directly to `controllers_namespace_rbac.yaml`.

## Consequences

- **Positive:** Achieves full Day-2 enterprise parity with standalone OpenShift ACK operators while eliminating their single-service version-coupling objection.
- **Trade-offs:** Operators using `spec.imageOverride` carry responsibility for removing the pin after an upstream regression is fixed (tracked visibly by `ImageOverridden=True`).
