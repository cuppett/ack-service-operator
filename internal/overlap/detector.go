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
	"fmt"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const ManagedByLabel = "ack.cuppett.dev/managed-by"

var (
	subscriptionListGVK = schema.GroupVersionKind{
		Group:   "operators.coreos.com",
		Version: "v1alpha1",
		Kind:    "SubscriptionList",
	}
	installPlanListGVK = schema.GroupVersionKind{
		Group:   "operators.coreos.com",
		Version: "v1alpha1",
		Kind:    "InstallPlanList",
	}
	csvListGVK = schema.GroupVersionKind{
		Group:   "operators.coreos.com",
		Version: "v1alpha1",
		Kind:    "ClusterServiceVersionList",
	}
)

// Result describes whether a competing standalone ACK installation was detected.
type Result struct {
	Blocked bool
	Reason  string
}

// Detector checks for legacy standalone OLM/Deployment/Pod writers for an ACK service.
type Detector struct {
	Client client.Reader
}

// Check scans cluster-wide for any standalone OLM Subscription, pending InstallPlan,
// non-copied CSV, Deployment, or Pod (including terminating) matching legacyPackage.
// It ignores OLM types when OLM CRDs are absent on the cluster, and fails closed on
// real API errors.
func (d *Detector) Check(ctx context.Context, legacyPackage string) (Result, error) {
	if r, err := d.checkSubscriptions(ctx, legacyPackage); err != nil || r.Blocked {
		return r, err
	}
	if r, err := d.checkInstallPlans(ctx, legacyPackage); err != nil || r.Blocked {
		return r, err
	}
	if r, err := d.checkCSVs(ctx, legacyPackage); err != nil || r.Blocked {
		return r, err
	}
	if r, err := d.checkDeployments(ctx, legacyPackage); err != nil || r.Blocked {
		return r, err
	}
	return d.checkPods(ctx, legacyPackage)
}

func (d *Detector) checkSubscriptions(ctx context.Context, pkg string) (Result, error) {
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(subscriptionListGVK)
	if err := d.Client.List(ctx, list); err != nil {
		if meta.IsNoMatchError(err) {
			return Result{}, nil
		}
		return Result{}, fmt.Errorf("list OLM Subscriptions: %w", err)
	}
	for _, item := range list.Items {
		name, _, _ := unstructured.NestedString(item.Object, "spec", "name")
		if name == pkg {
			return Result{
				Blocked: true,
				Reason:  fmt.Sprintf("legacy Subscription %s/%s exists", item.GetNamespace(), item.GetName()),
			}, nil
		}
	}
	return Result{}, nil
}

func (d *Detector) checkInstallPlans(ctx context.Context, pkg string) (Result, error) {
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(installPlanListGVK)
	if err := d.Client.List(ctx, list); err != nil {
		if meta.IsNoMatchError(err) {
			return Result{}, nil
		}
		return Result{}, fmt.Errorf("list OLM InstallPlans: %w", err)
	}
	prefix := pkg + "."
	for _, item := range list.Items {
		phase, _, _ := unstructured.NestedString(item.Object, "status", "phase")
		if phase == "Complete" || phase == "Failed" {
			continue
		}
		csvs, _, _ := unstructured.NestedStringSlice(item.Object, "spec", "clusterServiceVersionNames")
		for _, csv := range csvs {
			if strings.HasPrefix(csv, prefix) {
				return Result{
					Blocked: true,
					Reason:  fmt.Sprintf("pending legacy InstallPlan %s/%s for %s", item.GetNamespace(), item.GetName(), csv),
				}, nil
			}
		}
	}
	return Result{}, nil
}

func (d *Detector) checkCSVs(ctx context.Context, pkg string) (Result, error) {
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(csvListGVK)
	if err := d.Client.List(ctx, list); err != nil {
		if meta.IsNoMatchError(err) {
			return Result{}, nil
		}
		return Result{}, fmt.Errorf("list OLM ClusterServiceVersions: %w", err)
	}
	prefix := pkg + "."
	for _, item := range list.Items {
		if _, copied := item.GetLabels()["olm.copiedFrom"]; copied {
			continue
		}
		if strings.HasPrefix(item.GetName(), prefix) {
			return Result{
				Blocked: true,
				Reason:  fmt.Sprintf("legacy ClusterServiceVersion %s/%s exists", item.GetNamespace(), item.GetName()),
			}, nil
		}
	}
	return Result{}, nil
}

func (d *Detector) checkDeployments(ctx context.Context, pkg string) (Result, error) {
	var list appsv1.DeploymentList
	if err := d.Client.List(ctx, &list); err != nil {
		return Result{}, fmt.Errorf("list Deployments: %w", err)
	}
	for _, dep := range list.Items {
		if dep.Labels[ManagedByLabel] == "ack-service-operator" {
			continue
		}
		if dep.Name == pkg || dep.Labels["app.kubernetes.io/name"] == pkg {
			return Result{
				Blocked: true,
				Reason:  fmt.Sprintf("legacy Deployment %s/%s exists", dep.Namespace, dep.Name),
			}, nil
		}
	}
	return Result{}, nil
}

func (d *Detector) checkPods(ctx context.Context, pkg string) (Result, error) {
	var list corev1.PodList
	if err := d.Client.List(ctx, &list, client.MatchingLabels{"app.kubernetes.io/name": pkg}); err != nil {
		return Result{}, fmt.Errorf("list Pods for %s: %w", pkg, err)
	}
	for _, pod := range list.Items {
		if pod.Labels[ManagedByLabel] == "ack-service-operator" {
			continue
		}
		return Result{
			Blocked: true,
			Reason:  fmt.Sprintf("legacy Pod %s/%s still present (phase=%s)", pod.Namespace, pod.Name, pod.Status.Phase),
		}, nil
	}
	return Result{}, nil
}
