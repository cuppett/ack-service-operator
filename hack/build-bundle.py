#!/usr/bin/env python3
"""Generate an SDK-free registry+v1 OLM bundle compatible with classic OLM and OLM v1.

Usage:
  python3 hack/build-bundle.py VERSION MANAGER_IMAGE@sha256:... [OUT_DIR]

Reads:
  - config/crd/bases/ack.cuppett.dev_ackservicecontrollers.yaml
  - config/rbac/role.yaml
  - internal/lockfile/lockfile.yaml (populates spec.relatedImages)
"""
import json
import pathlib
import re
import shutil
import subprocess
import sys

ROOT = pathlib.Path(__file__).resolve().parent.parent


def yq_json(path: pathlib.Path):
    out = subprocess.check_output(["yq", "-o=json", ".", str(path)], text=True)
    return json.loads(out)


def main():
    if len(sys.argv) not in (3, 4, 5):
        sys.exit("usage: build-bundle.py VERSION MANAGER_IMAGE@sha256:... [OUT_DIR] [REPLACES_CSV]")

    version = sys.argv[1].lstrip("v")
    manager_img = sys.argv[2]
    out = pathlib.Path(sys.argv[3]) if len(sys.argv) >= 4 else ROOT / "dist" / "bundle"
    replaces = sys.argv[4] if len(sys.argv) == 5 else ""

    if not re.fullmatch(r"[0-9]+\.[0-9]+\.[0-9]+(-[A-Za-z0-9.]+)?", version):
        sys.exit(f"invalid semver version: {version}")
    if "@sha256:" not in manager_img:
        sys.exit(f"manager image must be digest-pinned: {manager_img}")

    crd_path = ROOT / "config" / "crd" / "bases" / "ack.cuppett.dev_ackservicecontrollers.yaml"
    rbac_path = ROOT / "config" / "rbac" / "role.yaml"
    lock_path = ROOT / "internal" / "lockfile" / "lockfile.yaml"
    for p in (crd_path, rbac_path, lock_path):
        if not p.exists():
            sys.exit(f"missing required input {p}; run `make manifests` first")

    rbac = yq_json(rbac_path)
    lock = yq_json(lock_path)

    if out.exists():
        shutil.rmtree(out)
    (out / "manifests").mkdir(parents=True)
    (out / "metadata").mkdir(parents=True)

    shutil.copy2(crd_path, out / "manifests" / crd_path.name)
    for role_file in (
        "ack_service_provider_clusterrole.yaml",
        "ack_service_viewer_clusterrole.yaml",
    ):
        role_src = ROOT / "config" / "rbac" / role_file
        if role_src.exists():
            shutil.copy2(role_src, out / "manifests" / role_file)

    pkg = "ack-service-operator"
    csv_name = f"{pkg}.v{version}"
    sa_name = "ack-service-operator-controller-manager"

    related_images = [{"name": "manager", "image": manager_img}]
    for svc in sorted(lock["services"]):
        related_images.append({"name": f"ack-{svc}-controller", "image": lock["services"][svc]["image"]})

    labels = {
        "control-plane": "controller-manager",
        "app.kubernetes.io/name": pkg,
    }
    csv = {
        "apiVersion": "operators.coreos.com/v1alpha1",
        "kind": "ClusterServiceVersion",
        "metadata": {
            "name": csv_name,
            "annotations": {
                "capabilities": "Basic Install",
                "categories": "Cloud Provider",
                "containerImage": manager_img,
                "operatorframework.io/suggested-namespace": "ack-system",
            },
        },
        "spec": {
            "version": version,
            "displayName": "ACK Service Operator",
            "description": "Manages independent upstream AWS Controllers for Kubernetes (ACK) service controllers with per-service STS IAM roles and SSA CRD lifecycle management.",
            "maturity": "alpha",
            "provider": {"name": "Community"},
            "installModes": [
                {"type": "OwnNamespace", "supported": False},
                {"type": "SingleNamespace", "supported": False},
                {"type": "MultiNamespace", "supported": False},
                {"type": "AllNamespaces", "supported": True},
            ],
            "install": {
                "strategy": "deployment",
                "spec": {
                    "clusterPermissions": [
                        {
                            "serviceAccountName": sa_name,
                            "rules": rbac["rules"],
                        }
                    ],
                    "deployments": [
                        {
                            "name": sa_name,
                            "spec": {
                                "replicas": 1,
                                "selector": {"matchLabels": labels},
                                "template": {
                                    "metadata": {
                                        "labels": labels,
                                        "annotations": {
                                            "openshift.io/required-scc": "restricted-v2",
                                        },
                                    },
                                    "spec": {
                                        "serviceAccountName": sa_name,
                                        "securityContext": {
                                            "runAsNonRoot": True,
                                            "seccompProfile": {"type": "RuntimeDefault"},
                                        },
                                        "containers": [
                                            {
                                                "name": "manager",
                                                "image": manager_img,
                                                "command": ["/manager"],
                                                "args": [
                                                    "--leader-elect",
                                                    "--health-probe-bind-address=:8081",
                                                ],
                                                "env": [
                                                    {
                                                        "name": "OPERATOR_NAMESPACE",
                                                        "valueFrom": {
                                                            "fieldRef": {"fieldPath": "metadata.namespace"}
                                                        },
                                                    }
                                                ],
                                                "ports": [
                                                    {"name": "health", "containerPort": 8081, "protocol": "TCP"},
                                                ],
                                                "livenessProbe": {
                                                    "httpGet": {"path": "/healthz", "port": 8081},
                                                    "initialDelaySeconds": 15,
                                                    "periodSeconds": 20,
                                                },
                                                "readinessProbe": {
                                                    "httpGet": {"path": "/readyz", "port": 8081},
                                                    "initialDelaySeconds": 5,
                                                    "periodSeconds": 10,
                                                },
                                                "resources": {
                                                    "requests": {"cpu": "50m", "memory": "128Mi"},
                                                    "limits": {"cpu": "500m", "memory": "256Mi"},
                                                },
                                                "securityContext": {
                                                    "allowPrivilegeEscalation": False,
                                                    "readOnlyRootFilesystem": True,
                                                    "capabilities": {"drop": ["ALL"]},
                                                },
                                            }
                                        ],
                                    },
                                },
                            },
                        }
                    ],
                },
            },
            "customresourcedefinitions": {
                "owned": [
                    {
                        "name": "ackservicecontrollers.ack.cuppett.dev",
                        "version": "v1alpha1",
                        "kind": "ACKServiceController",
                        "displayName": "ACK Service Controller",
                        "description": "Registers and manages an independent upstream ACK service controller.",
                    }
                ]
            },
            "relatedImages": related_images,
        },
    }
    if replaces:
        csv["spec"]["replaces"] = replaces

    (out / "manifests" / f"{pkg}.clusterserviceversion.yaml").write_text(json.dumps(csv, indent=2) + "\n")

    annotations = {
        "operators.operatorframework.io.bundle.mediatype.v1": "registry+v1",
        "operators.operatorframework.io.bundle.manifests.v1": "manifests/",
        "operators.operatorframework.io.bundle.metadata.v1": "metadata/",
        "operators.operatorframework.io.bundle.package.v1": pkg,
        "operators.operatorframework.io.bundle.channels.v1": "alpha",
        "operators.operatorframework.io.bundle.channel.default.v1": "alpha",
    }
    (out / "metadata" / "annotations.yaml").write_text(json.dumps({"annotations": annotations}, indent=2) + "\n")

    containerfile = "FROM scratch\n" + "".join(
        f'LABEL {k}="{v}"\n' for k, v in annotations.items()
    ) + "COPY manifests /manifests\nCOPY metadata /metadata\n"
    (out / "Containerfile").write_text(containerfile)
    print(f"Generated OLM bundle {csv_name} at {out} ({len(related_images)} relatedImages)")


if __name__ == "__main__":
    main()
