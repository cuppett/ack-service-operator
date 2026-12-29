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

package overlap

import (
	"context"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func newScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	if err := appsv1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := corev1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"Subscription", "InstallPlan", "ClusterServiceVersion"} {
		s.AddKnownTypeWithName(
			schema.GroupVersionKind{Group: "operators.coreos.com", Version: "v1alpha1", Kind: kind},
			&unstructured.Unstructured{},
		)
		s.AddKnownTypeWithName(
			schema.GroupVersionKind{Group: "operators.coreos.com", Version: "v1alpha1", Kind: kind + "List"},
			&unstructured.UnstructuredList{},
		)
	}
	return s
}

func makeUnstructured(kind, ns, name string, labels map[string]string, extra map[string]any) *unstructured.Unstructured {
	obj := map[string]any{
		"apiVersion": "operators.coreos.com/v1alpha1",
		"kind":       kind,
		"metadata": map[string]any{
			"name":      name,
			"namespace": ns,
		},
	}
	if labels != nil {
		l := make(map[string]any, len(labels))
		for k, v := range labels {
			l[k] = v
		}
		obj["metadata"].(map[string]any)["labels"] = l
	}
	for k, v := range extra {
		obj[k] = v
	}
	return &unstructured.Unstructured{Object: obj}
}

func TestDetector(t *testing.T) {
	ctx := context.Background()

	cases := []struct {
		name        string
		objs        []client.Object
		wantBlocked bool
		wantSubstr  string
	}{
		{
			name:        "clean cluster allows activation",
			wantBlocked: false,
		},
		{
			name: "legacy Subscription blocks",
			objs: []client.Object{
				makeUnstructured("Subscription", "ack-system", "ack-s3-controller", nil, map[string]any{
					"spec": map[string]any{"name": "ack-s3-controller"},
				}),
			},
			wantBlocked: true,
			wantSubstr:  "legacy Subscription",
		},
		{
			name: "pending InstallPlan blocks",
			objs: []client.Object{
				makeUnstructured("InstallPlan", "ack-system", "install-abc", nil, map[string]any{
					"spec":   map[string]any{"clusterServiceVersionNames": []any{"ack-s3-controller.v1.17.0"}},
					"status": map[string]any{"phase": "RequiresApproval"},
				}),
			},
			wantBlocked: true,
			wantSubstr:  "pending legacy InstallPlan",
		},
		{
			name: "completed InstallPlan does not block",
			objs: []client.Object{
				makeUnstructured("InstallPlan", "ack-system", "install-done", nil, map[string]any{
					"spec":   map[string]any{"clusterServiceVersionNames": []any{"ack-s3-controller.v1.17.0"}},
					"status": map[string]any{"phase": "Complete"},
				}),
			},
			wantBlocked: false,
		},
		{
			name: "original CSV blocks",
			objs: []client.Object{
				makeUnstructured("ClusterServiceVersion", "ack-system", "ack-s3-controller.v1.17.0", nil, nil),
			},
			wantBlocked: true,
			wantSubstr:  "legacy ClusterServiceVersion",
		},
		{
			name: "copied CSV does not block",
			objs: []client.Object{
				makeUnstructured("ClusterServiceVersion", "other-ns", "ack-s3-controller.v1.17.0", map[string]string{
					"olm.copiedFrom": "ack-system",
				}, nil),
			},
			wantBlocked: false,
		},
		{
			name: "legacy Deployment blocks",
			objs: []client.Object{
				&appsv1.Deployment{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "ack-s3-controller",
						Namespace: "ack-system",
					},
				},
			},
			wantBlocked: true,
			wantSubstr:  "legacy Deployment",
		},
		{
			name: "umbrella-managed Deployment does not block",
			objs: []client.Object{
				&appsv1.Deployment{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "ack-s3-managed",
						Namespace: "ack-system",
						Labels: map[string]string{
							ManagedByLabel:           "ack-service-operator",
							"app.kubernetes.io/name": "ack-s3-controller",
						},
					},
				},
			},
			wantBlocked: false,
		},
		{
			name: "legacy Pod blocks",
			objs: []client.Object{
				&corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "ack-s3-controller-xyz",
						Namespace: "ack-system",
						Labels:    map[string]string{"app.kubernetes.io/name": "ack-s3-controller"},
					},
				},
			},
			wantBlocked: true,
			wantSubstr:  "legacy Pod",
		},
		{
			name: "other service Subscription does not block S3",
			objs: []client.Object{
				makeUnstructured("Subscription", "ack-system", "ack-sqs-controller", nil, map[string]any{
					"spec": map[string]any{"name": "ack-sqs-controller"},
				}),
			},
			wantBlocked: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cl := fake.NewClientBuilder().WithScheme(newScheme(t)).WithObjects(tc.objs...).Build()
			det := &Detector{Client: cl}
			res, err := det.Check(ctx, "ack-s3-controller")
			if err != nil {
				t.Fatalf("Check() error: %v", err)
			}
			if res.Blocked != tc.wantBlocked {
				t.Fatalf("Blocked = %v (reason=%q), want %v", res.Blocked, res.Reason, tc.wantBlocked)
			}
			if tc.wantSubstr != "" && !strings.Contains(res.Reason, tc.wantSubstr) {
				t.Errorf("Reason %q does not contain %q", res.Reason, tc.wantSubstr)
			}
		})
	}
}
