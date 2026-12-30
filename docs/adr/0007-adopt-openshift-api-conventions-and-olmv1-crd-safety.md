# ADR-0007: Adopt OpenShift API conventions and OLM v1 CRD upgrade safety

- **Status:** Accepted
- **Date:** 2026-12-30

## Context

Targeting OpenShift (`community-operators-prod` and future `openshift/` org ownership) requires meeting `github.com/openshift/api` review criteria enforced by `kubernetes-sigs/kube-api-linter`. In addition, live testing of `v0.1.9` → `v0.1.10` under upstream **OLM v1** (`operator-controller v1.12.0`) demonstrated that OLM v1's **`crd-upgrade-safety`** validator rejects CRD upgrades that add new `minProperties` constraints or new CEL `XValidation` rules onto an already-published API version.

## Decision

- **Automated OpenShift API lint gate:** `.golangci-kal.yaml` enforces the `openshift/api` `kube-api-linter` ruleset (`make lint-api`, gated in `.github/workflows/lint.yml` and `release.yml`): `Conditions` first in status, no raw booleans (`FeatureState` enums), no `status.phase`, bounded strings/lists/maps, `omitzero` value structs, and webhookless CEL `XValidation`.
- **Strict discriminated unions:** Multi-variant config structs (`IAMConfig`, `TrustedCABundleConfig`) carry explicit `+union` / `+unionDiscriminator` / `+unionMember` markers and mutual-exclusion CEL rules rejecting stray non-active union members.
- **Pre-catalog schema freeze:** All tightening constraints are settled in `v1alpha1` prior to first `community-operators-prod` publication so subsequent OLM v1 upgrades pass `crd-upgrade-safety` without forcing emergency version bumps; `ACKServiceController` promotes to `v1beta1` for catalog launch and `v1` once the permanent org API group is locked.

## Consequences

- **Positive:** Zero admission webhooks or cert-manager dependencies; API passes `kube-api-linter` with `0 issues` and prepares cleanly for OLM v1 `crd-upgrade-safety` enforcement.
- **Trade-offs:** Once a version (`v1beta1`/`v1`) is published to OLM v1 catalogs, any future constraint tightening must ship as a new API version rather than an in-place patch.
