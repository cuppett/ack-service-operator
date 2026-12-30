---
name: migrate-service
description: "Use when migrating a standalone ACK operator to ack-service-operator."
metadata:
  version: 1.0.0
  tags: [ack, openshift, olm, migration, iam, sts]
---

# Standalone ACK to Umbrella Migration SOP

Migrate one live AWS service from a standalone `ack-<service>-controller` OLM installation to `ack-service-operator` without recreating AWS resources, modifying application CRs, or introducing competing writers.

## Inputs

Bind all values via environment variables (never hardcode cluster contexts, accounts, or role names):

- `KUBE_CONTEXT` — target Kubernetes/OpenShift kubeconfig context name.
- `AWS_PROFILE` — AWS CLI profile authorized to update the service's IAM role trust policy.
- `AWS_REGION` — AWS region for the service controller (e.g. `us-east-2`).
- `AWS_ACCOUNT_ID` — 12-digit AWS account ID owning the IAM role.
- `OIDC_PROVIDER` — cluster OIDC provider host/path without `https://` (e.g. `oidc.op1.openshiftapps.com/<id>`).
- `SVC` — ACK short service name (e.g. `rds`, `s3`, `sqs`).
- `LEGACY_NS` — namespace running standalone `ack-${SVC}-controller` (typically `ack-system`).
- `IAM_ROLE_NAME` — existing IAM role name for this service.
- `WATCH_NAMESPACES_JSON` — JSON array of watched namespaces (e.g. `[]` for all namespaces, `["app-ns"]` for scoped).
- `RESOURCE_TAGS` — exact `ACK_RESOURCE_TAGS` string from the legacy ConfigMap (may be empty `""`).

## Preconditions

1. Confirm `ack-service-operator` is Ready in `ack-service-operator-system` and scoped child RBAC exists in `ack-system`:
   ```bash
   oc --context "$KUBE_CONTEXT" -n ack-service-operator-system get deploy ack-service-operator-controller-manager
   oc --context "$KUBE_CONTEXT" -n ack-system get rolebinding ack-service-operator-controllers-manager
   ```
   **Expect:** manager `1/1`, RoleBinding exists. Stop if missing.
2. Confirm GitOps automation managing legacy `Subscription/ack-${SVC}-controller` is paused.
3. Confirm AWS CLI caller identity matches `$AWS_ACCOUNT_ID`:
   ```bash
   aws --profile "$AWS_PROFILE" sts get-caller-identity --query 'Account' --output text
   ```
   **Expect:** equals `$AWS_ACCOUNT_ID`.

## Procedure

### Step 1 — Snapshot legacy controller state

```bash
mkdir -p "/tmp/ack-migrate-${SVC}"
oc --context "$KUBE_CONTEXT" -n "$LEGACY_NS" get subscription "ack-${SVC}-controller" -o yaml > "/tmp/ack-migrate-${SVC}/subscription.yaml"
oc --context "$KUBE_CONTEXT" -n "$LEGACY_NS" get cm "ack-${SVC}-user-config" -o yaml > "/tmp/ack-migrate-${SVC}/configmap.yaml"
aws --profile "$AWS_PROFILE" iam get-role --role-name "$IAM_ROLE_NAME" --query 'Role.AssumeRolePolicyDocument' > "/tmp/ack-migrate-${SVC}/trust-backup.json"
```

**Success:** all three backup files are non-empty.
**On failure:** stop before mutating IAM or cluster state.

### Step 2 — Dual-trust the IAM role for both legacy and managed ServiceAccounts

```bash
jq -n \
  --arg acct "$AWS_ACCOUNT_ID" \
  --arg oidc "$OIDC_PROVIDER" \
  --arg oldSub "system:serviceaccount:${LEGACY_NS}:ack-${SVC}-controller" \
  --arg newSub "system:serviceaccount:ack-system:ack-${SVC}-managed" \
  '{Version:"2012-10-17",Statement:[{Effect:"Allow",Principal:{Federated:("arn:aws:iam::"+$acct+":oidc-provider/"+$oidc)},Action:"sts:AssumeRoleWithWebIdentity",Condition:{StringEquals:{($oidc+":sub"):[$oldSub,$newSub]}}}]}' \
  > "/tmp/ack-migrate-${SVC}/trust-dual.json"
aws --profile "$AWS_PROFILE" iam update-assume-role-policy --role-name "$IAM_ROLE_NAME" --policy-document "file:///tmp/ack-migrate-${SVC}/trust-dual.json"
```

**Success:** exit 0; read back `aws --profile "$AWS_PROFILE" iam get-role --role-name "$IAM_ROLE_NAME"` shows both subjects.
**On failure:** stop immediately; cluster state is untouched.

### Step 3 — Create `ACKServiceController` and verify overlap guard blocks activation

```bash
jq -n \
  --arg svc "$SVC" \
  --arg region "$AWS_REGION" \
  --arg roleArn "arn:aws:iam::${AWS_ACCOUNT_ID}:role/${IAM_ROLE_NAME}" \
  --arg tags "$RESOURCE_TAGS" \
  --argjson watch "$WATCH_NAMESPACES_JSON" \
  '{apiVersion:"ack.cuppett.dev/v1alpha1",kind:"ACKServiceController",metadata:{name:$svc},spec:({service:$svc,mode:"Active",region:$region,iam:{roleARN:$roleArn,audience:"sts.amazonaws.com"},crdManagement:{mode:"Apply"},workload:({logLevel:"info",carm:"Disabled",leaderElection:"Disabled"} + (if $tags != "" then {resourceTags:$tags} else {} end))} + (if ($watch | length) > 0 then {watchNamespaces:$watch} else {} end))}' \
  | oc --context "$KUBE_CONTEXT" apply -f -
```

