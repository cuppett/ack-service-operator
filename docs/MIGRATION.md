# Migrating from Standalone ACK Operators to `ack-service-operator`

This runbook moves a live AWS service (for example `s3`, `sqs`, or `rds`) from a standalone OpenShift community operator (`ack-<service>-controller`) to `ack-service-operator` **one service at a time** with:

- **Zero recreation** of AWS resources or Kubernetes custom resources (`Bucket`, `Queue`, `DBInstance`, etc.)
- **Zero changes** to application YAML
- **Zero competing writers** (enforced by the umbrella's overlap guard)
- **Strict IAM isolation** (each service keeps its own dedicated STS IAM role and `ServiceAccount`)

> **Why CRDs and AWS resources survive:** Deleting an OLM `Subscription` stops OLM tracking; deleting a `ClusterServiceVersion` removes only the old controller `Deployment` and its generated RBAC. Standalone ACK CRDs carry no `ownerReferences` and are never garbage-collected when the standalone operator is uninstalled. `ack-service-operator` upgrades CRDs via Server-Side Apply with zero `ownerReferences` and never deletes CRDs on disable or uninstall.

---

## Prerequisites

1. `ack-service-operator` installed in **`ack-service-operator-system`** (`OwnNamespace` OperatorGroup), with scoped child RBAC (`config/rbac/controllers_namespace_rbac.yaml`) applied in **`ack-system`**.
2. Freeze any GitOps reconciler (Argo CD / Flux) managing the legacy `Subscription` for the service being migrated so it does not recreate the standalone operator mid-handoff.
3. Verify the target service is present in the installed operator's lockfile (73 services in `v0.1.8+`).

---

## Step 1: Capture Pre-Migration Inventory

Record the existing standalone configuration so the managed replacement matches it verbatim (missing tags, watch namespaces, or region settings cause drift):

```bash
export SVC="<service>"           # e.g. rds, s3, sqs
export LEGACY_NS="ack-system"    # namespace hosting standalone ack-${SVC}-controller

# Save Subscription, CSV, ServiceAccount IAM annotation, and ConfigMap
oc -n "$LEGACY_NS" get subscription "ack-${SVC}-controller" -o yaml > "/tmp/ack-${SVC}-sub.yaml"
oc -n "$LEGACY_NS" get csv -o name | grep "ack-${SVC}-controller"
oc -n "$LEGACY_NS" get sa "ack-${SVC}-controller" -o jsonpath='{.metadata.annotations.eks\.amazonaws\.com/role-arn}{"\n"}'
oc -n "$LEGACY_NS" get cm "ack-${SVC}-user-config" -o yaml > "/tmp/ack-${SVC}-cm.yaml"

# Record existing application CRs and their ACK.ResourceSynced status
oc get crd -o name | grep "\.${SVC}\.services\.k8s\.aws$"
```

Inspect `/tmp/ack-${SVC}-cm.yaml` and note:
- `AWS_REGION`
- `ACK_WATCH_NAMESPACE` (empty means all namespaces)
- `ACK_RESOURCE_TAGS`
- `ENABLE_CARM`, `ENABLE_LEADER_ELECTION`, `ACK_LOG_LEVEL`, `FEATURE_GATES`, `AWS_ENDPOINT_URL`

---

## Step 2: Dual-Trust the Service's AWS IAM Role

Add the umbrella-managed `ServiceAccount` subject (`system:serviceaccount:ack-system:ack-${SVC}-managed`) **alongside** the existing standalone subject (`system:serviceaccount:${LEGACY_NS}:ack-${SVC}-controller`) in the IAM role's OIDC trust policy so there is zero authentication gap during cutover (and instant rollback remains possible):

```bash
export ROLE_NAME="<iam-role-name>"
export AWS_ACCOUNT_ID="<12-digit-account-id>"
export OIDC_PROVIDER="<oidc-provider-host-and-path>" # e.g. oidc.op1.openshiftapps.com/<id>

aws iam get-role --role-name "$ROLE_NAME" --query 'Role.AssumeRolePolicyDocument' > "/tmp/ack-${SVC}-trust-backup.json"

jq -n \
  --arg acct "$AWS_ACCOUNT_ID" \
  --arg oidc "$OIDC_PROVIDER" \
  --arg oldSub "system:serviceaccount:${LEGACY_NS}:ack-${SVC}-controller" \
  --arg newSub "system:serviceaccount:ack-system:ack-${SVC}-managed" \
  '{
    Version: "2012-10-17",
    Statement: [{
      Effect: "Allow",
      Principal: { Federated: ("arn:aws:iam::" + $acct + ":oidc-provider/" + $oidc) },
      Action: "sts:AssumeRoleWithWebIdentity",
      Condition: {
        StringEquals: {
          ($oidc + ":sub"): [$oldSub, $newSub]
        }
      }
    }]
  }' > "/tmp/ack-${SVC}-trust-dual.json"

aws iam update-assume-role-policy --role-name "$ROLE_NAME" --policy-document "file:///tmp/ack-${SVC}-trust-dual.json"
```

---

## Step 3: Stage the Managed Controller & Verify Overlap Guard

Create the cluster-scoped `ACKServiceController` matching Step 1's region, watch namespaces, role ARN, and workload flags. Setting `mode: Active` immediately while the standalone operator still exists exercises the built-in overlap guard:

```yaml
apiVersion: ack.cuppett.dev/v1alpha1
kind: ACKServiceController
metadata:
  name: <service>
spec:
  service: <service>
  mode: Active
  region: <aws-region>
  # Omit watchNamespaces to watch all namespaces (matching ACK_WATCH_NAMESPACE="")
  iam:
    roleARN: arn:aws:iam::<account-id>:role/<iam-role-name>
    audience: sts.amazonaws.com
  crdManagement:
    mode: Apply
  workload:
    logLevel: info
    carm: Disabled
    leaderElection: Disabled
    resourceTags: "<exact ACK_RESOURCE_TAGS from Step 1>"
```

Verify the overlap guard holds the candidate at **0 replicas** (`Ready=False`, `Reason=Blocked`):

```bash
oc get acksvc "$SVC"
oc -n ack-system get deploy "ack-${SVC}-managed"
```

Expected: `acksvc` reports `READY=False`, `REASON=Blocked`, and `ack-${SVC}-managed` is `0/0`. All service CRDs are now Server-Side Applied with zero `ownerReferences`.

---

## Step 4: Retire Standalone `ack-${SVC}-controller`

Delete **only** the legacy `Subscription` and `ClusterServiceVersion`(s). **Do not delete any CRDs or application CRs.**

```bash
oc -n "$LEGACY_NS" delete subscription "ack-${SVC}-controller"
oc -n "$LEGACY_NS" delete csv $(oc -n "$LEGACY_NS" get csv -o name | grep "ack-${SVC}-controller")
```

Confirm all legacy pods are gone:

```bash
oc -n "$LEGACY_NS" get pods -l "app.kubernetes.io/name=ack-${SVC}-controller"
```

---

## Step 5: Verify Automatic Activation & Reconciliation

Once the legacy `Subscription`, `CSV`, `Deployment`, and `Pod` are gone, `ack-service-operator` automatically clears `OverlapClear=True` and scales `ack-${SVC}-managed` to `1/1`:

```bash
oc get acksvc "$SVC"
oc -n ack-system rollout status "deployment/ack-${SVC}-managed" --timeout=120s
oc -n ack-system logs "deployment/ack-${SVC}-managed" --tail=30
```

Verify:
1. `oc get acksvc "$SVC"` shows `READY=True`, `REASON=Active`.
2. Controller logs show clean worker startup with no STS `AccessDenied` or flag errors.
3. Existing application CRs still report `ACK.ResourceSynced=True` and unchanged AWS endpoints/ARNs.
4. Tenant RBAC roles `ClusterRole/ack-${SVC}-editor` and `ClusterRole/ack-${SVC}-viewer` exist.

---

## Step 6: Cleanup & Tighten IAM Trust Policy

Once the managed controller is healthy and reconciled:

1. Remove the orphaned legacy ConfigMap (`ack-${SVC}-user-config`):
   ```bash
   oc -n "$LEGACY_NS" delete configmap "ack-${SVC}-user-config" --ignore-not-found
   ```
2. Prune the retired standalone `ServiceAccount` subject from the IAM role trust policy so only `system:serviceaccount:ack-system:ack-${SVC}-managed` can assume it:
   ```bash
   jq -n \
     --arg acct "$AWS_ACCOUNT_ID" \
     --arg oidc "$OIDC_PROVIDER" \
     --arg newSub "system:serviceaccount:ack-system:ack-${SVC}-managed" \
     '{
       Version: "2012-10-17",
       Statement: [{
         Effect: "Allow",
         Principal: { Federated: ("arn:aws:iam::" + $acct + ":oidc-provider/" + $oidc) },
         Action: "sts:AssumeRoleWithWebIdentity",
         Condition: {
           StringEquals: { ($oidc + ":sub"): $newSub }
         }
       }]
     }' > "/tmp/ack-${SVC}-trust-final.json"
   aws iam update-assume-role-policy --role-name "$ROLE_NAME" --policy-document "file:///tmp/ack-${SVC}-trust-final.json"
   ```
3. Unfreeze GitOps after replacing the standalone `Subscription` manifest with the new `ACKServiceController` CR.

---

## Rollback Procedure

If you need to revert back to standalone `ack-${SVC}-controller`:

1. Restore the dual-trust IAM policy from `/tmp/ack-${SVC}-trust-dual.json` (or original backup `/tmp/ack-${SVC}-trust-backup.json`).
2. Park the managed controller at zero replicas first:
   ```bash
   oc patch acksvc "$SVC" --type=merge -p '{"spec":{"mode":"Staged"}}'
   oc -n ack-system wait --for=delete pod -l "ack.cuppett.dev/service=${SVC},ack.cuppett.dev/managed-by=ack-service-operator" --timeout=60s
   ```
3. Restore `/tmp/ack-${SVC}-cm.yaml` and reapply `/tmp/ack-${SVC}-sub.yaml` (pinned to the prior `startingCSV` with `installPlanApproval: Manual`), approve its `InstallPlan`, and confirm the standalone controller returns `1/1`.
4. Delete `ACKServiceController/${SVC}` only after standalone is healthy (CRDs and AWS resources remain untouched).
