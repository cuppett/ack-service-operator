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
	"maps"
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

const (
	testAckSystem   = "ack-system"
	testLegacyS3Pkg = "ack-s3-controller"
	testMetaNameKey = "name"
	testSpecKey     = "spec"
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
			schema.GroupVersionKind{Group: olmAPIGroup, Version: olmAPIVersion, Kind: kind},
			&unstructured.Unstructured{},
		)
		s.AddKnownTypeWithName(
			schema.GroupVersionKind{Group: olmAPIGroup, Version: olmAPIVersion, Kind: kind + "List"},
			&unstructured.UnstructuredList{},
		)
	}
	return s
}

func makeUnstructured(kind, ns, name string, labels map[string]string, extra map[string]any) *unstructured.Unstructured {
	obj := map[string]any{
		"apiVersion": olmAPIGroup + "/" + olmAPIVersion,
		"kind":       kind,
		"metadata": map[string]any{
			testMetaNameKey: name,
			"namespace":     ns,
		},
	}
	if labels != nil {
		l := make(map[string]any, len(labels))
		for k, v := range labels {
			l[k] = v
		}
		obj["metadata"].(map[string]any)["labels"] = l
	}
	maps.Copy(obj, extra)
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
				makeUnstructured("Subscription", testAckSystem, testLegacyS3Pkg, nil, map[string]any{
					testSpecKey: map[string]any{testMetaNameKey: testLegacyS3Pkg},
				}),
			},
			wantBlocked: true,
			wantSubstr:  "legacy Subscription",
		},
		{
			name: "pending InstallPlan blocks",
			objs: []client.Object{
				makeUnstructured("InstallPlan", testAckSystem, "install-abc", nil, map[string]any{
					testSpecKey: map[string]any{"clusterServiceVersionNames": []any{"ack-s3-controller.v1.17.0"}},
					"status":    map[string]any{"phase": "RequiresApproval"},
				}),
			},
			wantBlocked: true,
			wantSubstr:  "pending legacy InstallPlan",
		},
		{
			name: "completed InstallPlan does not block",
			objs: []client.Object{
				makeUnstructured("InstallPlan", testAckSystem, "install-done", nil, map[string]any{
					testSpecKey: map[string]any{"clusterServiceVersionNames": []any{"ack-s3-controller.v1.17.0"}},
					"status":    map[string]any{"phase": "Complete"},
				}),
			},
			wantBlocked: false,
		},
		{
			name: "original CSV blocks",
			objs: []client.Object{
				makeUnstructured("ClusterServiceVersion", testAckSystem, "ack-s3-controller.v1.17.0", nil, nil),
			},
			wantBlocked: true,
			wantSubstr:  "legacy ClusterServiceVersion",
		},
		{
			name: "copied CSV does not block",
			objs: []client.Object{
				makeUnstructured("ClusterServiceVersion", "other-ns", "ack-s3-controller.v1.17.0", map[string]string{
					"olm.copiedFrom": testAckSystem,
				}, nil),
			},
			wantBlocked: false,
		},
		{
			name: "legacy Deployment blocks",
			objs: []client.Object{
				&appsv1.Deployment{
					ObjectMeta: metav1.ObjectMeta{
						Name:      testLegacyS3Pkg,
						Namespace: testAckSystem,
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
						Namespace: testAckSystem,
						Labels: map[string]string{
							ManagedByLabel:           "ack-service-operator",
							"app.kubernetes.io/name": testLegacyS3Pkg,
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
						Namespace: testAckSystem,
						Labels:    map[string]string{"app.kubernetes.io/name": testLegacyS3Pkg},
					},
				},
			},
			wantBlocked: true,
			wantSubstr:  "legacy Pod",
		},
		{
			name: "other service Subscription does not block S3",
			objs: []client.Object{
				makeUnstructured("Subscription", testAckSystem, "ack-sqs-controller", nil, map[string]any{
					testSpecKey: map[string]any{testMetaNameKey: "ack-sqs-controller"},
				}),
			},
			wantBlocked: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cl := fake.NewClientBuilder().WithScheme(newScheme(t)).WithObjects(tc.objs...).Build()
			det := &Detector{Client: cl}
			res, err := det.Check(ctx, testLegacyS3Pkg)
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
