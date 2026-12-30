#!/usr/bin/env python3
"""Validate generated registry+v1 OLM bundle against community-operators-prod requirements.

Usage:
  python3 hack/validate-bundle.py [BUNDLE_DIR]
"""
import json
import pathlib
import sys


def main():
    bundle_dir = pathlib.Path(sys.argv[1]) if len(sys.argv) > 1 else pathlib.Path("dist/bundle")
    csv_path = bundle_dir / "manifests" / "ack-service-operator.clusterserviceversion.yaml"
    ann_path = bundle_dir / "metadata" / "annotations.yaml"
    cf_path = bundle_dir / "Containerfile"

    for p in (csv_path, ann_path, cf_path):
        if not p.exists():
            sys.exit(f"missing bundle artifact: {p}")

    csv = json.loads(csv_path.read_text())
    ann = json.loads(ann_path.read_text())["annotations"]
    cf = cf_path.read_text()

    errors = []

    # Required CSV metadata annotations
    csv_ann = csv["metadata"].get("annotations") or {}
    for key in (
        "alm-examples",
        "capabilities",
        "categories",
        "containerImage",
        "createdAt",
        "description",
        "operatorframework.io/suggested-namespace",
        "repository",
        "support",
    ):
        if not csv_ann.get(key):
            errors.append(f"CSV missing annotation {key}")

    # Required 3-section description ordering for community-operators-prod
    desc = csv["spec"].get("description") or ""
    for heading in ("## About", "## Features and Usage", "## Prerequisites"):
        if heading not in desc:
            errors.append(f"CSV spec.description missing required section {heading!r}")

    # Icon & descriptors
    if not csv["spec"].get("icon"):
        errors.append("CSV missing spec.icon")
    owned = (csv["spec"].get("customresourcedefinitions") or {}).get("owned") or []
    if not owned or not owned[0].get("specDescriptors") or not owned[0].get("statusDescriptors"):
        errors.append("CSV owned CRD missing specDescriptors or statusDescriptors")

    # All relatedImages must be digest-pinned
    related = csv["spec"].get("relatedImages") or []
    if len(related) < 2:
        errors.append("CSV spec.relatedImages unexpectedly small")
    for img in related:
        if "@sha256:" not in img.get("image", ""):
            errors.append(f"relatedImage {img.get('name')} is not digest-pinned: {img.get('image')}")

    # Security invariant: zero bind/escalate/wildcards in CSV permissions
    install_spec = csv["spec"]["install"]["spec"]
    for scope_key in ("permissions", "clusterPermissions"):
        for perm in install_spec.get(scope_key) or []:
            for rule in perm.get("rules") or []:
                for field in ("apiGroups", "resources", "verbs"):
                    vals = rule.get(field) or []
                    if "*" in vals:
                        errors.append(f"CSV {scope_key} contains wildcard in {field}: {rule}")
                for bad_verb in ("bind", "escalate"):
                    if bad_verb in (rule.get("verbs") or []):
                        errors.append(f"CSV {scope_key} contains forbidden verb {bad_verb}: {rule}")

    # Bundle annotations & arch/OS labels
    if not ann.get("com.redhat.openshift.versions"):
        errors.append("metadata/annotations.yaml missing com.redhat.openshift.versions")
    for lbl in (
        'com.redhat.openshift.versions="',
        'operatorframework.io/arch.amd64="supported"',
        'operatorframework.io/arch.arm64="supported"',
        'operatorframework.io/os.linux="supported"',
    ):
        if lbl not in cf:
            errors.append(f"Bundle Containerfile missing required label {lbl}")

    if errors:
        for e in errors:
            print(f"ERROR: {e}", file=sys.stderr)
        sys.exit(1)

    print(f"Bundle validation PASSED ({csv['metadata']['name']}, {len(related)} digest-pinned relatedImages)")


if __name__ == "__main__":
    main()
