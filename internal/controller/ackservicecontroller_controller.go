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
	"fmt"
	"maps"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	ackv1alpha1 "github.com/cuppett/ack-service-operator/api/v1alpha1"
	"github.com/cuppett/ack-service-operator/internal/crds"
	"github.com/cuppett/ack-service-operator/internal/lockfile"
	"github.com/cuppett/ack-service-operator/internal/overlap"
	"github.com/cuppett/ack-service-operator/internal/render"
)

const (
	FinalizerName          = "ack.cuppett.dev/finalizer"
	requeueBlockedInterval = 15 * time.Second
	requeueStartingWait    = 5 * time.Second
)

// ACKServiceControllerReconciler reconciles an ACKServiceController object.
type ACKServiceControllerReconciler struct {
	client.Client
	Scheme               *runtime.Scheme
	OperatorNamespace    string
	ControllersNamespace string
	InheritedProxy       render.ProxyEnv
	Lockfile             *lockfile.Lockfile
	OverlapDetector      *overlap.Detector
	CRDApplier           *crds.Applier
}

func (r *ACKServiceControllerReconciler) targetNamespace() string {
	if r.ControllersNamespace != "" {
		return r.ControllersNamespace
	}
	return "ack-system"
}

// Cluster-scoped RBAC (minimum required; no workload writes cluster-wide, no bind/escalate, no CRD delete):
// +kubebuilder:rbac:groups=ack.cuppett.dev,resources=ackservicecontrollers,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=ack.cuppett.dev,resources=ackservicecontrollers/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=ack.cuppett.dev,resources=ackservicecontrollers/finalizers,verbs=update
// +kubebuilder:rbac:groups=apiextensions.k8s.io,resources=customresourcedefinitions,verbs=get;list;watch;create;patch;update
// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list;watch
// +kubebuilder:rbac:groups=apps,resources=deployments,verbs=list
// +kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=clusterroles;clusterrolebindings,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=operators.coreos.com,resources=subscriptions;installplans;clusterserviceversions,verbs=list;watch
//
// Operator-namespace RBAC (ack-service-operator-system — leader election & events ONLY; no Deployment/SA writes here):
// +kubebuilder:rbac:namespace=ack-service-operator-system,groups="",resources=events,verbs=create;patch
// +kubebuilder:rbac:namespace=ack-service-operator-system,groups=coordination.k8s.io,resources=leases,verbs=get;list;watch;create;update;patch;delete

