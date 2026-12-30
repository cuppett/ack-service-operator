#!/usr/bin/env python3
"""Generate structured GitHub Release notes for ack-service-operator.

Collects:
  - Digest-pinned GHCR images (manager, bundle, FBC catalog) and upgrade edge
  - Operator changes from git log between previous tag and HEAD
  - Newly added / removed ACK services between previous tag's lockfile and HEAD
  - Per-service ACK version increments, CRD diffs, and upstream release links
  - Optional curated per-release migration/breaking notes from docs/release-notes/<tag>.md
  - Collapsible full table of all embedded ACK services and versions

Usage:
  python3 hack/generate-release-notes.py \
    --tag v0.1.9 \
    [--prev-tag v0.1.8] \
    [--repo cuppett/ack-service-operator] \
    [--manager-ref ghcr.io/...] \
    [--bundle-ref ghcr.io/...] \
    [--catalog-ref ghcr.io/...] \
    [--replaces ack-service-operator.v0.1.8] \
    [--migration-notes docs/release-notes/v0.1.9.md] \
    --out dist/release-notes.md
"""
import argparse
import json
import pathlib
import subprocess
import sys

ROOT = pathlib.Path(__file__).resolve().parent.parent


def run_git(*args: str, check: bool = True) -> str:
    p = subprocess.run(["git", "-C", str(ROOT), *args], text=True, capture_output=True)
    if check and p.returncode != 0:
        sys.exit(f"git {' '.join(args)} failed: {p.stderr.strip()}")
    return p.stdout.strip()


def yq_json(yaml_text: str) -> dict:
    out = subprocess.check_output(["yq", "-o=json", "."], input=yaml_text, text=True)
    return json.loads(out)


def find_previous_tag(current_tag: str) -> str:
    tags = [t for t in run_git("tag", "--sort=-v:refname", check=False).splitlines() if t.startswith("v")]
    for t in tags:
        if t != current_tag:
            return t
    return ""


def load_lockfile_at_ref(ref: str) -> dict:
    if not ref:
        return {}
    p = subprocess.run(
        ["git", "-C", str(ROOT), "show", f"{ref}:internal/lockfile/lockfile.yaml"],
        text=True,
        capture_output=True,
    )
    if p.returncode != 0:
        return {}
    return yq_json(p.stdout)


