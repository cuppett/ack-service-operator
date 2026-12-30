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

package controller

import (
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/labels"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/cuppett/ack-service-operator/internal/overlap"
	"github.com/cuppett/ack-service-operator/internal/render"
)

// BuildCacheOptions returns tightly scoped controller-runtime cache and client-cache
// options so the manager never spins up cluster-wide informers for Secrets, ConfigMaps,
// Pods, CRDs, or any other non-managed cluster objects.
//
// With ReaderFailOnMissingInformer enabled, only types explicitly watched by the controller
// (ACKServiceController and managed Deployments in controllersNamespace) ever start an
// informer; any uncached read either bypasses the cache via DisableFor or fails loudly
// instead of silently creating a cluster-wide informer.
func BuildCacheOptions(controllersNamespace string) (cache.Options, *client.CacheOptions) {
	managedSelector := labels.SelectorFromSet(labels.Set{
		overlap.ManagedByLabel: render.ManagedByValue,
	})
	nsScope := map[string]cache.Config{
		controllersNamespace: {},
	}
	managedInControllersNS := cache.ByObject{
		Namespaces: nsScope,
		Label:      managedSelector,
	}

	cacheOpts := cache.Options{
		// Confine any unspecified namespaced object strictly to controllersNamespace
		// rather than defaulting to cluster-wide list/watch.
		DefaultNamespaces: nsScope,
		// Drop server-side-apply managedFields from every cached object to reduce heap use.
		DefaultTransform: cache.TransformStripManagedFields(),
		// Never lazily create informers on unexpected Get/List calls.
		ReaderFailOnMissingInformer: true,
		ByObject: map[client.Object]cache.ByObject{
			&appsv1.Deployment{}:            managedInControllersNS,
			&corev1.Service{}:               managedInControllersNS,
			&policyv1.PodDisruptionBudget{}: managedInControllersNS,
			&corev1.ServiceAccount{}:        managedInControllersNS,
			&corev1.ConfigMap{}:             managedInControllersNS,
			&corev1.Pod{}:                   managedInControllersNS,
			&rbacv1.Role{}:                  managedInControllersNS,
			&rbacv1.RoleBinding{}:           managedInControllersNS,
			&rbacv1.ClusterRole{}:           {Label: managedSelector},
			&rbacv1.ClusterRoleBinding{}:    {Label: managedSelector},
		},
	}

	clientCacheOpts := &client.CacheOptions{
		// Never start informers for Secrets, Namespaces, Pods, CRDs, or unstructured objects.
		// Reads for these kinds go directly to the API server.
		DisableFor: []client.Object{
			&corev1.Secret{},
			&corev1.Namespace{},
			&corev1.Pod{},
			&apiextensionsv1.CustomResourceDefinition{},
		},
		Unstructured: false,
	}

	return cacheOpts, clientCacheOpts
}