// Reconcile converges one ACKServiceController registration.
func (r *ACKServiceControllerReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	var cr ackv1alpha1.ACKServiceController
	if err := r.Get(ctx, req.NamespacedName, &cr); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	if r.targetNamespace() == "" {
		return ctrl.Result{}, fmt.Errorf("controllers namespace is not configured")
	}
	if r.OperatorNamespace != "" && r.OperatorNamespace == r.targetNamespace() {
		return ctrl.Result{}, fmt.Errorf("operator namespace %q and controllers namespace %q must be distinct", r.OperatorNamespace, r.targetNamespace())
	}

	if !cr.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, &cr)
	}

	if !controllerutil.ContainsFinalizer(&cr, FinalizerName) {
		controllerutil.AddFinalizer(&cr, FinalizerName)
		if err := r.Update(ctx, &cr); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}

	entry, ok := r.Lockfile.Lookup(cr.Spec.Service)
	if !ok {
		cr.Status.ObservedGeneration = cr.Generation
		cr.Status.BlockingReason = fmt.Sprintf(
			"service %q is not in lockfile (supported: %s)",
			cr.Spec.Service,
			strings.Join(r.Lockfile.SupportedServices(), ", "),
		)
		setCondition(&cr, ackv1alpha1.ConditionReady, metav1.ConditionFalse, "UnsupportedService", cr.Status.BlockingReason)
		return ctrl.Result{}, r.Status().Update(ctx, &cr)
	}

	cr.Status.ObservedGeneration = cr.Generation
	cr.Status.ResolvedVersion = entry.Version
	if cr.Spec.ImageOverride != "" {
		cr.Status.ResolvedImage = cr.Spec.ImageOverride
		setCondition(&cr, ackv1alpha1.ConditionImageOverridden, metav1.ConditionTrue, "CustomImagePinned",
			fmt.Sprintf("using spec.imageOverride %q instead of lockfile image %q", cr.Spec.ImageOverride, entry.Image))
	} else {
		cr.Status.ResolvedImage = entry.Image
		setCondition(&cr, ackv1alpha1.ConditionImageOverridden, metav1.ConditionFalse, "LockfilePinned",
			fmt.Sprintf("using operator lockfile image (%s)", entry.Version))
	}
	cr.Status.ServiceAccountName = render.ResourceName(cr.Spec.Service)

	mode := cr.Spec.Mode
	if mode == "" {
		mode = ackv1alpha1.ActivationModeStaged
	}
	crdMode := ackv1alpha1.CRDManagementModeApply
	if cr.Spec.CRDManagement != nil && cr.Spec.CRDManagement.Mode != "" {
		crdMode = cr.Spec.CRDManagement.Mode
	}

	// 1. Apply/upgrade pinned CRDs via Server-Side Apply if enabled. Never delete CRDs.
	if crdMode == ackv1alpha1.CRDManagementModeApply {
		applied, err := r.CRDApplier.ApplyForService(ctx, cr.Spec.Service)
		if err != nil {
			log.Error(err, "failed to apply pinned ACK CRDs", "service", cr.Spec.Service)
			setCondition(&cr, ackv1alpha1.ConditionCRDsSynced, metav1.ConditionFalse, "CRDApplyFailed", err.Error())
			setCondition(&cr, ackv1alpha1.ConditionReady, metav1.ConditionFalse, "CRDApplyFailed", err.Error())
			_ = r.Status().Update(ctx, &cr)
			return ctrl.Result{}, err
		}
		cr.Status.AppliedCRDs = applied
		setCondition(&cr, ackv1alpha1.ConditionCRDsSynced, metav1.ConditionTrue, "CRDsApplied",
			fmt.Sprintf("applied %d pinned CRDs via Server-Side Apply", len(applied)))
	} else {
		cr.Status.AppliedCRDs = nil
		setCondition(&cr, ackv1alpha1.ConditionCRDsSynced, metav1.ConditionTrue, "ExternallyManaged",
			"CRD management disabled by spec.crdManagement.mode=None")
	}

	// 2. Check for competing standalone ACK installations before permitting activation.
	var desiredReplicas int32 = 0
	var blockingReason string
	var requeueAfter time.Duration

	if mode == ackv1alpha1.ActivationModeActive {
		overlapRes, err := r.OverlapDetector.Check(ctx, entry.LegacyPackage)
		if err != nil {
			log.Error(err, "overlap check failed; holding controller at zero replicas", "service", cr.Spec.Service)
			cr.Status.BlockingReason = fmt.Sprintf("overlap check failed: %v", err)
			setCondition(&cr, ackv1alpha1.ConditionOverlapClear, metav1.ConditionUnknown, "OverlapCheckError", err.Error())
			setCondition(&cr, ackv1alpha1.ConditionReady, metav1.ConditionFalse, "OverlapCheckError", err.Error())
			// Still converge deployment to 0 replicas if it exists, failing closed.
			_ = r.reconcileChildObjects(ctx, &cr, entry, 0)
			_ = r.Status().Update(ctx, &cr)
			return ctrl.Result{}, err
		}
		if overlapRes.Blocked {
			desiredReplicas = 0
			blockingReason = overlapRes.Reason
			requeueAfter = requeueBlockedInterval
			setCondition(&cr, ackv1alpha1.ConditionOverlapClear, metav1.ConditionFalse, "LegacyInstallationPresent", overlapRes.Reason)
		} else {
			desiredReplicas = desiredActiveReplicas(&cr)
			setCondition(&cr, ackv1alpha1.ConditionOverlapClear, metav1.ConditionTrue, "NoLegacyWriter",
				fmt.Sprintf("no competing %s installation detected", entry.LegacyPackage))
		}
	} else {
		setCondition(&cr, ackv1alpha1.ConditionOverlapClear, metav1.ConditionTrue, "Staged",
			"controller held at zero replicas by spec.mode=Staged")
	}

	// 3. Reconcile child ServiceAccount, ConfigMap, RBAC, and Deployment.
	if err := r.reconcileChildObjects(ctx, &cr, entry, desiredReplicas); err != nil {
		reason, msg := classifyReconcileError(err, r.targetNamespace())
		setCondition(&cr, ackv1alpha1.ConditionReady, metav1.ConditionFalse, reason, msg)
		_ = r.Status().Update(ctx, &cr)
		return ctrl.Result{}, err
	}

	// 4. Observe actual Deployment and Pod state to set accurate Conditions.
	depName := render.ResourceName(cr.Spec.Service)
	var liveDep appsv1.Deployment
	if err := r.Get(ctx, types.NamespacedName{Namespace: r.targetNamespace(), Name: depName}, &liveDep); err != nil {
		return ctrl.Result{}, err
	}

	cr.Status.BlockingReason = blockingReason
	switch {
	case blockingReason != "":
		setCondition(&cr, ackv1alpha1.ConditionDeploymentAvailable, metav1.ConditionFalse, "Blocked", blockingReason)
		setCondition(&cr, ackv1alpha1.ConditionReady, metav1.ConditionFalse, "Blocked", blockingReason)
	case desiredReplicas >= 1:
		if liveDep.Status.AvailableReplicas >= 1 && liveDep.Status.ObservedGeneration >= liveDep.Generation {
			msg := fmt.Sprintf("managed ACK controller is running (%d/%d replicas available)",
				liveDep.Status.AvailableReplicas, desiredReplicas)
			setCondition(&cr, ackv1alpha1.ConditionDeploymentAvailable, metav1.ConditionTrue, "Available", msg)
			setCondition(&cr, ackv1alpha1.ConditionReady, metav1.ConditionTrue, "Active", msg)
		} else {
			requeueAfter = requeueStartingWait
			setCondition(&cr, ackv1alpha1.ConditionDeploymentAvailable, metav1.ConditionFalse, "Starting", "waiting for managed ACK controller Deployment to become available")
			setCondition(&cr, ackv1alpha1.ConditionReady, metav1.ConditionFalse, "Starting", "managed ACK controller is starting")
		}
	default:
		// Staged (desiredReplicas == 0)
		var managedPods corev1.PodList
		if err := r.List(ctx, &managedPods,
			client.InNamespace(r.targetNamespace()),
			client.MatchingLabels{
				render.ServiceLabel:    cr.Spec.Service,
				overlap.ManagedByLabel: render.ManagedByValue,
			},
		); err != nil {
			return ctrl.Result{}, err
		}
		if len(managedPods.Items) == 0 {
			setCondition(&cr, ackv1alpha1.ConditionDeploymentAvailable, metav1.ConditionFalse, "Staged", "managed ACK controller is staged at zero replicas")
			setCondition(&cr, ackv1alpha1.ConditionReady, metav1.ConditionTrue, "Staged", "staged resources reconciled; controller parked at zero replicas")
		} else {
			requeueAfter = requeueStartingWait
			setCondition(&cr, ackv1alpha1.ConditionDeploymentAvailable, metav1.ConditionFalse, "Stopping", "waiting for managed ACK controller Pods to terminate")
			setCondition(&cr, ackv1alpha1.ConditionReady, metav1.ConditionFalse, "Stopping", "waiting for managed ACK controller Pods to terminate")
		}
	}

	if err := r.Status().Update(ctx, &cr); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: requeueAfter}, nil
}

