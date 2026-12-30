# ack-service-operator

A single Kubernetes / OpenShift umbrella operator for **AWS Controllers for Kubernetes (ACK)**, modeled on Azure Service Operator's single-catalog-entry experience while preserving ACK's process and IAM isolation model:

- **One catalog entry** (`ack-service-operator`), empty by default.
- **One Deployment, ServiceAccount, RBAC set, and AWS STS IAM role per enabled service** (`ACKServiceController`). The umbrella manager itself holds **zero AWS credentials**.
- **Built-in standalone overlap guard:** refuses to activate a managed controller (`Phase: Blocked`) while a legacy OLM `Subscription`, pending `InstallPlan`, original `ClusterServiceVersion`, `Deployment`, or `Pod` exists for that service.
- **Controller-managed CRDs via Server-Side Apply:** applies/upgrades pinned upstream service and shared ACK CRDs from an embedded lockfile (`internal/lockfile/`) with zero `ownerReferences` and **never deletes CRDs or application CRs** on `Staged` or deletion.
- **Operator SDK–free OLM packaging:** generates a `registry+v1` bundle (`hack/build-bundle.py`) compatible with both classic OLM and OLM v1 (`AllNamespaces`, no `OperatorConditions`, no `APIService`, no FBC dependency properties).
- **Weekly + CVE fast-track release cadence:** upstream ACK service releases roll into a single lockfile-sync PR rather than spamming dozens of catalog PRs per week.

## API Overview (`ack.cuppett.dev/v1alpha1`)

Each cluster-scoped `ACKServiceController` registers one service from `internal/lockfile/lockfile.yaml`:

```yaml
apiVersion: ack.cuppett.dev/v1alpha1
kind: ACKServiceController
metadata:
  name: s3
spec:
  service: s3
  mode: Staged # Staged (0 replicas) -> Active (1 replica once overlap is clear)
  region: us-east-2
  watchNamespaces:
    - default
  iam:
    roleARN: arn:aws:iam::111122223333:role/ack-s3-controller
    audience: sts.amazonaws.com
  crdManagement:
    mode: Apply
```

## RBAC Personas

- **Service Provider (`ClusterRole/ack-service-provider` + `Role/ack-service-provider-diagnostics` in `ack-system`):** cluster-wide CRUD on `ACKServiceController` and CARM `IAMRoleSelector`, plus read-only troubleshooting of child controller workloads/logs in the central operator namespace.
- **Platform Auditor (`ClusterRole/ack-service-viewer`):** read-only visibility into `ACKServiceController` and `IAMRoleSelector`.
- **Application Tenant (`ClusterRole/ack-<svc>-editor` & `ClusterRole/ack-<svc>-viewer`):** dynamically reconciled per enabled service for opt-in namespace `RoleBinding`s. Grants access only to `<svc>.services.k8s.aws` resources and `FieldExport`s — never `IAMRoleSelector` and never auto-aggregated into built-in `edit`/`admin`.

## Namespace & Security Isolation

- **Two-namespace split (enforced default):** The umbrella manager runs in **`ack-service-operator-system`** (`OwnNamespace` OLM OperatorGroup) and deploys all managed ACK service controllers into **`ack-system`** (`CONTROLLERS_NAMESPACE=ack-system`). Co-locating `OPERATOR_NAMESPACE` and `CONTROLLERS_NAMESPACE` is rejected at startup and during reconciliation, ensuring separate OpenShift SELinux MCS categories, UID ranges, and isolated leader-election Leases.
- **Strict RBAC boundaries:**
  - `ack-service-operator-system` (`CSV permissions`): leader-election `leases` and `events` only — the manager cannot even modify its own Deployment.
  - `ack-system` (`config/rbac/controllers_namespace_rbac.yaml`): workload/SA/ConfigMap/Role writes confined strictly to `ack-system`.
  - Cluster-wide (`CSV clusterPermissions`): read-only `deployments: [list]` for the overlap guard, non-deleting CRD SSA, and the delegated `*.services.k8s.aws` union (zero `bind`, `escalate`, or `*`).
- **Manager egress lock-down:** Apply `config/network-policy/manager-egress-policy.yaml` in `ack-service-operator-system` to restrict manager egress to Kubernetes API server + DNS only (zero internet/AWS egress).

## Documentation & Agent Skills

- **[`docs/INSTALL.md`](docs/INSTALL.md)** — quickstart for installing `ack-service-operator` from the GHCR catalog, creating per-service STS IAM roles, and registering single-replica or 2-replica HA controllers.
- **[`docs/MIGRATION.md`](docs/MIGRATION.md)** — zero-downtime runbook for migrating standalone `ack-*-controller` installations onto `ack-service-operator` (and rollback).
- **[`docs/RELEASE.md`](docs/RELEASE.md)** — weekly lockfile sync, container-arg drift gating, release notes generation, and GHCR/SLSA release publishing.
- **[`docs/adr/`](docs/adr/README.md)** — Architecture Decision Records (`ADR-0001`–`ADR-0010`) capturing design invariants, security boundaries, and trade-offs.
- **Portable agent SOP skills (`skills/`):**
  - `skills/install-operator/SKILL.md` — install the operator and register a service controller on any OpenShift cluster.
  - `skills/migrate-service/SKILL.md` — portable SOP for migrating a live standalone ACK service controller.
  - `skills/release-prep/SKILL.md` — release audit, upstream changelog review, tagging, and GHCR verification.
  - **Claude Code:** auto-discovered via symlinks in `.claude/skills/`.
  - **Hermes Agent:** add `<repo>/skills` to `skills.external_dirs`.

## Releases & OLM Catalog

Tagging a semantic release (`git tag -s v0.1.0 && git push origin v0.1.0`) runs `.github/workflows/release.yml`, which verifies build/tests/linters and publishes:

- **Manager (`linux/amd64`, `linux/arm64`, Red Hat Hardened Images `hi/static`):** `ghcr.io/cuppett/ack-service-operator:vX.Y.Z`
- **OLM Bundle (`registry+v1`, AWS ACK SVG icon, 74 `relatedImages`):** `ghcr.io/cuppett/ack-service-operator-bundle:vX.Y.Z`
- **File-Based Catalog (`linux/amd64`, `linux/arm64`, `opm validate` gated):** `ghcr.io/cuppett/ack-service-operator-catalog:vX.Y.Z` & `:latest`
- **SLSA build provenance attestations** for all three images plus a GitHub Release attaching `ack-service-operator-install.yaml`, `catalog-index.yaml`, and `lockfile.yaml`.

### Development

```sh
make manifests generate vet build test lint-api
```

To generate an OLM `registry+v1` bundle and validated FBC catalog locally:

```sh
python3 hack/build-bundle.py 0.1.0 <registry>/ack-service-operator@sha256:<digest> dist/bundle
python3 hack/build-catalog.py --version 0.1.0 --bundle-ref <registry>/ack-service-operator-bundle@sha256:<digest> --out-dir dist/catalog
```