def format_crd_diff(old_crds: list[str], new_crds: list[str]) -> str:
    old_set, new_set = set(old_crds), set(new_crds)
    added = sorted(new_set - old_set)
    removed = sorted(old_set - new_set)
    parts = []
    if added:
        parts.append(f"+{len(added)} added")
    if removed:
        parts.append(f"-{len(removed)} removed")
    return ", ".join(parts) if parts else "none"


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--tag", required=True)
    ap.add_argument("--prev-tag", default="")
    ap.add_argument("--repo", default="cuppett/ack-service-operator")
    ap.add_argument("--manager-ref", default="")
    ap.add_argument("--bundle-ref", default="")
    ap.add_argument("--catalog-ref", default="")
    ap.add_argument("--replaces", default="")
    ap.add_argument("--migration-notes", default="")
    ap.add_argument("--out", required=True)
    args = ap.parse_args()

    tag = args.tag if args.tag.startswith("v") else f"v{args.tag}"
    prev_tag = args.prev_tag or find_previous_tag(tag)

    curr_lf = yq_json((ROOT / "internal" / "lockfile" / "lockfile.yaml").read_text())
    prev_lf = load_lockfile_at_ref(prev_tag) if prev_tag else {}

    curr_svcs = curr_lf.get("services") or {}
    prev_svcs = prev_lf.get("services") or {}

    added_svcs = sorted(set(curr_svcs) - set(prev_svcs))
    removed_svcs = sorted(set(prev_svcs) - set(curr_svcs))
    bumped_svcs = []
    for svc in sorted(set(curr_svcs) & set(prev_svcs)):
        old, new = prev_svcs[svc], curr_svcs[svc]
        if old.get("version") != new.get("version") or old.get("image") != new.get("image"):
            crd_diff = format_crd_diff(old.get("crds") or [], new.get("crds") or [])
            bumped_svcs.append((svc, old.get("version", ""), new.get("version", ""), crd_diff))

    # Collect operator commits since prev_tag (excluding automated lockfile-only sync commits).
    if prev_tag:
        raw_log = run_git("log", f"{prev_tag}..HEAD", "--no-merges", "--format=- %s (`%h`)", check=False)
    else:
        raw_log = run_git("log", "-n", "15", "--no-merges", "--format=- %s (`%h`)", check=False)
    op_commits = [
        line for line in raw_log.splitlines()
        if line and not line.startswith("- chore(lockfile):")
    ]

    # Check optional curated per-release migration / breaking notes file.
    notes_path = pathlib.Path(args.migration_notes) if args.migration_notes else (
        ROOT / "docs" / "release-notes" / f"{tag}.md"
    )
    migration_body = notes_path.read_text().strip() if notes_path.exists() else ""

    lines = [f"## ACK Service Operator {tag}", ""]

    if args.manager_ref or args.bundle_ref or args.catalog_ref:
        lines.append("### Digest-Pinned GHCR Images")
        if args.manager_ref:
            lines.append(f"- **Manager (`amd64`/`arm64`, Red Hat Hardened Images `hi/static`):** `{args.manager_ref}`")
        if args.bundle_ref:
            lines.append(f"- **OLM Bundle (`registry+v1`):** `{args.bundle_ref}`")
        if args.catalog_ref:
            lines.append(f"- **File-Based Catalog (`amd64`/`arm64`):** `{args.catalog_ref}`")
        lines.append(f"- **Upgrade edge (`replaces`):** `{args.replaces or 'initial release'}`")
        lines.append("")

    lines.append("### Operator Changes")
    if prev_tag:
        lines.append(f"_Changes since `{prev_tag}`:_")
    if op_commits:
        lines.extend(op_commits)
    else:
        lines.append("- No operator code changes since previous release (lockfile / catalog refresh only).")
    lines.append("")

    lines.append("### Upstream ACK Controller Changes")
    lines.append(
        f"- **Pinned AWS services:** {len(curr_svcs)} "
        f"(source commit `{curr_lf.get('sourceCommit', 'unknown')[:12]}`, updated `{curr_lf.get('updatedAt', 'unknown')}`)"
    )
    lines.append("")

    if added_svcs:
        lines.append("#### Added Services")
        for svc in added_svcs:
            ver = curr_svcs[svc]["version"]
            lines.append(f"- `{svc}` (`v{ver}`) — [upstream release](https://github.com/aws-controllers-k8s/{svc}-controller/releases/tag/v{ver})")
        lines.append("")

    if removed_svcs:
        lines.append("#### Removed Services")
        for svc in removed_svcs:
            lines.append(f"- `{svc}` (previously `v{prev_svcs[svc]['version']}`)")
        lines.append("")

    if bumped_svcs:
        lines.append("#### Version Increments")
        lines.append("| Service | Previous | New | CRD Changes | Upstream Release |")
        lines.append("|---|---|---|---|---|")
        for svc, old_v, new_v, crd_diff in bumped_svcs:
            url = f"https://github.com/aws-controllers-k8s/{svc}-controller/releases/tag/v{new_v}"
            lines.append(f"| `{svc}` | `{old_v}` | `{new_v}` | {crd_diff} | [v{new_v}]({url}) |")
        lines.append("")
    elif prev_tag and not added_svcs and not removed_svcs:
        lines.append("_No upstream ACK controller version changes since previous release._")
        lines.append("")

    lines.append("### Upgrade & Per-Service Migration Notes")
    if migration_body:
        lines.append(migration_body)
    else:
        lines.append(
            "- No breaking operator or per-service controller configuration changes reported for this release. "
            "See [`docs/MIGRATION.md`](https://github.com/"
            f"{args.repo}/blob/{tag}/docs/MIGRATION.md) when migrating from standalone `ack-*-controller` packages."
        )
    lines.append("")

    lines.append(f"<details>\n<summary>All {len(curr_svcs)} pinned ACK service controllers in {tag}</summary>\n")
    lines.append("| Service | Version | CRDs |")
    lines.append("|---|---|---|")
    for svc in sorted(curr_svcs):
        entry = curr_svcs[svc]
        lines.append(f"| `{svc}` | `{entry['version']}` | {len(entry.get('crds') or [])} |")
    lines.append("\n</details>\n")

    lines.append("### Install on OpenShift (OwnNamespace two-namespace split)")
    lines.append("```bash")
    lines.append(f"oc apply -f https://github.com/{args.repo}/releases/download/{tag}/ack-service-operator-install.yaml")
    lines.append("```")
    lines.append("")

    out_path = pathlib.Path(args.out)
    out_path.parent.mkdir(parents=True, exist_ok=True)
    out_path.write_text("\n".join(lines))
    print(f"Wrote release notes for {tag} (prev={prev_tag or 'none'}, bumped={len(bumped_svcs)}, added={len(added_svcs)}) to {out_path}")


if __name__ == "__main__":
    main()