func (r *ACKServiceControllerReconciler) reconcileChildObjects(
	ctx context.Context,
	cr *ackv1alpha1.ACKServiceController,
	entry lockfile.ServiceEntry,
	replicas int32,
) error {
	b := render.ForControllerWithOptions(cr, entry, r.targetNamespace(), replicas, render.Options{
		InheritedProxy: r.InheritedProxy,
	})

	sa := &corev1.ServiceAccount{Name: b.ServiceAccount.Name, Namespace: b.ServiceAccount.Namespace}
	if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, sa, func() error {
		sa.Labels = b.ServiceAccount.Labels
		if sa.Annotations == nil {
			sa.Annotations = map[string]string{}
		}
		maps.Copy(sa.Annotations, b.ServiceAccount.Annotations)
		return controllerutil.SetControllerReference(cr, sa, r.Scheme)
	}); err != nil {
		return fmt.Errorf("reconcile ServiceAccount %s: %w", sa.Name, err)
	}

	cm := &corev1.ConfigMap{Name: b.ConfigMap.Name, Namespace: b.ConfigMap.Namespace}
	if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, cm, func() error {
		cm.Labels = b.ConfigMap.Labels
		cm.Data = b.ConfigMap.Data
		return controllerutil.SetControllerReference(cr, cm, r.Scheme)
	}); err != nil {
		return fmt.Errorf("reconcile ConfigMap %s: %w", cm.Name, err)
	}

	if b.TrustedCAConfigMap != nil {
		// Preserve Data because OpenShift's network operator injects ca-bundle.crt asynchronously.
		caCM := &corev1.ConfigMap{Name: b.TrustedCAConfigMap.Name, Namespace: b.TrustedCAConfigMap.Namespace}
		if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, caCM, func() error {
			caCM.Labels = b.TrustedCAConfigMap.Labels
			return controllerutil.SetControllerReference(cr, caCM, r.Scheme)
		}); err != nil {
			return fmt.Errorf("reconcile trusted CA ConfigMap %s: %w", caCM.Name, err)
		}
	} else {
		staleCA := &corev1.ConfigMap{
			Name:      render.TrustedCAConfigMapName(cr.Spec.Service),
			Namespace: b.ConfigMap.Namespace,
		}
		if err := r.Delete(ctx, staleCA); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete stale trusted CA ConfigMap %s: %w", staleCA.Name, err)
		}
	}

	role := &rbacv1.Role{Name: b.Role.Name, Namespace: b.Role.Namespace}
	if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, role, func() error {
		role.Labels = b.Role.Labels
		role.Rules = b.Role.Rules
		return controllerutil.SetControllerReference(cr, role, r.Scheme)
	}); err != nil {
		return fmt.Errorf("reconcile Role %s: %w", role.Name, err)
	}

	rb := &rbacv1.RoleBinding{Name: b.RoleBinding.Name, Namespace: b.RoleBinding.Namespace}
	if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, rb, func() error {
		rb.Labels = b.RoleBinding.Labels
		rb.RoleRef = b.RoleBinding.RoleRef
		rb.Subjects = b.RoleBinding.Subjects
		return controllerutil.SetControllerReference(cr, rb, r.Scheme)
	}); err != nil {
		return fmt.Errorf("reconcile RoleBinding %s: %w", rb.Name, err)
	}

	crole := &rbacv1.ClusterRole{Name: b.ClusterRole.Name}
	if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, crole, func() error {
		crole.Labels = b.ClusterRole.Labels
		crole.Rules = b.ClusterRole.Rules
		return controllerutil.SetControllerReference(cr, crole, r.Scheme)
	}); err != nil {
		return fmt.Errorf("reconcile ClusterRole %s: %w", crole.Name, err)
	}

	crb := &rbacv1.ClusterRoleBinding{Name: b.ClusterRoleBinding.Name}
	if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, crb, func() error {
		crb.Labels = b.ClusterRoleBinding.Labels
		crb.RoleRef = b.ClusterRoleBinding.RoleRef
		crb.Subjects = b.ClusterRoleBinding.Subjects
		return controllerutil.SetControllerReference(cr, crb, r.Scheme)
	}); err != nil {
		return fmt.Errorf("reconcile ClusterRoleBinding %s: %w", crb.Name, err)
	}

	for _, tenantRole := range []*rbacv1.ClusterRole{b.TenantEditorClusterRole, b.TenantViewerClusterRole} {
		tr := &rbacv1.ClusterRole{Name: tenantRole.Name}
		if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, tr, func() error {
			tr.Labels = tenantRole.Labels
			tr.Rules = tenantRole.Rules
			return controllerutil.SetControllerReference(cr, tr, r.Scheme)
		}); err != nil {
			return fmt.Errorf("reconcile tenant ClusterRole %s: %w", tr.Name, err)
		}
	}

	dep := &appsv1.Deployment{Name: b.Deployment.Name, Namespace: b.Deployment.Namespace}
	if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, dep, func() error {
		dep.Labels = b.Deployment.Labels
		dep.Spec = b.Deployment.Spec
		return controllerutil.SetControllerReference(cr, dep, r.Scheme)
	}); err != nil {
		return fmt.Errorf("reconcile Deployment %s: %w", dep.Name, err)
	}

	svc := &corev1.Service{Name: b.MetricsService.Name, Namespace: b.MetricsService.Namespace}
	if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, svc, func() error {
		svc.Labels = b.MetricsService.Labels
		svc.Spec.Type = b.MetricsService.Spec.Type
		svc.Spec.Selector = b.MetricsService.Spec.Selector
		svc.Spec.Ports = b.MetricsService.Spec.Ports
		return controllerutil.SetControllerReference(cr, svc, r.Scheme)
	}); err != nil {
		return fmt.Errorf("reconcile metrics Service %s: %w", svc.Name, err)
	}

	if err := r.reconcileServiceMonitor(ctx, cr, b); err != nil {
		return err
	}

	if b.PodDisruptionBudget != nil {
		pdb := &policyv1.PodDisruptionBudget{
			Name:      b.PodDisruptionBudget.Name,
			Namespace: b.PodDisruptionBudget.Namespace,
		}
		if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, pdb, func() error {
			pdb.Labels = b.PodDisruptionBudget.Labels
			pdb.Spec = b.PodDisruptionBudget.Spec
			return controllerutil.SetControllerReference(cr, pdb, r.Scheme)
		}); err != nil {
			return fmt.Errorf("reconcile PodDisruptionBudget %s: %w", pdb.Name, err)
		}
	} else {
		stalePDB := &policyv1.PodDisruptionBudget{
			Name:      b.Deployment.Name,
			Namespace: b.Deployment.Namespace,
		}
		if err := r.Delete(ctx, stalePDB); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete stale PodDisruptionBudget %s: %w", stalePDB.Name, err)
		}
	}

	return nil
}

