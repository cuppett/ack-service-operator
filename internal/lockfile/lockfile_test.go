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

const (
	rbacGroupApps  = "apps"
	rbacResDeploy  = "deployments"
	rbacResSA      = "serviceaccounts"
	rbacVerbCreate = "create"
	rbacVerbUpdate = "update"
	rbacVerbPatch  = "patch"
	rbacVerbDelete = "delete"
)

type rbacPerm struct{ group, resource, verb string }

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

func parseRBACDocs(t *testing.T, path string) (clusterRules, nsRules []rbacv1.PolicyRule) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	for doc := range strings.SplitSeq(string(raw), "\n---") {
		doc = strings.TrimSpace(doc)
		if doc == "" {
			continue
		}
		var header struct {
			Kind string `json:"kind"`
		}
		if err := yaml.Unmarshal([]byte(doc), &header); err != nil {
			t.Fatalf("parse %s doc header: %v", path, err)
		}
		switch header.Kind {
		case "ClusterRole":
			var cr rbacv1.ClusterRole
			if err := yaml.Unmarshal([]byte(doc), &cr); err != nil {
				t.Fatalf("parse ClusterRole in %s: %v", path, err)
			}
			clusterRules = append(clusterRules, cr.Rules...)
		case "Role":
			var role rbacv1.Role
			if err := yaml.Unmarshal([]byte(doc), &role); err != nil {
				t.Fatalf("parse Role in %s: %v", path, err)
			}
			nsRules = append(nsRules, role.Rules...)
		}
	}
	return clusterRules, nsRules
}

func collectAndValidatePerms(t *testing.T, scope string, rules []rbacv1.PolicyRule) map[rbacPerm]bool {
	t.Helper()
	granted := make(map[rbacPerm]bool)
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
					if g == "apiextensions.k8s.io" && res == "customresourcedefinitions" && v == rbacVerbDelete {
						t.Fatalf("%s: manager-role must never hold delete on customresourcedefinitions", scope)
					}
					granted[rbacPerm{g, res, v}] = true
				}
			}
		}
	}
	return granted
}

func assertRulesCovered(t *testing.T, svc, kind string, rules []rbacv1.PolicyRule, granted map[rbacPerm]bool) {
	t.Helper()
	for _, r := range rules {
		for _, g := range r.APIGroups {
			for _, res := range r.Resources {
				for _, v := range r.Verbs {
					if !granted[rbacPerm{g, res, v}] {
						t.Errorf("service %q %s (%q, %q, %q) missing from manager RBAC", svc, kind, g, res, v)
					}
				}
			}
		}
	}
}

func TestManagerRBACCoversAllServicesWithoutEscalation(t *testing.T) {
	lf, err := Load()
	if err != nil {
		t.Fatalf("Load() failed: %v", err)
	}

	clusterRules, opNSRules := parseRBACDocs(t, filepath.Join("..", "..", "config", "rbac", "role.yaml"))
	if len(clusterRules) == 0 || len(opNSRules) == 0 {
		t.Fatalf("expected both ClusterRole (%d rules) and Role (%d rules) in config/rbac/role.yaml",
			len(clusterRules), len(opNSRules))
	}

	clusterGranted := collectAndValidatePerms(t, "ClusterRole", clusterRules)
	opNSGranted := collectAndValidatePerms(t, "OperatorNamespaceRole", opNSRules)

	// Operator-namespace Role must ONLY hold leader-election leases and events (no Deployment/SA writes).
	for _, forbidden := range []rbacPerm{
		{rbacGroupApps, rbacResDeploy, rbacVerbCreate},
		{rbacGroupApps, rbacResDeploy, rbacVerbUpdate},
		{rbacGroupApps, rbacResDeploy, rbacVerbPatch},
		{rbacGroupApps, rbacResDeploy, rbacVerbDelete},
		{"", rbacResSA, rbacVerbCreate},
		{"", rbacResSA, rbacVerbDelete},
	} {
		if opNSGranted[forbidden] {
			t.Errorf("Operator-namespace Role must NOT grant %+v in ack-service-operator-system", forbidden)
		}
	}

	// Parse controllers-namespace Role (ack-system) and verify it covers all service NamespaceRules.
	_, ctrlNSRules := parseRBACDocs(t, filepath.Join("..", "..", "config", "rbac", "controllers_namespace_rbac.yaml"))
	nsGranted := collectAndValidatePerms(t, "ControllersNamespaceRole", ctrlNSRules)

	// Enforce that cluster-wide ClusterRole NEVER holds write verbs on workload/namespace-scoped resources.
	for _, forbidden := range []rbacPerm{
		{rbacGroupApps, rbacResDeploy, rbacVerbCreate},
		{rbacGroupApps, rbacResDeploy, rbacVerbUpdate},
		{rbacGroupApps, rbacResDeploy, rbacVerbPatch},
		{rbacGroupApps, rbacResDeploy, rbacVerbDelete},
		{"", rbacResSA, rbacVerbCreate},
		{"", rbacResSA, rbacVerbUpdate},
		{"", rbacResSA, rbacVerbPatch},
		{"", rbacResSA, rbacVerbDelete},
		{"rbac.authorization.k8s.io", "roles", rbacVerbCreate},
		{"rbac.authorization.k8s.io", "rolebindings", rbacVerbCreate},
		{"coordination.k8s.io", "leases", rbacVerbCreate},
		{"", "events", rbacVerbCreate},
	} {
		if clusterGranted[forbidden] {
			t.Errorf("ClusterRole/manager-role must NOT grant cluster-wide %+v (keep confined to namespace Role)", forbidden)
		}
	}

	for _, svc := range lf.SupportedServices() {
		entry, _ := lf.Lookup(svc)
		assertRulesCovered(t, svc, "ClusterRule", entry.ClusterRules, clusterGranted)
		assertRulesCovered(t, svc, "NamespaceRule", entry.NamespaceRules, nsGranted)
	}
}
