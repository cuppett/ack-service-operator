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

package render

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	ackv1alpha1 "github.com/cuppett/ack-service-operator/api/v1alpha1"
	"github.com/cuppett/ack-service-operator/internal/lockfile"
)

const testRegion = "us-east-2"

func TestForControllerIsolatesIdentitiesAndHardensPods(t *testing.T) {
	lf, err := lockfile.Load()
	if err != nil {
		t.Fatalf("load lockfile: %v", err)
	}

	s3Entry, _ := lf.Lookup("s3")
	sqsEntry, _ := lf.Lookup("sqs")

	s3CR := &ackv1alpha1.ACKServiceController{
		ObjectMeta: metav1.ObjectMeta{Name: "s3"},
		Spec: ackv1alpha1.ACKServiceControllerSpec{
			Service:         "s3",
			Mode:            ackv1alpha1.ActivationModeStaged,
			Region:          testRegion,
			WatchNamespaces: []string{"app-a", "app-b"},
			IAM: ackv1alpha1.IAMConfig{
				RoleARN: "arn:aws:iam::111122223333:role/ack-s3",
			},
		},
	}
	sqsCR := &ackv1alpha1.ACKServiceController{
		ObjectMeta: metav1.ObjectMeta{Name: "sqs"},
		Spec: ackv1alpha1.ACKServiceControllerSpec{
			Service: "sqs",
			Mode:    ackv1alpha1.ActivationModeActive,
			Region:  testRegion,
			IAM: ackv1alpha1.IAMConfig{
				RoleARN:  "arn:aws:iam::111122223333:role/ack-sqs",
				Audience: "sts.amazonaws.com",
			},
		},
	}

	bS3 := ForController(s3CR, s3Entry, "ack-system", 0)
	bSQS := ForController(sqsCR, sqsEntry, "ack-system", 1)

	if bS3.ServiceAccount.Name == bSQS.ServiceAccount.Name {
		t.Fatalf("S3 and SQS must not share a ServiceAccount (%s)", bS3.ServiceAccount.Name)
	}
	if bS3.ServiceAccount.Annotations["eks.amazonaws.com/role-arn"] != "arn:aws:iam::111122223333:role/ack-s3" {
		t.Errorf("unexpected S3 role-arn: %v", bS3.ServiceAccount.Annotations)
	}
	if bS3.ServiceAccount.Annotations["eks.amazonaws.com/audience"] != DefaultAudience {
		t.Errorf("expected default STS audience %q, got %q", DefaultAudience, bS3.ServiceAccount.Annotations["eks.amazonaws.com/audience"])
	}
	if bSQS.ServiceAccount.Annotations["eks.amazonaws.com/role-arn"] != "arn:aws:iam::111122223333:role/ack-sqs" {
		t.Errorf("unexpected SQS role-arn: %v", bSQS.ServiceAccount.Annotations)
	}
	if *bS3.Deployment.Spec.Replicas != 0 {
		t.Errorf("expected S3 staged replicas=0, got %d", *bS3.Deployment.Spec.Replicas)
	}
	if *bSQS.Deployment.Spec.Replicas != 1 {
		t.Errorf("expected SQS active replicas=1, got %d", *bSQS.Deployment.Spec.Replicas)
	}
	if bS3.ConfigMap.Data["ACK_WATCH_NAMESPACE"] != "app-a,app-b" {
		t.Errorf("unexpected watch namespaces: %q", bS3.ConfigMap.Data["ACK_WATCH_NAMESPACE"])
	}
	if bS3.Deployment.Spec.Template.Annotations["openshift.io/required-scc"] != "restricted-v2" {
		t.Errorf("missing restricted-v2 SCC annotation")
	}

	c := bS3.Deployment.Spec.Template.Spec.Containers[0]
	if c.Image != s3Entry.Image {
		t.Errorf("expected digest-pinned image %q, got %q", s3Entry.Image, c.Image)
	}
	foundIMDS := false
	for _, e := range c.Env {
		if e.Name == "AWS_EC2_METADATA_DISABLED" && e.Value == "true" {
			foundIMDS = true
		}
	}
	if !foundIMDS {
		t.Errorf("AWS_EC2_METADATA_DISABLED=true missing from child container env")
	}
}

func TestTenantRolesAcrossAll73Services(t *testing.T) {
	lf, err := lockfile.Load()
	if err != nil {
		t.Fatalf("load lockfile: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "config", "rbac", "role.yaml"))
	if err != nil {
		t.Fatalf("read config/rbac/role.yaml: %v", err)
	}
	var mgrRole rbacv1.ClusterRole
	for doc := range strings.SplitSeq(string(raw), "\n---") {
		doc = strings.TrimSpace(doc)
		if doc == "" {
			continue
		}
		var hdr struct {
			Kind string `json:"kind"`
		}
		if err := yaml.Unmarshal([]byte(doc), &hdr); err != nil {
			t.Fatalf("parse role.yaml header: %v", err)
		}
		if hdr.Kind == "ClusterRole" {
			if err := yaml.Unmarshal([]byte(doc), &mgrRole); err != nil {
				t.Fatalf("parse manager ClusterRole: %v", err)
			}
		}
	}
	if len(mgrRole.Rules) == 0 {
		t.Fatalf("no ClusterRole found in config/rbac/role.yaml")
	}

	type perm struct{ group, resource, verb string }
	granted := make(map[perm]bool)
	for _, r := range mgrRole.Rules {
		for _, g := range r.APIGroups {
			for _, res := range r.Resources {
				for _, v := range r.Verbs {
					granted[perm{g, res, v}] = true
				}
			}
		}
	}

	for _, svc := range lf.SupportedServices() {
		entry, _ := lf.Lookup(svc)
		cr := &ackv1alpha1.ACKServiceController{
			ObjectMeta: metav1.ObjectMeta{Name: svc},
			Spec: ackv1alpha1.ACKServiceControllerSpec{
				Service: svc,
				Mode:    ackv1alpha1.ActivationModeStaged,
				Region:  testRegion,
				IAM:     ackv1alpha1.IAMConfig{RoleARN: "arn:aws:iam::111122223333:role/ack-" + svc},
			},
		}
		b := ForController(cr, entry, "ack-system", 0)
		for _, role := range []*rbacv1.ClusterRole{b.TenantEditorClusterRole, b.TenantViewerClusterRole} {
			for k := range role.Labels {
				if strings.HasPrefix(k, "rbac.authorization.k8s.io/aggregate-to-") {
					t.Errorf("%s must not carry auto-aggregation label %q", role.Name, k)
				}
			}
			hasFieldExport := false
			for _, r := range role.Rules {
				for _, g := range r.APIGroups {
					for _, res := range r.Resources {
						if res == "iamroleselectors" || res == "iamroleselectors/status" {
							t.Errorf("%s must never grant %s", role.Name, res)
						}
						if g == "services.k8s.aws" && res == "fieldexports" {
							hasFieldExport = true
						}
						for _, v := range r.Verbs {
							if v == "*" {
								t.Errorf("%s contains wildcard verb", role.Name)
							}
							if !granted[perm{g, res, v}] {
								t.Errorf("%s requires (%q, %q, %q) not held by manager-role (would fail without escalate)",
									role.Name, g, res, v)
							}
						}
					}
				}
			}
			if !hasFieldExport {
				t.Errorf("%s missing services.k8s.aws/fieldexports rule", role.Name)
			}
		}
	}
}
