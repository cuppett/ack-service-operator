# ADR-0009: Credential-free manager and pluggable child IAM authentication

- **Status:** Accepted
- **Date:** 2026-12-30

## Context

Cluster environments running ACK span ROSA/OpenShift on AWS, EKS, vanilla Kubernetes/KIND, multi-cloud clusters (GCP/Azure with SPIRE or external OIDC), private enterprise PKI networks (AWS IAM Roles Anywhere), and disconnected labs. Relying solely on an external Pod Identity mutating webhook breaks vanilla Kubernetes/KIND, while minting AWS credentials inside the umbrella manager would violate least privilege and turn the manager into a high-value credential hub.

## Decision

The umbrella manager **never holds, mints, or reads AWS credentials or `Secret`s**. Each child controller authenticates independently via the standard AWS SDK chain configured by a strict discriminated union `spec.iam.authType`:

- **`WebIdentity` (default):** Directly projects a Kubernetes `ServiceAccountToken` volume (`audience: sts.amazonaws.com`, `expirationSeconds: 3600`) and sets `AWS_ROLE_ARN`, `AWS_WEB_IDENTITY_TOKEN_FILE`, and `AWS_STS_REGIONAL_ENDPOINTS=regional` on the child Pod, removing dependence on any external Pod Identity webhook while retaining `eks.amazonaws.com/role-arn` on the `ServiceAccount` for auditability.
- **`SPIFFE`:** Mounts a read-only SPIFFE CSI volume (`csi.spiffe.io`) delivering a rotated JWT-SVID for SPIRE OIDC → AWS STS federation.
- **`RolesAnywhere`:** Mounts a SPIFFE CSI X.509-SVID socket and adds a hardened non-root loopback sidecar (`aws_signing_helper serve` on `127.0.0.1`) wired to `AWS_CONTAINER_CREDENTIALS_FULL_URI`.
- **`StaticSecret`:** Mounts a pre-existing `Secret` in `ack-system` directly into the child Pod (`AWS_SHARED_CREDENTIALS_FILE`, mode `0400`) without granting the manager `Secret` RBAC.
- **Multi-account & multi-region:** Handled natively via upstream ACK CARM (`spec.workload.carm: Enabled` + `IAMRoleSelector`), keeping one Deployment per service.

## Consequences

- **Positive:** Identical WebIdentity behavior across KIND, vanilla Kubernetes, EKS, GKE, AKS, and OpenShift, plus zero-static-key cross-cloud/on-prem paths and an explicit legacy escape hatch — all without giving the manager any AWS or `Secret` access.
- **Trade-offs:** Users running `RolesAnywhere` supply their own vetted `signingHelperImage` so the operator remains decoupled from third-party sidecar lifecycles.