func (r *ACKServiceControllerReconciler) reconcileServiceMonitor(
	ctx context.Context,
	cr *ackv1alpha1.ACKServiceController,
	b *render.Bundle,
) error {
	if b.ServiceMonitor != nil {
		sm := &unstructured.Unstructured{}
		sm.SetGroupVersionKind(render.ServiceMonitorGVK)
		sm.SetName(b.ServiceMonitor.GetName())
		sm.SetNamespace(b.ServiceMonitor.GetNamespace())
		_, err := controllerutil.CreateOrUpdate(ctx, r.Client, sm, func() error {
			sm.SetLabels(b.ServiceMonitor.GetLabels())
			sm.Object["spec"] = b.ServiceMonitor.Object["spec"]
			return controllerutil.SetControllerReference(cr, sm, r.Scheme)
		})
		if err != nil && !apimeta.IsNoMatchError(err) {
			return fmt.Errorf("reconcile ServiceMonitor %s: %w", sm.GetName(), err)
		}
		return nil
	}

	staleSM := &unstructured.Unstructured{}
	staleSM.SetGroupVersionKind(render.ServiceMonitorGVK)
	staleSM.SetName(b.Deployment.Name)
	staleSM.SetNamespace(b.Deployment.Namespace)
	if err := r.Delete(ctx, staleSM); err != nil && !apierrors.IsNotFound(err) && !apimeta.IsNoMatchError(err) {
		return fmt.Errorf("delete stale ServiceMonitor %s: %w", staleSM.GetName(), err)
	}
	return nil
}

