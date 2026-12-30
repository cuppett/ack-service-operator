# Installing & Registering `ack-service-operator` on OpenShift

This guide installs `ack-service-operator` from the public GHCR File-Based Catalog onto an OpenShift / ROSA cluster and registers your first AWS service controller with a dedicated STS IAM role.

## Architecture Summary

- **Two-namespace isolation (`OwnNamespace`):**
  - Manager runs in **`ack-service-operator-system`** with zero AWS credentials and zero cluster-wide workload write permissions.
  - Managed ACK service controllers run in **`ack-system`** under dedicated per-service `ServiceAccount`s (`ack-<service>-managed`) bound to distinct AWS IAM OIDC roles.
- **On-demand activation:** All 73 pinned AWS services are embedded in the operator's lockfile; disabled services consume zero pods and install zero CRDs.
- **High availability (optional):** Set `spec.workload.replicas: 2` with `spec.workload.leaderElection: Enabled` for active/standby leader election, AWS availability-zone + hostname `topologySpreadConstraints`, and a `PodDisruptionBudget` (`minAvailable: 1`).

---

## Step 1: Install the Operator & Scoped `ack-system` RBAC

Apply the self-contained release install manifest (creates the `CatalogSource` tracking `ghcr.io/cuppett/ack-service-operator-catalog:latest`, `ack-service-operator-system` namespace + `OwnNamespace` `OperatorGroup` + `Subscription` with `installPlanApproval: Manual`, and `ack-system` namespace + scoped controller-manager `Role`/`RoleBinding`):

```bash
export RELEASE_TAG="v0.1.8" # or latest tag from GitHub Releases
oc apply -f "https://github.com/cuppett/ack-service-operator/releases/download/${RELEASE_TAG}/ack-service-operator-install.yaml"
```

Optionally lock down manager egress to Kubernetes API server + DNS only:

```bash
oc apply -f "https://raw.githubusercontent.com/cuppett/ack-service-operator/${RELEASE_TAG}/config/network-policy/manager-egress-policy.yaml"
```

Approve the pending `InstallPlan` once OLM resolves it:

```bash
oc -n ack-service-operator-system get installplan
oc -n ack-service-operator-system patch installplan <installplan-name> --type=merge -p '{"spec":{"approved":true}}'
oc -n ack-service-operator-system rollout status deploy/ack-service-operator-controller-manager --timeout=120s
```

---

## Step 2: Create a Dedicated AWS IAM Role for a Service

Each service controller assumes **its own** AWS IAM role via STS Web Identity (`sts:AssumeRoleWithWebIdentity`). The umbrella operator never creates or mutates IAM roles.

For service `<service>` (for example `s3`), bind the role's OIDC trust policy strictly to `system:serviceaccount:ack-system:ack-<service>-managed` and audience `sts.amazonaws.com`:

```bash
export SVC="s3"
export AWS_ACCOUNT_ID="<12-digit-account-id>"
export OIDC_PROVIDER="<cluster-oidc-provider-host-and-path>" # e.g. oidc.op1.openshiftapps.com/<id>
export ROLE_NAME="ack-${SVC}-controller"

jq -n \
  --arg acct "$AWS_ACCOUNT_ID" \
  --arg oidc "$OIDC_PROVIDER" \
  --arg sub "system:serviceaccount:ack-system:ack-${SVC}-managed" \
  '{
    Version: "2012-10-17",
    Statement: [{
      Effect: "Allow",
      Principal: { Federated: ("arn:aws:iam::" + $acct + ":oidc-provider/" + $oidc) },
      Action: "sts:AssumeRoleWithWebIdentity",
      Condition: {
        StringEquals: {
          ($oidc + ":sub"): $sub,
          ($oidc + ":aud"): "sts.amazonaws.com"
        }
      }
    }]
  }' > "/tmp/${ROLE_NAME}-trust.json"

aws iam create-role \
  --role-name "$ROLE_NAME" \
  --assume-role-policy-document "file:///tmp/${ROLE_NAME}-trust.json"
```

Attach only the AWS service permissions required by `<service>` (for example least-privilege S3 permissions for `s3`).

---

## Step 3: Register an `ACKServiceController`

Start in `mode: Staged` (0 replicas) to verify CRDs and RBAC, or go directly to `mode: Active` on a fresh cluster with no existing standalone `ack-<service>-controller`:

### Single-Replica Controller

```yaml
apiVersion: ack.cuppett.dev/v1alpha1
kind: ACKServiceController
metadata:
  name: s3
spec:
  service: s3
  mode: Active
  region: us-east-2
  iam:
    roleARN: arn:aws:iam::<account-id>:role/ack-s3-controller
    audience: sts.amazonaws.com
  crdManagement:
    mode: Apply
  workload:
    logLevel: info
    carm: Disabled
    leaderElection: Disabled
```

### High-Availability Controller (2 Replicas Across AWS AZs)

```yaml
apiVersion: ack.cuppett.dev/v1alpha1
kind: ACKServiceController
metadata:
  name: rds
spec:
  service: rds
  mode: Active
  region: us-east-2
  iam:
    roleARN: arn:aws:iam::<account-id>:role/ack-rds-controller
    audience: sts.amazonaws.com
  crdManagement:
    mode: Apply
  workload:
    replicas: 2
    leaderElection: Enabled
    topologySpreadPolicy: ScheduleAnyway # or DoNotSchedule for strict multi-AZ
    logLevel: info
```

> Setting `replicas > 1` requires `leaderElection: Enabled` (enforced by CRD CEL admission), automatically switches the child Deployment to `RollingUpdate`, adds `topology.kubernetes.io/zone` and `kubernetes.io/hostname` spread constraints, and manages a `PodDisruptionBudget` (`minAvailable: 1`) in `ack-system`.

---

## Step 4: Verify Controller Health & Tenant RBAC

```bash
oc get acksvc
oc -n ack-system get deploy,pods,pdb -l app.kubernetes.io/part-of=ack-service-operator
oc -n ack-system logs deploy/ack-s3-managed --tail=20
```

Expected:
- `oc get acksvc` shows `READY=True`, `REASON=Active`, and the pinned `VERSION`.
- Dynamic opt-in tenant roles `ClusterRole/ack-<service>-editor` and `ClusterRole/ack-<service>-viewer` are created automatically for binding to application namespaces via `RoleBinding`.

---

## Next Steps

- Migrating an existing standalone `ack-*-controller` installation? Follow [`docs/MIGRATION.md`](MIGRATION.md).
- Releasing or auditing weekly lockfile updates? See [`docs/RELEASE.md`](RELEASE.md).
