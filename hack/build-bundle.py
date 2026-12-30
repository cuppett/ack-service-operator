#!/usr/bin/env python3
"""Generate an SDK-free registry+v1 OLM bundle compatible with classic OLM and OLM v1.

Usage:
  python3 hack/build-bundle.py VERSION MANAGER_IMAGE@sha256:... [OUT_DIR] [REPLACES_CSV]

Reads:
  - config/crd/bases/ack.cuppett.dev_ackservicecontrollers.yaml
  - config/rbac/role.yaml
  - config/assets/aws-ack-icon.svg
  - internal/lockfile/lockfile.yaml (populates spec.relatedImages)
"""
import base64
import datetime
import json
import pathlib
import re
import shutil
import subprocess
import sys

ROOT = pathlib.Path(__file__).resolve().parent.parent
REPO_URL = "https://github.com/cuppett/ack-service-operator"


def yq_json_docs(path: pathlib.Path):
    out = subprocess.check_output(["yq", "-o=json", ".", str(path)], text=True)
    dec = json.JSONDecoder()
    docs = []
    idx = 0
    n = len(out)
    while idx < n:
        while idx < n and out[idx].isspace():
            idx += 1
        if idx >= n:
            break
        obj, end = dec.raw_decode(out, idx)
        docs.append(obj)
        idx = end
    return docs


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
    icon_path = ROOT / "config" / "assets" / "aws-ack-icon.svg"
    for p in (crd_path, rbac_path, lock_path, icon_path):
        if not p.exists():
            sys.exit(f"missing required input {p}; run `make manifests` first")

    rbac_docs = yq_json_docs(rbac_path)
    cluster_rules = []
    namespace_rules = []
    for doc in rbac_docs:
        kind = doc.get("kind")
        if kind == "ClusterRole":
            cluster_rules.extend(doc.get("rules") or [])
        elif kind == "Role":
            namespace_rules.extend(doc.get("rules") or [])
    if not cluster_rules or not namespace_rules:
        sys.exit("expected both ClusterRole and Role in config/rbac/role.yaml")
    lock = yq_json_docs(lock_path)[0]
    icon_b64 = base64.b64encode(icon_path.read_bytes()).decode("ascii")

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

    alm_examples = [
        {
            "apiVersion": "ack.cuppett.dev/v1alpha1",
            "kind": "ACKServiceController",
            "metadata": {"name": "s3"},
            "spec": {
                "service": "s3",
                "mode": "Staged",
                "region": "us-east-2",
                "iam": {
                    "roleARN": "arn:aws:iam::111122223333:role/ack-s3-controller",
                    "audience": "sts.amazonaws.com",
                },
                "crdManagement": {"mode": "Apply"},
                "workload": {"logLevel": "info", "carm": "Disabled"},
            },
        }
    ]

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
                "alm-examples": json.dumps(alm_examples),
                "capabilities": "Basic Install",
                "categories": "Cloud Provider",
                "containerImage": manager_img,
                "createdAt": datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
                "description": "Manages independent upstream AWS Controllers for Kubernetes (ACK) service controllers with per-service STS IAM roles.",
                "operatorframework.io/suggested-namespace": "ack-service-operator-system",
                "repository": REPO_URL,
                "support": "Community",
            },
        },
        "spec": {
            "version": version,
            "displayName": "ACK Service Operator",
            "description": "Manages independent upstream AWS Controllers for Kubernetes (ACK) service controllers in ack-system from a hardened manager in ack-service-operator-system.",
            "icon": [
                {
                    "base64data": icon_b64,
                    "mediatype": "image/svg+xml",
                }
            ],
            "keywords": ["aws", "ack", "cloud", "sts", "irsa"],
            "links": [
                {"name": "Repository", "url": REPO_URL},
                {"name": "AWS Controllers for Kubernetes", "url": "https://aws-controllers-k8s.github.io/community/"},
            ],
            "maintainers": [
                {"name": "Stephen Cuppett", "email": "scuppett@redhat.com"},
            ],
            "maturity": "alpha",
            "provider": {"name": "Community", "url": REPO_URL},
            "installModes": [
                {"type": "OwnNamespace", "supported": True},
                {"type": "SingleNamespace", "supported": False},
                {"type": "MultiNamespace", "supported": False},
                {"type": "AllNamespaces", "supported": True},
            ],
            "install": {
                "strategy": "deployment",
                "spec": {
                    "permissions": [
                        {
                            "serviceAccountName": sa_name,
                            "rules": namespace_rules,
                        }
                    ],
                    "clusterPermissions": [
                        {
                            "serviceAccountName": sa_name,
                            "rules": cluster_rules,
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
                                                    },
                                                    {
                                                        "name": "CONTROLLERS_NAMESPACE",
                                                        "value": "ack-system",
                                                    },
                                                ],
                                                "ports": [
                                                    {"name": "health", "containerPort": 8081, "protocol": "TCP"},
                                                ],
                                                "livenessProbe": {
                                                    "httpGet": {"path": "/healthz/live", "port": 8081},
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

    oci_labels = {
        "org.opencontainers.image.source": REPO_URL,
        "org.opencontainers.image.title": f"{pkg}-bundle",
        "org.opencontainers.image.version": f"v{version}",
        "org.opencontainers.image.description": "OLM registry+v1 bundle for ack-service-operator",
    }
    all_labels = {**annotations, **oci_labels}
    containerfile = (
        "FROM scratch\n"
        + "".join(f'LABEL {k}="{v}"\n' for k, v in all_labels.items())
        + "COPY manifests /manifests\nCOPY metadata /metadata\n"
    )
    (out / "Containerfile").write_text(containerfile)
    print(f"Generated OLM bundle {csv_name} at {out} ({len(related_images)} relatedImages)")


if __name__ == "__main__":
    main()
