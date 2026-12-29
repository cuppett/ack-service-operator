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

- **Namespace-scoped workload writes:** The manager’s write permissions on `deployments`, `serviceaccounts`, `configmaps`, `roles`, `rolebindings`, `leases`, and `events` are confined to a namespace-scoped `Role` (`spec.install.spec.permissions` in the OLM CSV). Its `ClusterRole` holds only read-only `deployments: [list]` for the legacy overlap guard, non-deleting CRD SSA, and the delegated `*.services.k8s.aws` union (zero `bind`, `escalate`, or `*`).
- **Optional two-namespace split (`--controllers-namespace` / `CONTROLLERS_NAMESPACE`):** Run the manager in `ack-operator-system` (holding its own leader-election Lease and OpenShift SELinux MCS category) and deploy all child ACK controllers into `ack-system` by setting `CONTROLLERS_NAMESPACE=ack-system` and creating a `RoleBinding` in `ack-system` granting the manager ServiceAccount the namespace `Role`.
- **Manager egress lock-down:** Apply `config/network-policy/manager-egress-policy.yaml` to restrict the manager pod to Kubernetes API server + DNS egress only (zero internet/AWS egress).

## Development

```sh
make manifests generate vet build test
```

To build an OLM `registry+v1` bundle without `operator-sdk`:

```sh
python3 hack/build-bundle.py 0.1.0 <registry>/ack-service-operator@sha256:<digest>
```

## Design Notes & Evidence

Full architecture, live ROSA HCP S3/SQS handoff results, CRD ownership analysis, and upstream roadmap live in `~/Nextcloud/Projects/ack-umbrella-operator/`.
