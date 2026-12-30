# Release & Weekly Lockfile Sync Guide

`ack-service-operator` follows a **weekly rolling release cadence with CVE fast-track**, bundling all upstream `ack-*-controller` updates from `redhat-openshift-ecosystem/community-operators-prod` into a single digest-pinned release rather than publishing dozens of individual catalog PRs per week.

## 1. Upstream Sync (`weekly-lockfile-sync.yaml`)

Every **Monday at 14:00 UTC** (or on demand via **Actions → Weekly ACK Lockfile Sync → Run workflow** for a CVE fast-track), GitHub Actions runs `cmd/lockfile-sync`:

1. Dynamically discovers every `operators/ack-*-controller` package in `community-operators-prod` — newly added AWS services are picked up automatically with no hardcoded service list.
2. Resolves every upstream controller image to an immutable multi-arch `@sha256:` digest via `skopeo`.
3. Embeds all service CRDs into `internal/lockfile/crds/`, prunes obsolete CRDs, and regenerates the exact delegated `ClusterRole` union (`internal/controller/zz_generated_lockfile_rbac.go` → `config/rbac/role.yaml`) with zero `bind`, `escalate`, or wildcard permissions.
4. **Container-arg / env drift gate:** Fails fast if any upstream ACK CSV `Deployment` container arg references a `$(VAR)` not rendered by `internal/render/render.go` (preventing runtime crashloops such as upstream adding `LAZY_BIND_RECONCILERS`).
5. **No-op guard:** Skips writing `lockfile.yaml` when zero service versions, image digests, CRDs, or RBAC rules changed, preventing empty churn PRs.
6. Runs `make manifests generate vet test lint-config lint lint-api` and opens/updates the single rolling PR (`bot/weekly-ack-lockfile-sync`) with a version-diff table in the PR body.

### Reviewing a Lockfile Sync PR

- Check the PR diff table for bumped or newly added services.
- If `cmd/lockfile-sync` failed the container-arg drift gate, inspect the upstream controller's Deployment args, wire the new `ConfigMap` key and flag into `internal/render/render.go` + `supportedControllerEnvVars` in `cmd/lockfile-sync/main.go`, and document the change in `docs/release-notes/vX.Y.Z.md`.
- For bumped services that introduce CRD schema changes or breaking upstream behavior, inspect upstream release notes at `https://github.com/aws-controllers-k8s/<service>-controller/releases/tag/v<version>` and add per-service notes under `docs/release-notes/vX.Y.Z.md`.
- Merge the PR to `main` once `Lint`, `Tests`, and `E2E Tests` pass.

## 2. Cutting a Release (`release.yml`)

### Optional: Add Curated Per-Service Migration Notes

If this release includes operator breaking changes or per-service upstream caveats, commit `docs/release-notes/vX.Y.Z.md` before tagging. `hack/generate-release-notes.py` automatically embeds this file into the **Upgrade & Per-Service Migration Notes** section of the GitHub Release.

Preview release notes locally before tagging:

```bash
python3 hack/generate-release-notes.py --tag vX.Y.Z --out /tmp/release-notes.md
cat /tmp/release-notes.md
```

### Tag and Push

```bash
git checkout main && git pull --ff-only origin main
make manifests generate vet test lint-api
git tag -s vX.Y.Z -m "ACK Service Operator vX.Y.Z"
git push origin vX.Y.Z
```

### What `.github/workflows/release.yml` Publishes

1. Runs verification gates (`make manifests generate vet test lint-config lint lint-api`).
2. Builds and pushes multi-arch (`linux/amd64`, `linux/arm64`) manager image from `Dockerfile` (Red Hat Hardened Images `registry.access.redhat.com/hi/go:1.27` → `hi/static:latest`) to `ghcr.io/cuppett/ack-service-operator:vX.Y.Z` & `:latest`.
3. Discovers the existing `alpha` channel head from `ghcr.io/cuppett/ack-service-operator-catalog:latest` to populate `spec.replaces`, builds the `registry+v1` OLM bundle (with AWS ACK SVG icon and 74+ digest-pinned `relatedImages`), and pushes `ghcr.io/cuppett/ack-service-operator-bundle:vX.Y.Z`.
4. Updates and validates (`opm validate`) the multi-arch File-Based Catalog and pushes `ghcr.io/cuppett/ack-service-operator-catalog:vX.Y.Z` & `:latest`.
5. Attaches **SLSA build provenance attestations** (`actions/attest-build-provenance`) to all three GHCR images.
6. Publishes the GitHub Release with structured notes (`hack/generate-release-notes.py`) and attaches:
   - `ack-service-operator-install.yaml` (self-contained `OwnNamespace` install manifest)
   - `catalog-index.yaml` (validated FBC index snapshot)
   - `lockfile.yaml` (exact pinned ACK service inventory)

## 3. Verifying a Published Release

```bash
# Confirm public anonymous pull + multi-arch manifest lists
skopeo inspect --no-creds --raw docker://ghcr.io/cuppett/ack-service-operator:vX.Y.Z | jq -r '.manifests[].platform | "\(.os)/\(.architecture)"'
skopeo inspect --no-creds --raw docker://ghcr.io/cuppett/ack-service-operator-catalog:vX.Y.Z | jq -r '.manifests[].platform | "\(.os)/\(.architecture)"'

# Verify SLSA provenance attestation
gh attestation verify oci://ghcr.io/cuppett/ack-service-operator:vX.Y.Z --owner cuppett
```

Clusters subscribed to `ghcr.io/cuppett/ack-service-operator-catalog:latest` with `updateStrategy.registryPoll` detect the new bundle automatically and surface a Manual `InstallPlan` for approval.
