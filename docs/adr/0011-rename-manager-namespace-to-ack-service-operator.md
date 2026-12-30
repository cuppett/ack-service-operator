# ADR-0011: Rename default manager namespace to `ack-service-operator`

- **Status:** Accepted
- **Date:** 2026-12-30

## Context

[ADR-0002](0002-enforced-two-namespace-ownnamespace-isolation.md) originally kept Kubebuilder's default scaffold namespace name `ack-service-operator-system` for the umbrella manager while placing managed ACK service controllers in `ack-system`.

Auditing the live Red Hat and community catalogs on OpenShift shows a clear naming divergence between default Kubebuilder scaffolds and Red Hat's OpenShift operator conventions:

- Across `redhat-operators` packages declaring `operatorframework.io/suggested-namespace` (91 packages), **74%** use `openshift-*`, **33%** end in `*-operator`, and only **7.7%** end in `*-system`.
- Across two-namespace layered Red Hat operators, the operator namespace matches the operator package name (`<name>-operator`) and the operand namespace uses the upstream operand default:
  - `cert-manager-operator` → `cert-manager`
  - `external-secrets-operator` → `external-secrets`
  - `external-dns-operator` / `aws-load-balancer-operator`
- Core OpenShift operators follow the same operator/operand pairing with the reserved `openshift-` prefix (`openshift-gitops-operator` → `openshift-gitops`, `openshift-console-operator` → `openshift-console`, `openshift-dns-operator` → `openshift-dns`).

Using `ack-system-operator` was considered and rejected: no Red Hat or community operator appends `-operator` to `-system`, and matching the OLM package name (`ack-service-operator`) directly makes `oc get ns` self-documenting.

## Decision

Rename the default manager namespace from `ack-service-operator-system` to **`ack-service-operator`** across:

- OLM CSV annotation `operatorframework.io/suggested-namespace: ack-service-operator` (`hack/build-bundle.py`)
- Release install manifest (`hack/render-install.py`)
- Scoped child RBAC `RoleBinding` subject (`config/rbac/controllers_namespace_rbac.yaml`)
- Manager egress `NetworkPolicy` (`config/network-policy/manager-egress-policy.yaml`)
- Kustomize default overlay (`config/default/kustomization.yaml`) and generated operator-namespace `Role` (`config/rbac/role.yaml`)
- E2E tests, unit tests, documentation, and portable SOP skills

The managed ACK controllers namespace remains **`ack-system`**, preserving upstream ACK conventions and forming the canonical operator/operand pair **`ack-service-operator` → `ack-system`**. All isolation invariants from [ADR-0002](0002-enforced-two-namespace-ownnamespace-isolation.md) (`OwnNamespace` OperatorGroup, zero workload writes in the manager namespace, zero AWS credentials, API+DNS-only egress, and rejecting `OPERATOR_NAMESPACE == CONTROLLERS_NAMESPACE`) remain unchanged.

## Consequences

- **Positive:** Matches Red Hat OpenShift layered operator naming conventions (`cert-manager-operator` → `cert-manager`, `external-secrets-operator` → `external-secrets`) and maps 1:1 to the OLM package name `ack-service-operator` without claiming the reserved `openshift-*` prefix prematurely.
- **Trade-offs:** Existing pre-catalog dev clusters installed in `ack-service-operator-system` must reinstall the manager Subscription/OperatorGroup into `ack-service-operator` and reapply `controllers_namespace_rbac.yaml` (existing `ACKServiceController` CRs and running child controllers in `ack-system` are unaffected).
