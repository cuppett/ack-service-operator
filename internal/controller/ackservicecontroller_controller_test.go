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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	ackv1alpha1 "github.com/cuppett/ack-service-operator/api/v1alpha1"
	"github.com/cuppett/ack-service-operator/internal/crds"
	"github.com/cuppett/ack-service-operator/internal/lockfile"
	"github.com/cuppett/ack-service-operator/internal/overlap"
	"github.com/cuppett/ack-service-operator/internal/render"
)

const (
	testRegion   = "us-east-2"
	testAppLabel = "app"
)

var _ = Describe("ACKServiceController Controller", func() {
	const (
		opNamespace   = "ack-service-operator-system"
		controllersNS = "ack-test-system"
	)

	var (
		reconciler *ACKServiceControllerReconciler
		lf         *lockfile.Lockfile
	)

	BeforeEach(func() {
		var err error
		lf, err = lockfile.Load()
		Expect(err).NotTo(HaveOccurred())

		for _, nsName := range []string{opNamespace, controllersNS} {
			ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: nsName}}
			err = k8sClient.Create(ctx, ns)
			if err != nil && !apierrors.IsAlreadyExists(err) {
				Expect(err).NotTo(HaveOccurred())
			}
		}

		reconciler = &ACKServiceControllerReconciler{
			Client:               k8sClient,
			Scheme:               k8sClient.Scheme(),
			OperatorNamespace:    opNamespace,
			ControllersNamespace: controllersNS,
			Lockfile:             lf,
			OverlapDetector:      &overlap.Detector{Client: k8sClient},
			CRDApplier:           &crds.Applier{Client: k8sClient, Lockfile: lf},
		}
	})

	reconcileTwice := func(ctx context.Context, name string) (reconcile.Result, error) {
		req := reconcile.Request{NamespacedName: types.NamespacedName{Name: name}}
		res, err := reconciler.Reconcile(ctx, req)
		if err != nil {
			return res, err
		}
		return reconciler.Reconcile(ctx, req)
	}

	It("stages at zero replicas, applies CRDs via SSA, blocks on legacy Deployment, activates cleanly, and retains CRDs on delete", func() {
		cr := &ackv1alpha1.ACKServiceController{
			ObjectMeta: metav1.ObjectMeta{Name: "s3"},
			Spec: ackv1alpha1.ACKServiceControllerSpec{
				Service:         "s3",
				Mode:            ackv1alpha1.ActivationModeStaged,
				Region:          testRegion,
				WatchNamespaces: []string{"app-ns"},
				IAM: ackv1alpha1.IAMConfig{
					RoleARN: "arn:aws:iam::641875867446:role/ack-test-s3",
				},
			},
		}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())

		By("reconciling Staged registration")
		_, err := reconcileTwice(ctx, "s3")
		Expect(err).NotTo(HaveOccurred())

		var got ackv1alpha1.ACKServiceController
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "s3"}, &got)).To(Succeed())
		readyCond := apimeta.FindStatusCondition(got.Status.Conditions, ackv1alpha1.ConditionReady)
		Expect(readyCond).NotTo(BeNil())
		Expect(readyCond.Status).To(Equal(metav1.ConditionTrue))
		Expect(readyCond.Reason).To(Equal("Staged"))
		Expect(got.Status.ResolvedVersion).To(Equal("1.17.0"))
		Expect(got.Status.AppliedCRDs).To(ContainElements(
			"buckets.s3.services.k8s.aws",
			"fieldexports.services.k8s.aws",
			"iamroleselectors.services.k8s.aws",
		))

		var dep appsv1.Deployment
		Expect(k8sClient.Get(ctx, types.NamespacedName{Namespace: controllersNS, Name: render.ResourceName("s3")}, &dep)).To(Succeed())
		Expect(*dep.Spec.Replicas).To(Equal(int32(0)))

		var sa corev1.ServiceAccount
		Expect(k8sClient.Get(ctx, types.NamespacedName{Namespace: controllersNS, Name: render.ResourceName("s3")}, &sa)).To(Succeed())
		Expect(sa.Annotations["eks.amazonaws.com/role-arn"]).To(Equal("arn:aws:iam::641875867446:role/ack-test-s3"))
		Expect(sa.Annotations["eks.amazonaws.com/audience"]).To(Equal("sts.amazonaws.com"))

		var bucketCRD apiextensionsv1.CustomResourceDefinition
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "buckets.s3.services.k8s.aws"}, &bucketCRD)).To(Succeed())
		Expect(bucketCRD.OwnerReferences).To(BeEmpty())

		var tenantEditor, tenantViewer rbacv1.ClusterRole
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: render.TenantEditorRoleName("s3")}, &tenantEditor)).To(Succeed())
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: render.TenantViewerRoleName("s3")}, &tenantViewer)).To(Succeed())

		By("refusing Active while a legacy standalone S3 Deployment exists")
		legacy := &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "ack-s3-controller",
				Namespace: controllersNS,
			},
			Spec: appsv1.DeploymentSpec{
				Selector: &metav1.LabelSelector{MatchLabels: map[string]string{testAppLabel: "legacy-s3"}},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{testAppLabel: "legacy-s3"}},
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{{Name: "c", Image: "busybox"}},
					},
				},
			},
		}
		Expect(k8sClient.Create(ctx, legacy)).To(Succeed())

		got.Spec.Mode = ackv1alpha1.ActivationModeActive
		Expect(k8sClient.Update(ctx, &got)).To(Succeed())
		_, err = reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{Name: "s3"}})
		Expect(err).NotTo(HaveOccurred())

		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "s3"}, &got)).To(Succeed())
		readyCond = apimeta.FindStatusCondition(got.Status.Conditions, ackv1alpha1.ConditionReady)
		Expect(readyCond).NotTo(BeNil())
		Expect(readyCond.Status).To(Equal(metav1.ConditionFalse))
		Expect(readyCond.Reason).To(Equal("Blocked"))
		Expect(got.Status.BlockingReason).To(ContainSubstring("legacy Deployment"))
		cond := apimeta.FindStatusCondition(got.Status.Conditions, ackv1alpha1.ConditionOverlapClear)
		Expect(cond).NotTo(BeNil())
		Expect(cond.Status).To(Equal(metav1.ConditionFalse))

		Expect(k8sClient.Get(ctx, types.NamespacedName{Namespace: controllersNS, Name: render.ResourceName("s3")}, &dep)).To(Succeed())
		Expect(*dep.Spec.Replicas).To(Equal(int32(0)))

		By("activating once the legacy Deployment is removed")
		Expect(k8sClient.Delete(ctx, legacy)).To(Succeed())
		_, err = reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{Name: "s3"}})
		Expect(err).NotTo(HaveOccurred())

		Expect(k8sClient.Get(ctx, types.NamespacedName{Namespace: controllersNS, Name: render.ResourceName("s3")}, &dep)).To(Succeed())
		Expect(*dep.Spec.Replicas).To(Equal(int32(1)))

		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "s3"}, &got)).To(Succeed())
		readyCond = apimeta.FindStatusCondition(got.Status.Conditions, ackv1alpha1.ConditionReady)
		Expect(readyCond).NotTo(BeNil())
		Expect(readyCond.Reason).To(Equal("Starting"))
		Expect(got.Status.BlockingReason).To(BeEmpty())

		By("deleting ACKServiceController removes child Deployment but preserves CRDs")
		Expect(k8sClient.Delete(ctx, &got)).To(Succeed())
		_, err = reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{Name: "s3"}})
		Expect(err).NotTo(HaveOccurred())

		err = k8sClient.Get(ctx, types.NamespacedName{Name: "s3"}, &got)
		Expect(apierrors.IsNotFound(err)).To(BeTrue())
		err = k8sClient.Get(ctx, types.NamespacedName{Namespace: controllersNS, Name: render.ResourceName("s3")}, &dep)
		Expect(apierrors.IsNotFound(err)).To(BeTrue())
		err = k8sClient.Get(ctx, types.NamespacedName{Name: render.TenantEditorRoleName("s3")}, &tenantEditor)
		Expect(apierrors.IsNotFound(err)).To(BeTrue())
		err = k8sClient.Get(ctx, types.NamespacedName{Name: render.TenantViewerRoleName("s3")}, &tenantViewer)
		Expect(apierrors.IsNotFound(err)).To(BeTrue())

		// CRDs MUST survive deletion of ACKServiceController.
		var bucketCRDAfter apiextensionsv1.CustomResourceDefinition
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "buckets.s3.services.k8s.aws"}, &bucketCRDAfter)).To(Succeed())
		Expect(bucketCRDAfter.UID).To(Equal(bucketCRD.UID))
	})

	It("deploys child service controllers into a separate ControllersNamespace when configured", func() {
		const childNS = "ack-controllers-isolated"
		ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: childNS}}
		err := k8sClient.Create(ctx, ns)
		if err != nil && !apierrors.IsAlreadyExists(err) {
			Expect(err).NotTo(HaveOccurred())
		}
		reconciler.ControllersNamespace = childNS

		cr := &ackv1alpha1.ACKServiceController{
			ObjectMeta: metav1.ObjectMeta{Name: "sqs-isolated"},
			Spec: ackv1alpha1.ACKServiceControllerSpec{
				Service: "sqs",
				Mode:    ackv1alpha1.ActivationModeStaged,
				Region:  testRegion,
				IAM:     ackv1alpha1.IAMConfig{RoleARN: "arn:aws:iam::641875867446:role/ack-test-sqs"},
				CRDManagement: &ackv1alpha1.CRDManagementSpec{
					Mode: ackv1alpha1.CRDManagementModeNone,
				},
			},
		}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		_, err = reconcileTwice(ctx, "sqs-isolated")
		Expect(err).NotTo(HaveOccurred())

		var dep appsv1.Deployment
		Expect(k8sClient.Get(ctx, types.NamespacedName{Namespace: childNS, Name: render.ResourceName("sqs")}, &dep)).To(Succeed())
		err = k8sClient.Get(ctx, types.NamespacedName{Namespace: opNamespace, Name: render.ResourceName("sqs")}, &dep)
		Expect(apierrors.IsNotFound(err)).To(BeTrue())

		Expect(k8sClient.Delete(ctx, cr)).To(Succeed())
		_, err = reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{Name: "sqs-isolated"}})
		Expect(err).NotTo(HaveOccurred())
		err = k8sClient.Get(ctx, types.NamespacedName{Namespace: childNS, Name: render.ResourceName("sqs")}, &dep)
		Expect(apierrors.IsNotFound(err)).To(BeTrue())
	})

	It("rejects co-locating OperatorNamespace and ControllersNamespace", func() {
		cr := &ackv1alpha1.ACKServiceController{
			ObjectMeta: metav1.ObjectMeta{Name: "s3-colocated"},
			Spec: ackv1alpha1.ACKServiceControllerSpec{
				Service: "s3",
				Mode:    ackv1alpha1.ActivationModeStaged,
				Region:  testRegion,
				IAM:     ackv1alpha1.IAMConfig{RoleARN: "arn:aws:iam::641875867446:role/ack-test-s3"},
			},
		}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		defer func() { _ = k8sClient.Delete(ctx, cr) }()

		reconciler.ControllersNamespace = opNamespace
		_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{Name: "s3-colocated"}})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("must be distinct"))
	})
})
