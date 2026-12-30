#!/usr/bin/env python3
"""Render a self-contained OpenShift/OLM OwnNamespace install manifest for a release.

Usage:
  python3 hack/render-install.py VERSION CATALOG_IMAGE@sha256:... OUT_FILE
"""
import pathlib
import sys

ROOT = pathlib.Path(__file__).resolve().parent.parent


def main():
    if len(sys.argv) != 4:
        sys.exit("usage: render-install.py VERSION CATALOG_IMAGE@sha256:... OUT_FILE")

    version = sys.argv[1].lstrip("v")
    catalog_ref = sys.argv[2]
    out_path = pathlib.Path(sys.argv[3])

    ctrl_rbac = (ROOT / "config" / "rbac" / "controllers_namespace_rbac.yaml").read_text().strip()
    netpol = (ROOT / "config" / "network-policy" / "manager-egress-policy.yaml").read_text().strip()

    manifest = f"""# ACK Service Operator v{version} — OwnNamespace two-namespace install manifest
# Manager namespace:     ack-service-operator-system (OwnNamespace OperatorGroup)
# Controllers namespace: ack-system (scoped Role/RoleBinding only)
apiVersion: v1
kind: Namespace
metadata:
  name: ack-service-operator-system
  labels:
    app.kubernetes.io/part-of: ack-service-operator
---
apiVersion: operators.coreos.com/v1
kind: OperatorGroup
metadata:
  name: ack-service-operator-own
  namespace: ack-service-operator-system
spec:
  targetNamespaces:
    - ack-service-operator-system
---
apiVersion: operators.coreos.com/v1alpha1
kind: CatalogSource
metadata:
  name: ack-service-operator-catalog
  namespace: ack-service-operator-system
  annotations:
    openshift.io/required-scc: restricted-v2
spec:
  displayName: ACK Service Operator
  publisher: Community
  sourceType: grpc
  image: {catalog_ref}
  grpcPodConfig:
    securityContextConfig: restricted
---
apiVersion: operators.coreos.com/v1alpha1
kind: Subscription
metadata:
  name: ack-service-operator
  namespace: ack-service-operator-system
spec:
  channel: alpha
  installPlanApproval: Manual
  name: ack-service-operator
  source: ack-service-operator-catalog
  sourceNamespace: ack-service-operator-system
  startingCSV: ack-service-operator.v{version}
---
{ctrl_rbac}
---
{netpol}
"""
    out_path.parent.mkdir(parents=True, exist_ok=True)
    out_path.write_text(manifest)
    print(f"Wrote release install manifest to {out_path}")


if __name__ == "__main__":
    main()
