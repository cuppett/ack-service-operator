# Architecture Decision Records

Decisions are numbered sequentially and never rewritten once accepted;
superseding a decision happens through a new ADR that references it.

| ADR | Title | Status |
|---|---|---|
| [0001](0001-single-umbrella-unmodified-ack-operands.md) | Single umbrella operator with unmodified upstream ACK operands | Accepted |
| [0002](0002-enforced-two-namespace-ownnamespace-isolation.md) | Enforced two-namespace `OwnNamespace` isolation and zero-credential manager | Accepted *(amended by [0011](0011-rename-manager-namespace-to-ack-service-operator.md))* |
| [0003](0003-zero-escalation-generated-delegated-rbac-and-persona-roles.md) | Zero-escalation generated delegated RBAC and persona roles | Accepted |
| [0004](0004-non-destructive-ssa-crd-ownership-and-overlap-guard.md) | Non-destructive Server-Side Apply CRD ownership and fail-closed overlap guard | Accepted |
| [0005](0005-weekly-lockfile-sync-with-cve-fast-track-and-drift-gate.md) | Weekly rolling lockfile sync with CVE fast-track and container-arg drift gate | Accepted |
| [0006](0006-hardened-manager-cache-and-hummingbird-images.md) | Hardened controller-runtime cache and Red Hat Hardened Images | Accepted |
| [0007](0007-adopt-openshift-api-conventions-and-olmv1-crd-safety.md) | Adopt OpenShift API conventions and OLM v1 CRD upgrade safety | Accepted |
| [0008](0008-high-availability-and-topology-spread.md) | High availability and AWS zone-aware topology spread | Accepted |
| [0009](0009-credential-free-manager-and-pluggable-child-iam-auth.md) | Credential-free manager and pluggable child IAM authentication | Accepted |
| [0010](0010-per-service-blast-radius-controls-and-enterprise-runtime-parity.md) | Per-service blast-radius controls and enterprise runtime parity | Accepted |
| [0011](0011-rename-manager-namespace-to-ack-service-operator.md) | Rename default manager namespace to `ack-service-operator` | Accepted |

Use [`0000-template.md`](0000-template.md) for new records.

## Writing conventions

- An ADR records a decision and the context that produced it. Consequences
  may state **current limitations** ("X is not supported") but not **plans**
  or open tasks.
- Keep records concise and verifiable against code, tests, or live evidence.
- Never embed personal account IDs, cluster hostnames, or secrets.
