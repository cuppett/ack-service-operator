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
	"context"
	"errors"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/cuppett/ack-service-operator/internal/overlap"
	"github.com/cuppett/ack-service-operator/internal/render"
)

var _ = Describe("Manager cache scoping", func() {
	It("never caches Secrets, Namespaces, Pods, CRDs, foreign namespaces, or unlabeled Deployments, and strips ManagedFields", func() {
		const (
			controllersNS = "cache-controllers"
			otherNS       = "cache-foreign"
		)
		for _, nsName := range []string{controllersNS, otherNS} {
			ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: nsName}}
			err := k8sClient.Create(ctx, ns)
			if err != nil && !apierrors.IsAlreadyExists(err) {
				Expect(err).NotTo(HaveOccurred())
			}
		}

		secretInCtrlNS := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: controllersNS, Name: "do-not-cache-local"},
			Data:       map[string][]byte{"token": []byte("super-secret-local")},
		}
		Expect(k8sClient.Create(ctx, secretInCtrlNS)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, secretInCtrlNS) })

		secret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: otherNS, Name: "do-not-cache"},
			Data:       map[string][]byte{"token": []byte("super-secret")},
		}
		Expect(k8sClient.Create(ctx, secret)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, secret) })

		makeDep := func(ns, name string, managed bool) *appsv1.Deployment {
			lbls := map[string]string{testAppLabel: name}
			if managed {
				lbls[overlap.ManagedByLabel] = render.ManagedByValue
			}
			return &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Labels: lbls},
				Spec: appsv1.DeploymentSpec{
					Selector: &metav1.LabelSelector{MatchLabels: map[string]string{testAppLabel: name}},
					Template: corev1.PodTemplateSpec{
						ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{testAppLabel: name}},
						Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "busybox"}}},
					},
				},
			}
		}

		unlabeledDep := makeDep(controllersNS, "unlabeled-dep", false)
		Expect(k8sClient.Create(ctx, unlabeledDep)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, unlabeledDep) })

		managedDep := makeDep(controllersNS, "managed-dep", true)
		Expect(k8sClient.Create(ctx, managedDep, client.FieldOwner("test-owner"))).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, managedDep) })

		foreignDep := makeDep(otherNS, "foreign-dep", true)
		Expect(k8sClient.Create(ctx, foreignDep)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, foreignDep) })

		cacheOpts, clientCacheOpts := BuildCacheOptions(controllersNS)
		mgr, err := ctrl.NewManager(cfg, ctrl.Options{
			Scheme:                 k8sClient.Scheme(),
			Metrics:                metricsserver.Options{BindAddress: "0"},
			HealthProbeBindAddress: "0",
			Cache:                  cacheOpts,
			Client:                 client.Options{Cache: clientCacheOpts},
		})
		Expect(err).NotTo(HaveOccurred())

		// Register only the Deployment informer (matching SetupWithManager's Owns(&Deployment{})).
		_, err = mgr.GetCache().GetInformer(ctx, &appsv1.Deployment{})
		Expect(err).NotTo(HaveOccurred())

		mgrCtx, cancelMgr := context.WithCancel(ctx)
		mgrDone := make(chan struct{})
		go func() {
			defer close(mgrDone)
			_ = mgr.Start(mgrCtx)
		}()
		DeferCleanup(func() {
			cancelMgr()
			Eventually(mgrDone, 10*time.Second).Should(BeClosed())
		})
		Expect(mgr.GetCache().WaitForCacheSync(mgrCtx)).To(BeTrue())

		// Reading Secret, Namespace, Pod list, and CRD via mgr.GetClient() succeeds directly
		// against the API server WITHOUT starting any informer.
		var gotSecret corev1.Secret
		Expect(mgr.GetClient().Get(mgrCtx, client.ObjectKeyFromObject(secret), &gotSecret)).To(Succeed())
		var gotNS corev1.Namespace
		Expect(mgr.GetClient().Get(mgrCtx, types.NamespacedName{Name: otherNS}, &gotNS)).To(Succeed())
		var gotPods corev1.PodList
		Expect(mgr.GetClient().List(mgrCtx, &gotPods, client.InNamespace(controllersNS))).To(Succeed())
		var gotCRD apiextensionsv1.CustomResourceDefinition
		Expect(mgr.GetClient().Get(mgrCtx, types.NamespacedName{Name: "ackservicecontrollers.ack.cuppett.dev"}, &gotCRD)).To(Succeed())

		// Confirm none of Secret (either namespace), Namespace, Pod, ConfigMap, or CRD have informers in the cache.
		var notCached *cache.ErrResourceNotCached
		Expect(errors.As(mgr.GetCache().Get(mgrCtx, client.ObjectKeyFromObject(secretInCtrlNS), &corev1.Secret{}), &notCached)).To(BeTrue())
		Expect(mgr.GetCache().Get(mgrCtx, client.ObjectKeyFromObject(secret), &corev1.Secret{})).To(HaveOccurred())
		Expect(errors.As(mgr.GetCache().Get(mgrCtx, types.NamespacedName{Name: otherNS}, &corev1.Namespace{}), &notCached)).To(BeTrue())
		Expect(errors.As(mgr.GetCache().Get(mgrCtx, types.NamespacedName{Namespace: controllersNS, Name: "any"}, &corev1.Pod{}), &notCached)).To(BeTrue())
		Expect(errors.As(mgr.GetCache().Get(mgrCtx, types.NamespacedName{Namespace: controllersNS, Name: "any"}, &corev1.ConfigMap{}), &notCached)).To(BeTrue())
		Expect(errors.As(mgr.GetCache().Get(mgrCtx, types.NamespacedName{Name: "ackservicecontrollers.ack.cuppett.dev"}, &apiextensionsv1.CustomResourceDefinition{}), &notCached)).To(BeTrue())

		// Managed Deployment in controllersNS IS cached, with ManagedFields stripped.
		var cachedDep appsv1.Deployment
		Eventually(func(g Gomega) {
			g.Expect(mgr.GetClient().Get(mgrCtx, client.ObjectKeyFromObject(managedDep), &cachedDep)).To(Succeed())
			g.Expect(cachedDep.ManagedFields).To(BeEmpty())
		}, 10*time.Second, 200*time.Millisecond).Should(Succeed())

		// Unlabeled Deployment in controllersNS is NOT in the cache.
		err = mgr.GetCache().Get(mgrCtx, client.ObjectKeyFromObject(unlabeledDep), &appsv1.Deployment{})
		Expect(apierrors.IsNotFound(err)).To(BeTrue(), "unlabeled Deployment should be excluded from cache, got: %v", err)

		// Foreign-namespace Deployment (even with managed label) is refused by the scoped cache.
		err = mgr.GetCache().Get(mgrCtx, client.ObjectKeyFromObject(foreignDep), &appsv1.Deployment{})
		Expect(err).To(HaveOccurred())
	})
})
