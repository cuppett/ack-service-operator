# ADR-0008: High availability and AWS zone-aware topology spread

- **Status:** Accepted
- **Date:** 2026-12-30

## Context

All 73 upstream ACK service controllers carry `coordination.k8s.io/leases` RBAC and support active/standby high availability via Kubernetes `Lease` leader election (`ack-<service-group>`). Overloading `spec.mode` (`Staged` | `Active`) with an `HA` enum value would conflate lifecycle/handoff activation state with replica count, losing HA configuration whenever an operator is temporarily staged during maintenance or rollback.

## Decision

Keep `spec.mode` strictly orthogonal (`Staged` = 0 replicas, `Active` = running) and place HA controls under `spec.workload`:

- `spec.workload.replicas` (`1`–`3`, default `1`; `2` recommended for AWS active/standby HA).
- CRD CEL validation requires `spec.workload.leaderElection == "Enabled"` whenever `replicas > 1`, preventing split-brain AWS reconciliation.
- Deployment rollout strategy automatically uses `RollingUpdate` (`maxSurge: 1, maxUnavailable: 0`) whenever `replicas > 1` or `leaderElection == Enabled`, and `Recreate` for single non-elected replicas (matching upstream ACK Helm charts).
- Whenever `replicas > 1`, `internal/render` automatically renders:
  - `topologySpreadConstraints` on `topology.kubernetes.io/zone` (`maxSkew: 1`) and `kubernetes.io/hostname` (`maxSkew: 1`), defaulting `whenUnsatisfiable` to `ScheduleAnyway` (configurable to `DoNotSchedule` via `spec.workload.topologySpreadPolicy`) so multi-AZ clusters spread cleanly without deadlocking single-AZ dev clusters or Karpenter provisioning.
  - A `PodDisruptionBudget` (`minAvailable: 1`) in `ack-system`, automatically pruned when scaled back to 1 or deleted.

## Consequences

- **Positive:** Production controllers (verified live on ROSA with `rds` at `2/2` across two availability zones with active leader election and PDB) tolerate single-AZ or node drains seamlessly while preserving `Staged` ↔ `Active` handoff simplicity.
- **Trade-offs:** Multi-replica controllers consume proportional standby memory/CPU (opt-in per service so low-criticality services stay at 1 replica).
