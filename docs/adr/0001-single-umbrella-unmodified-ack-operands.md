# ADR-0001: Single umbrella operator with unmodified upstream ACK operands

- **Status:** Accepted
- **Date:** 2026-12-28

## Context

The OpenShift community catalog ships 73 independent `ack-*-controller` OLM packages, generating roughly 36 catalog PRs per week (~1,800+/year) and forcing cluster administrators to manage dozens of separate Subscriptions, OperatorGroups, ConfigMaps, and upgrade approvals. By contrast, Azure Service Operator ships a single umbrella catalog entry with per-service activation.

Forking or merging the 73 upstream AWS Controllers for Kubernetes (ACK) Go controllers into a single monolithic binary would break per-service AWS IAM blast-radius isolation, create a massive maintenance burden, and diverge from upstream ACK APIs (`*.services.k8s.aws`).

## Decision

`ack-service-operator` replaces only the **OpenShift/Kubernetes packaging and lifecycle distribution layer** — never the upstream ACK controllers themselves:

- One OLM package (`ack-service-operator`, `registry+v1` bundle + File-Based Catalog) embeds the pinned inventory of all community ACK service controllers.
- Administrators opt into individual AWS services via cluster-scoped `ACKServiceController` (`acksvc`) registrations; disabled services consume zero pods and install zero CRDs.
- Each enabled service runs its **unmodified upstream ACK container image** in a dedicated `Deployment` (`ack-<service>-managed`) under its own `ServiceAccount`, `ConfigMap`, and RBAC bindings.
- Applications continue to use standard `*.services.k8s.aws` Custom Resources with zero YAML changes.

## Consequences

- **Positive:** Preserves full upstream ACK API parity, per-service IAM isolation, and zero-recreation migration from standalone `ack-*-controller` installations.
- **Trade-offs:** Enabling N services runs N small controller Deployments (identical to N standalone operators, with zero idle cost for unused services).
