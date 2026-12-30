---
name: install-operator
description: "Use when installing ack-service-operator and registering a cluster service controller."
metadata:
  version: 1.0.0
  tags: [ack, openshift, olm, install, iam, sts]
---

# Install & Register `ack-service-operator` SOP

Install `ack-service-operator` in enforced two-namespace `OwnNamespace` mode (`ack-service-operator-system` + `ack-system`) from the GHCR File-Based Catalog and register one AWS service controller with a dedicated STS IAM role.

## Inputs

Bind all values via environment variables before running:

- `KUBE_CONTEXT` — target OpenShift/Kubernetes kubeconfig context name.
- `RELEASE_TAG` — target release tag from `cuppett/ack-service-operator` (e.g. `v0.1.8`).
- `SVC` — ACK short service name to enable (e.g. `s3`, `sqs`, `rds`).
- `AWS_REGION` — AWS region for the service controller (e.g. `us-east-2`).
- `IAM_ROLE_ARN` — pre-provisioned AWS IAM role ARN whose OIDC trust policy allows `system:serviceaccount:ack-system:ack-${SVC}-managed` with audience `sts.amazonaws.com`.
- `REPLICAS` *(optional, default `1`)* — `1` (single) or `2` (HA active/standby with leader election, zone spread, and PDB).
- `WATCH_NAMESPACES_JSON` *(optional, default `[]`)* — JSON array of namespaces to watch (`[]` watches all namespaces).

## Preconditions

1. Confirm cluster connectivity and `cluster-admin` privileges:
   ```bash
   oc --context "$KUBE_CONTEXT" auth can-i '*' '*' --all-namespaces
   ```
   **Expect:** `yes`.
2. Confirm no standalone `ack-${SVC}-controller` exists on the cluster (if one exists, stop and use `skills/migrate-service/SKILL.md` instead):
   ```bash
   oc --context "$KUBE_CONTEXT" get subscription -A -o name | grep "ack-${SVC}-controller" || echo "CLEAR"
   ```
   **Expect:** `CLEAR`.

## Procedure

### Step 1 — Apply the release install manifest and egress NetworkPolicy

```bash
oc --context "$KUBE_CONTEXT" apply -f "https://github.com/cuppett/ack-service-operator/releases/download/${RELEASE_TAG}/ack-service-operator-install.yaml"
oc --context "$KUBE_CONTEXT" apply -f "https://raw.githubusercontent.com/cuppett/ack-service-operator/${RELEASE_TAG}/config/network-policy/manager-egress-policy.yaml"
```

**Success:** `CatalogSource`, `ack-service-operator-system` `OperatorGroup` + `Subscription`, `ack-system` `Role`/`RoleBinding`, and `NetworkPolicy` applied.

### Step 2 — Wait for and approve the Manual `InstallPlan`

```bash
for i in $(seq 1 30); do
  IP=$(oc --context "$KUBE_CONTEXT" -n ack-service-operator-system get installplan -o jsonpath='{.items[?(@.spec.approved==false)].metadata.name}' | awk '{print $1}')
  if [ -n "$IP" ]; then
    oc --context "$KUBE_CONTEXT" -n ack-service-operator-system patch installplan "$IP" --type=merge -p '{"spec":{"approved":true}}'
    break
  fi
  sleep 5
done
oc --context "$KUBE_CONTEXT" -n ack-service-operator-system rollout status deploy/ack-service-operator-controller-manager --timeout=180s
```

**Success:** `CSV` reaches `Succeeded` and manager Deployment is `1/1`.
**On failure:** inspect `oc --context "$KUBE_CONTEXT" -n ack-service-operator-system get csv,installplan,pods` and manager logs.

### Step 3 — Register the `ACKServiceController`

```bash
REPLICAS="${REPLICAS:-1}"
WATCH_NAMESPACES_JSON="${WATCH_NAMESPACES_JSON:-[]}"
LEADER_ELECTION="Disabled"
if [ "$REPLICAS" -gt 1 ]; then LEADER_ELECTION="Enabled"; fi

jq -n \
  --arg svc "$SVC" \
  --arg region "$AWS_REGION" \
  --arg roleArn "$IAM_ROLE_ARN" \
  --argjson replicas "$REPLICAS" \
  --arg le "$LEADER_ELECTION" \
  --argjson watch "$WATCH_NAMESPACES_JSON" \
  '{apiVersion:"ack.cuppett.dev/v1alpha1",kind:"ACKServiceController",metadata:{name:$svc},spec:({service:$svc,mode:"Active",region:$region,iam:{roleARN:$roleArn,audience:"sts.amazonaws.com"},crdManagement:{mode:"Apply"},workload:{replicas:$replicas,leaderElection:$le,logLevel:"info",carm:"Disabled"}} + (if ($watch | length) > 0 then {watchNamespaces:$watch} else {} end))}' \
  | oc --context "$KUBE_CONTEXT" apply -f -
```

**Success:** `ACKServiceController/${SVC}` created and accepted by CRD CEL validation.

### Step 4 — Wait for the managed service controller rollout

```bash
oc --context "$KUBE_CONTEXT" -n ack-system rollout status "deployment/ack-${SVC}-managed" --timeout=180s
oc --context "$KUBE_CONTEXT" get acksvc "$SVC"
```

**Success:** Deployment reaches desired ready replicas and `acksvc` reports `READY=True`, `REASON=Active`.

## Verification

```bash
oc --context "$KUBE_CONTEXT" get acksvc "$SVC"
oc --context "$KUBE_CONTEXT" -n ack-system get deploy,pods,pdb -l "ack.cuppett.dev/service=${SVC}"
oc --context "$KUBE_CONTEXT" get clusterrole "ack-${SVC}-editor" "ack-${SVC}-viewer"
oc --context "$KUBE_CONTEXT" -n ack-system logs "deployment/ack-${SVC}-managed" --tail=20
```

**Expect:**
- Manager running in `ack-service-operator-system`, service controller running in `ack-system` with zero `AccessDenied` or flag errors.
- If `REPLICAS > 1`, `PodDisruptionBudget/ack-${SVC}-managed` exists with `MIN AVAILABLE=1` and pods spread across zones/hosts.
- Tenant roles `ack-${SVC}-editor` and `ack-${SVC}-viewer` exist.

## Failure Taxonomy

- **`CatalogSource` stuck `TRANSIENT_FAILURE`:** confirm cluster egress to `ghcr.io` and check catalog pod logs in `openshift-marketplace`.
- **Controller pod crashes with STS `AccessDenied`:** verify `$IAM_ROLE_ARN` OIDC trust policy allows `system:serviceaccount:ack-system:ack-${SVC}-managed` and audience `sts.amazonaws.com`.
- **`ACKServiceController` stuck `Blocked`:** a standalone `ack-${SVC}-controller` already exists — use `skills/migrate-service/SKILL.md`.
- **Manager readyz fails (`500`):** verify `OPERATOR_NAMESPACE != CONTROLLERS_NAMESPACE` on the manager Deployment.

## Blast Radius

- Installs `CatalogSource/ack-service-operator-catalog` in `openshift-marketplace`, manager in `ack-service-operator-system`, and scoped RBAC + child controller in `ack-system`.
- Applies pinned CRDs for `$SVC` + shared ACK CRDs via Server-Side Apply with zero `ownerReferences` (deleting the `ACKServiceController` removes child pods/RBAC only and never deletes CRDs or AWS resources).