func desiredActiveReplicas(cr *ackv1alpha1.ACKServiceController) int32 {
	if cr.Spec.Workload != nil && cr.Spec.Workload.Replicas >= 1 {
		return cr.Spec.Workload.Replicas
	}
	return 1
}

func classifyReconcileError(err error, targetNS string) (string, string) {
	if apierrors.IsForbidden(err) {
		return "ControllersNamespaceRBACMissing", fmt.Sprintf(
			"manager lacks scoped RBAC in namespace %q; apply config/rbac/controllers_namespace_rbac.yaml (see docs/INSTALL.md): %v",
			targetNS, err,
		)
	}
	if apierrors.IsNotFound(err) && strings.Contains(err.Error(), fmt.Sprintf("namespaces %q not found", targetNS)) {
		return "ControllersNamespaceMissing", fmt.Sprintf(
			"controllers namespace %q does not exist; apply config/rbac/controllers_namespace_rbac.yaml (see docs/INSTALL.md): %v",
			targetNS, err,
		)
	}
	return "ReconcileFailed", err.Error()
}

// reconcileDelete removes only umbrella-managed child workloads and RBAC.
// It NEVER deletes ACK CRDs or AWS application CRs.
func (r *ACKServiceControllerReconciler) reconcileDelete(ctx context.Context, cr *ackv1alpha1.ACKServiceController) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(cr, FinalizerName) {
		return ctrl.Result{}, nil
	}

	baseName := render.ResourceName(cr.Spec.Service)
	cmName := render.ConfigMapName(cr.Spec.Service)

	targetNS := r.targetNamespace()
	staleSM := &unstructured.Unstructured{}
	staleSM.SetGroupVersionKind(render.ServiceMonitorGVK)
	staleSM.SetName(baseName)
	staleSM.SetNamespace(targetNS)
	if err := r.Delete(ctx, staleSM); err != nil && !apierrors.IsNotFound(err) && !apimeta.IsNoMatchError(err) {
		return ctrl.Result{}, err
	}

	toDelete := []client.Object{
		&policyv1.PodDisruptionBudget{Name: baseName, Namespace: targetNS},
		&corev1.Service{Name: render.MetricsServiceName(cr.Spec.Service), Namespace: targetNS},
		&appsv1.Deployment{Name: baseName, Namespace: targetNS},
		&rbacv1.ClusterRoleBinding{Name: baseName},
		&rbacv1.ClusterRole{Name: baseName},
		&rbacv1.ClusterRole{Name: render.TenantEditorRoleName(cr.Spec.Service)},
		&rbacv1.ClusterRole{Name: render.TenantViewerRoleName(cr.Spec.Service)},
		&rbacv1.RoleBinding{Name: baseName, Namespace: targetNS},
		&rbacv1.Role{Name: baseName, Namespace: targetNS},
		&corev1.ConfigMap{Name: cmName, Namespace: targetNS},
		&corev1.ConfigMap{Name: render.TrustedCAConfigMapName(cr.Spec.Service), Namespace: targetNS},
		&corev1.ServiceAccount{Name: baseName, Namespace: targetNS},
	}
	for _, obj := range toDelete {
		if err := r.Delete(ctx, obj); err != nil && !apierrors.IsNotFound(err) {
			return ctrl.Result{}, err
		}
	}

	controllerutil.RemoveFinalizer(cr, FinalizerName)
	if err := r.Update(ctx, cr); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}

func setCondition(cr *ackv1alpha1.ACKServiceController, condType string, status metav1.ConditionStatus, reason, message string) {
	apimeta.SetStatusCondition(&cr.Status.Conditions, metav1.Condition{
		Type:               condType,
		Status:             status,
		ObservedGeneration: cr.Generation,
		Reason:             reason,
		Message:            message,
	})
}

// SetupWithManager sets up the controller with the Manager.
func (r *ACKServiceControllerReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&ackv1alpha1.ACKServiceController{}).
		Owns(&appsv1.Deployment{}).
		Owns(&corev1.Service{}).
		Owns(&policyv1.PodDisruptionBudget{}).
		Owns(&corev1.ServiceAccount{}).
		Owns(&corev1.ConfigMap{}).
		Owns(&rbacv1.Role{}).
		Owns(&rbacv1.RoleBinding{}).
		Owns(&rbacv1.ClusterRole{}).
		Owns(&rbacv1.ClusterRoleBinding{}).
		Named("ackservicecontroller").
		Complete(r)
}
