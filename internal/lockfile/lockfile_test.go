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
	var cr rbacv1.ClusterRole
	if err := yaml.Unmarshal(raw, &cr); err != nil {
		t.Fatalf("parse config/rbac/role.yaml: %v", err)
	}

	type perm struct{ group, resource, verb string }
	granted := make(map[perm]bool)
	for _, r := range cr.Rules {
		for _, g := range r.APIGroups {
			if g == "*" {
				t.Fatalf("wildcard apiGroup forbidden in manager-role")
			}
			for _, res := range r.Resources {
				if res == "*" {
					t.Fatalf("wildcard resource forbidden in manager-role (group=%q)", g)
				}
				for _, v := range r.Verbs {
					if v == "*" || v == "bind" || v == "escalate" {
						t.Fatalf("forbidden verb %q in manager-role (group=%q resource=%q)", v, g, res)
					}
					if g == "apiextensions.k8s.io" && res == "customresourcedefinitions" && v == "delete" {
						t.Fatalf("manager-role must never hold delete on customresourcedefinitions")
					}
					granted[perm{g, res, v}] = true
				}
			}
		}
	}

	for _, svc := range lf.SupportedServices() {
		entry, _ := lf.Lookup(svc)
		allRules := append(append([]rbacv1.PolicyRule{}, entry.NamespaceRules...), entry.ClusterRules...)
		for _, r := range allRules {
			for _, g := range r.APIGroups {
				for _, res := range r.Resources {
					for _, v := range r.Verbs {
						if !granted[perm{g, res, v}] {
							t.Errorf("service %q requires (%q, %q, %q) missing from config/rbac/role.yaml; run `go run ./cmd/lockfile-sync --from-lockfile && make manifests`",
								svc, g, res, v)
						}
					}
				}
			}
		}
	}
}
