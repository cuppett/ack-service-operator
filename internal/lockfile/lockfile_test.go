/*
Copyright 2026 Stephen Cuppett.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package lockfile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"sigs.k8s.io/yaml"
)

func TestLoadEmbeddedLockfile(t *testing.T) {
	lf, err := Load()
	if err != nil {
		t.Fatalf("Load() failed: %v", err)
	}
	got := lf.SupportedServices()
	if len(got) < 73 {
		t.Fatalf("expected at least 73 ACK services, got %d", len(got))
	}

	for _, mustHave := range []string{"s3", "sqs", "rds", "eks", "iam", "dynamodb", "ec2"} {
		if _, ok := lf.Lookup(mustHave); !ok {
			t.Errorf("expected service %q in lockfile", mustHave)
		}
	}

	parsedCRDs := make(map[string]bool)
	for _, svc := range got {
		entry, ok := lf.Lookup(svc)
		if !ok {
			t.Fatalf("Lookup(%q) returned false", svc)
		}
		if !strings.Contains(entry.Image, "@sha256:") {
			t.Errorf("service %q image not digest-pinned: %s", svc, entry.Image)
		}
		crds, err := lf.AllCRDsForService(svc)
		if err != nil {
			t.Fatalf("AllCRDsForService(%q): %v", svc, err)
		}
		if len(crds) < 3 {
			t.Errorf("service %q expected shared + service CRDs, got %v", svc, crds)
		}
		for _, fname := range crds {
			if parsedCRDs[fname] {
				continue
			}
			raw, err := ReadCRDBytes(fname)
			if err != nil {
				t.Fatalf("ReadCRDBytes(%q): %v", fname, err)
			}
			var crd apiextensionsv1.CustomResourceDefinition
			if err := yaml.Unmarshal(raw, &crd); err != nil {
				t.Fatalf("unmarshal CRD %q: %v", fname, err)
			}
			if crd.Kind != "CustomResourceDefinition" || crd.Name == "" {
				t.Errorf("invalid CRD manifest %q: kind=%q name=%q", fname, crd.Kind, crd.Name)
			}
			parsedCRDs[fname] = true
		}
	}
}

func TestReadCRDBytesRejectsTraversal(t *testing.T) {
	for _, bad := range []string{"../lockfile.yaml", "/etc/passwd", "sub/file.yaml"} {
		if _, err := ReadCRDBytes(bad); err == nil {
			t.Errorf("expected error for invalid CRD filename %q", bad)
		}
	}
}

func TestManagerRBACCoversAllServicesWithoutEscalation(t *testing.T) {
	lf, err := Load()
	if err != nil {
		t.Fatalf("Load() failed: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "config", "rbac", "role.yaml"))
	if err != nil {
		t.Fatalf("read config/rbac/role.yaml: %v", err)
	}

	var clusterRules, nsRules []rbacv1.PolicyRule
	for _, doc := range strings.Split(string(raw), "\n---") {
		doc = strings.TrimSpace(doc)
		if doc == "" {
			continue
		}
		var header struct {
			Kind string `json:"kind"`
		}
		if err := yaml.Unmarshal([]byte(doc), &header); err != nil {
			t.Fatalf("parse role.yaml doc header: %v", err)
		}
		switch header.Kind {
		case "ClusterRole":
			var cr rbacv1.ClusterRole
			if err := yaml.Unmarshal([]byte(doc), &cr); err != nil {
				t.Fatalf("parse ClusterRole: %v", err)
			}
			clusterRules = append(clusterRules, cr.Rules...)
		case "Role":
			var role rbacv1.Role
			if err := yaml.Unmarshal([]byte(doc), &role); err != nil {
				t.Fatalf("parse Role: %v", err)
			}
			nsRules = append(nsRules, role.Rules...)
		}
	}
	if len(clusterRules) == 0 || len(nsRules) == 0 {
		t.Fatalf("expected both ClusterRole (%d rules) and Role (%d rules) in config/rbac/role.yaml", len(clusterRules), len(nsRules))
	}

	type perm struct{ group, resource, verb string }
	collect := func(scope string, rules []rbacv1.PolicyRule) map[perm]bool {
		granted := make(map[perm]bool)
		for _, r := range rules {
			for _, g := range r.APIGroups {
				if g == "*" {
					t.Fatalf("%s: wildcard apiGroup forbidden in manager-role", scope)
				}
				for _, res := range r.Resources {
					if res == "*" {
						t.Fatalf("%s: wildcard resource forbidden in manager-role (group=%q)", scope, g)
					}
					for _, v := range r.Verbs {
						if v == "*" || v == "bind" || v == "escalate" {
							t.Fatalf("%s: forbidden verb %q in manager-role (group=%q resource=%q)", scope, v, g, res)
						}
						if g == "apiextensions.k8s.io" && res == "customresourcedefinitions" && v == "delete" {
							t.Fatalf("%s: manager-role must never hold delete on customresourcedefinitions", scope)
						}
						granted[perm{g, res, v}] = true
					}
				}
			}
		}
		return granted
	}

	clusterGranted := collect("ClusterRole", clusterRules)
	opNSGranted := collect("OperatorNamespaceRole", nsRules)

	// Operator-namespace Role must ONLY hold leader-election leases and events (no Deployment/SA writes).
	for _, forbidden := range []perm{
		{"apps", "deployments", "create"},
		{"apps", "deployments", "update"},
		{"apps", "deployments", "patch"},
		{"apps", "deployments", "delete"},
		{"", "serviceaccounts", "create"},
		{"", "serviceaccounts", "delete"},
	} {
		if opNSGranted[forbidden] {
			t.Errorf("Operator-namespace Role must NOT grant %+v in ack-service-operator-system", forbidden)
		}
	}

	// Parse controllers-namespace Role (ack-system) and verify it covers all service NamespaceRules.
	ctrlRBACRaw, err := os.ReadFile(filepath.Join("..", "..", "config", "rbac", "controllers_namespace_rbac.yaml"))
	if err != nil {
		t.Fatalf("read config/rbac/controllers_namespace_rbac.yaml: %v", err)
	}
	var ctrlNSRules []rbacv1.PolicyRule
	for _, doc := range strings.Split(string(ctrlRBACRaw), "\n---") {
		doc = strings.TrimSpace(doc)
		if doc == "" {
			continue
		}
		var hdr struct {
			Kind string `json:"kind"`
		}
		if err := yaml.Unmarshal([]byte(doc), &hdr); err != nil {
			t.Fatalf("parse controllers_namespace_rbac.yaml header: %v", err)
		}
		if hdr.Kind == "Role" {
			var role rbacv1.Role
			if err := yaml.Unmarshal([]byte(doc), &role); err != nil {
				t.Fatalf("parse controllers Role: %v", err)
			}
			ctrlNSRules = append(ctrlNSRules, role.Rules...)
		}
	}
	nsGranted := collect("ControllersNamespaceRole", ctrlNSRules)

	// Enforce that cluster-wide ClusterRole NEVER holds write verbs on workload/namespace-scoped resources.
	for _, forbidden := range []perm{
		{"apps", "deployments", "create"},
		{"apps", "deployments", "update"},
		{"apps", "deployments", "patch"},
		{"apps", "deployments", "delete"},
		{"", "serviceaccounts", "create"},
		{"", "serviceaccounts", "update"},
		{"", "serviceaccounts", "patch"},
		{"", "serviceaccounts", "delete"},
		{"rbac.authorization.k8s.io", "roles", "create"},
		{"rbac.authorization.k8s.io", "rolebindings", "create"},
		{"coordination.k8s.io", "leases", "create"},
		{"", "events", "create"},
	} {
		if clusterGranted[forbidden] {
			t.Errorf("ClusterRole/manager-role must NOT grant cluster-wide %+v (keep confined to namespace Role)", forbidden)
		}
	}

	for _, svc := range lf.SupportedServices() {
		entry, _ := lf.Lookup(svc)
		for _, r := range entry.ClusterRules {
			for _, g := range r.APIGroups {
				for _, res := range r.Resources {
					for _, v := range r.Verbs {
						if !clusterGranted[perm{g, res, v}] {
							t.Errorf("service %q ClusterRule (%q, %q, %q) missing from ClusterRole/manager-role", svc, g, res, v)
						}
					}
				}
			}
		}
		for _, r := range entry.NamespaceRules {
			for _, g := range r.APIGroups {
				for _, res := range r.Resources {
					for _, v := range r.Verbs {
						if !nsGranted[perm{g, res, v}] {
							t.Errorf("service %q NamespaceRule (%q, %q, %q) missing from Role/manager-role", svc, g, res, v)
						}
					}
				}
			}
		}
	}
}
