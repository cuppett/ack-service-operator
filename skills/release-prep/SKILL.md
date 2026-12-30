---
name: release-prep
description: "Use when preparing, auditing, or cutting an ack-service-operator release."
metadata:
  version: 1.0.0
  tags: [release, ack, olm, catalog, changelog]
---

# Release Preparation & Publishing SOP

Collect operator changes and upstream ACK service increments since the previous tag, audit bumped upstream ACK controllers for breaking flags or migration requirements, generate and verify release notes, cut a signed semver tag, and verify the published GHCR catalog and SLSA attestations.

## Inputs

Supply all binding values via environment variables before running:

- `RELEASE_TAG` — target semver tag with leading `v` (e.g. `v0.1.9`).
- `REPO_SLUG` — GitHub `owner/repo` slug (e.g. `cuppett/ack-service-operator`).
- `PREV_TAG` *(optional)* — override auto-detected previous semver tag.

## Preconditions

1. Clean `main` checkout synced with `origin/main`:
   ```bash
   git status --short
   git fetch --tags origin
   ```
   **Expect:** empty `git status --short`. Stop if dirty or behind `origin/main`.
2. Required local tools present (`go`, `python3`, `yq`, `jq`, `gh`, `skopeo`, `git` signing configured):
   ```bash
   command -v go python3 yq jq gh skopeo
   ```
   **Expect:** all six paths printed, exit 0.

## Procedure

### Step 1 — Run local verification gates

```bash
make manifests generate vet test lint-api
```

**Success:** exit 0 and `kube-api-linter` prints `0 issues.`.
**On failure:** stop and resolve the failing test or lint issue before continuing.

### Step 2 — Generate draft release notes and inspect service deltas

```bash
python3 hack/generate-release-notes.py \
  --tag "$RELEASE_TAG" \
  ${PREV_TAG:+--prev-tag "$PREV_TAG"} \
  --repo "$REPO_SLUG" \
  --out dist/release-notes-preview.md
cat dist/release-notes-preview.md
```

**Success:** preview file written listing Operator Changes, Added/Removed Services, and Version Increments.
**On failure:** stop and inspect `internal/lockfile/lockfile.yaml` or git tags.

### Step 3 — Audit upstream release notes for every bumped or added ACK service

For each service row listed under **Version Increments** or **Added Services** in `dist/release-notes-preview.md`, inspect the upstream release notes via GitHub:

```bash
gh release view "v<NEW_VERSION>" -R "aws-controllers-k8s/<SERVICE>-controller" --json tagName,body --jq '.body'
```

Look specifically for:
- New required CLI flags or `ConfigMap` environment variables (must already be wired in `internal/render/render.go` and `supportedControllerEnvVars` in `cmd/lockfile-sync/main.go`).
- Breaking CRD schema changes, dropped fields, or newly required AWS IAM permissions.
- Behavior changes requiring administrator action.

If any service has operator-visible migration instructions, create `docs/release-notes/${RELEASE_TAG}.md` summarizing them per service, commit it to `main`, and re-run Step 2 to confirm it renders under **Upgrade & Per-Service Migration Notes**.

### Step 4 — Cut and push the signed release tag

```bash
git tag -s "$RELEASE_TAG" -m "ACK Service Operator $RELEASE_TAG"
git push origin "$RELEASE_TAG"
```

**Success:** tag pushed cleanly and `.github/workflows/release.yml` starts on GitHub Actions.
**On failure:** do not force-push over an already-published tag unless the previous workflow failed before publishing GHCR images.

### Step 5 — Monitor the release workflow to completion

```bash
RUN_ID=$(gh run list -R "$REPO_SLUG" --workflow release.yml -L 5 --json databaseId,headBranch -q ".[] | select(.headBranch==\"$RELEASE_TAG\") | .databaseId" | head -n 1)
gh run watch "$RUN_ID" -R "$REPO_SLUG" --exit-status
```

**Success:** both `verify` and `release` jobs finish `completed/success`.
**On failure:** inspect failed logs (`gh run view "$RUN_ID" -R "$REPO_SLUG" --log-failed`) and fix before re-tagging.

## Verification

Confirm public anonymous pull, multi-arch platforms, SLSA provenance, and GitHub Release assets:

```bash
REPO_LOWER=$(printf '%s' "$REPO_SLUG" | tr '[:upper:]' '[:lower:]')
skopeo inspect --no-creds --raw "docker://ghcr.io/${REPO_LOWER}:${RELEASE_TAG}" | jq -r '.manifests[].platform | "\(.os)/\(.architecture)"'
skopeo inspect --no-creds --raw "docker://ghcr.io/${REPO_LOWER}-catalog:${RELEASE_TAG}" | jq -r '.manifests[].platform | "\(.os)/\(.architecture)"'
gh release view "$RELEASE_TAG" -R "$REPO_SLUG" --json tagName,assets --jq '{tagName, assets: [.assets[].name]}'
```

**Expect:**
- Both manager and catalog list `linux/amd64` and `linux/arm64`.
- GitHub Release lists `ack-service-operator-install.yaml`, `catalog-index.yaml`, and `lockfile.yaml`.

## Failure Taxonomy

- **Container-arg drift (`lockfile-sync` failure):** product gap — wire the new env var/flag into `internal/render/render.go` and `cmd/lockfile-sync/main.go`, add a unit test, and document it in `docs/release-notes/${RELEASE_TAG}.md`.
- **RBAC test failure (`TestManagerRBACCoversAllServicesWithoutEscalation`):** upstream service added a new rule — run `go run ./cmd/lockfile-sync --from-lockfile && make manifests`; escalate if upstream introduced a wildcard, `bind`/`escalate`, or new namespace-scoped resource outside `leases`/`events`.
- **Registry/network flake in CI:** re-run the failed workflow (`gh run rerun --failed`).

## Blast Radius

- Tagging publishes immutable images to `ghcr.io/<owner>/<repo>*` and updates `:latest` on the FBC catalog image.
- Subscribed clusters with `installPlanApproval: Manual` see the new version as a pending `InstallPlan` and do not auto-upgrade without approval.
- Never delete an already-consumed release tag from the FBC catalog graph; cut a forward patch tag (`vX.Y.(Z+1)`) instead.