Verify the overlap guard holds `ack-${SVC}-managed` at `0/0`:

```bash
oc --context "$KUBE_CONTEXT" get acksvc "$SVC"
oc --context "$KUBE_CONTEXT" -n ack-system get deploy "ack-${SVC}-managed"
```

**Success:** `acksvc` reports `READY=False`, `REASON=Blocked`, and `ack-${SVC}-managed` has `0/0` replicas.
**On failure:** if `ack-${SVC}-managed` scaled to `1` while legacy is still running, immediately patch `spec.mode=Staged` and stop.

### Step 4 — Remove standalone `Subscription` and `ClusterServiceVersion`(s)

**NEVER delete CRDs, application CRs, or AWS resources.**

```bash
oc --context "$KUBE_CONTEXT" -n "$LEGACY_NS" delete subscription "ack-${SVC}-controller"
LEGACY_CSVS=$(oc --context "$KUBE_CONTEXT" -n "$LEGACY_NS" get csv -o name | grep "ack-${SVC}-controller" || true)
if [ -n "$LEGACY_CSVS" ]; then oc --context "$KUBE_CONTEXT" -n "$LEGACY_NS" delete $LEGACY_CSVS; fi
```

Confirm zero legacy controller pods remain:

```bash
oc --context "$KUBE_CONTEXT" -n "$LEGACY_NS" get pods -l "app.kubernetes.io/name=ack-${SVC}-controller" --no-headers
```

**Success:** empty output (zero legacy pods).

### Step 5 — Wait for automatic activation of `ack-${SVC}-managed`

```bash
oc --context "$KUBE_CONTEXT" -n ack-system rollout status "deployment/ack-${SVC}-managed" --timeout=120s
oc --context "$KUBE_CONTEXT" get acksvc "$SVC"
```

**Success:** Deployment rolls out `1/1` and `acksvc` reports `READY=True`, `REASON=Active`.
**On failure:** inspect `oc --context "$KUBE_CONTEXT" -n ack-system logs "deployment/ack-${SVC}-managed" --tail=50`; if unrecoverable, execute the Rollback steps in `docs/MIGRATION.md`.

### Step 6 — Remove orphaned legacy ConfigMap and tighten IAM trust policy

```bash
oc --context "$KUBE_CONTEXT" -n "$LEGACY_NS" delete configmap "ack-${SVC}-user-config" --ignore-not-found
jq -n \
  --arg acct "$AWS_ACCOUNT_ID" \
  --arg oidc "$OIDC_PROVIDER" \
  --arg newSub "system:serviceaccount:ack-system:ack-${SVC}-managed" \
  '{Version:"2012-10-17",Statement:[{Effect:"Allow",Principal:{Federated:("arn:aws:iam::"+$acct+":oidc-provider/"+$oidc)},Action:"sts:AssumeRoleWithWebIdentity",Condition:{StringEquals:{($oidc+":sub"):$newSub}}}]}' \
  > "/tmp/ack-migrate-${SVC}/trust-final.json"
aws --profile "$AWS_PROFILE" iam update-assume-role-policy --role-name "$IAM_ROLE_NAME" --policy-document "file:///tmp/ack-migrate-${SVC}/trust-final.json"
```

**Success:** legacy ConfigMap removed and IAM trust policy lists only `system:serviceaccount:ack-system:ack-${SVC}-managed`.

## Verification

```bash
oc --context "$KUBE_CONTEXT" get acksvc "$SVC"
oc --context "$KUBE_CONTEXT" -n ack-system get deploy,pods -l "ack.cuppett.dev/service=${SVC}"
oc --context "$KUBE_CONTEXT" get clusterrole "ack-${SVC}-editor" "ack-${SVC}-viewer"
oc --context "$KUBE_CONTEXT" -n ack-system logs "deployment/ack-${SVC}-managed" --tail=20
```

Confirm all existing application CRs in the service's API group still report `ACK.ResourceSynced=True` and unchanged AWS resource identifiers.

## Failure Taxonomy

- **STS `AccessDenied` during the first 10 seconds:** AWS IAM trust-policy eventual consistency; allow pod backoff to retry once before escalating.
- **Flag parse error on startup:** upstream controller added a new flag; stop, roll back to standalone per `docs/MIGRATION.md`, and file an issue against `internal/render/render.go`.
- **Stuck `Blocked` after Step 4:** check `oc --context "$KUBE_CONTEXT" get acksvc "$SVC" -o jsonpath='{.status.blockingReason}{"\n"}'` for a leftover `InstallPlan`, non-copied `CSV`, or `Deployment` in another namespace.

## Blast Radius

- Touches only the named service (`$SVC`), its single IAM role trust policy, and its standalone `Subscription`/`CSV`/`ConfigMap`.
- Never deletes CRDs, application CRs, finalizers, or AWS infrastructure.
- Rollback restores `/tmp/ack-migrate-${SVC}/trust-dual.json`, scales `ACKServiceController/${SVC}` to `mode: Staged` (`0/0` pods verified), and reapplies `/tmp/ack-migrate-${SVC}/configmap.yaml` and `subscription.yaml`.
