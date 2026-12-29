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

package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// ActivationMode controls whether a managed ACK service controller should run.
// +kubebuilder:validation:Enum=Staged;Active
type ActivationMode string

const (
	// ActivationModeStaged reconciles configuration, RBAC, CRDs, and the child
	// Deployment at zero replicas without starting a controller Pod.
	ActivationModeStaged ActivationMode = "Staged"
	// ActivationModeActive requests one running controller replica once overlap
	// checks confirm no standalone ACK installation owns this service.
	ActivationModeActive ActivationMode = "Active"
)

// CRDManagementMode controls whether the umbrella operator applies pinned ACK
// CRDs from its lockfile via Server-Side Apply.
// +kubebuilder:validation:Enum=Apply;None
type CRDManagementMode string

const (
	// CRDManagementModeApply installs and upgrades the service's pinned CRDs and
	// shared ACK CRDs via Server-Side Apply. CRDs are never deleted on disable or uninstall.
	CRDManagementModeApply CRDManagementMode = "Apply"
	// CRDManagementModeNone leaves CRD installation and upgrades to an external authority.
	CRDManagementModeNone CRDManagementMode = "None"
)

// ControllerPhase summarizes the observed lifecycle state of a managed ACK service controller.
// +kubebuilder:validation:Enum=Staged;Blocked;Starting;Active;Stopping;Error
type ControllerPhase string

const (
	ControllerPhaseStaged   ControllerPhase = "Staged"
	ControllerPhaseBlocked  ControllerPhase = "Blocked"
	ControllerPhaseStarting ControllerPhase = "Starting"
	ControllerPhaseActive   ControllerPhase = "Active"
	ControllerPhaseStopping ControllerPhase = "Stopping"
	ControllerPhaseError    ControllerPhase = "Error"
)

// Standard condition types for ACKServiceController.
const (
	ConditionReady               = "Ready"
	ConditionOverlapClear        = "OverlapClear"
	ConditionCRDsSynced          = "CRDsSynced"
	ConditionDeploymentAvailable = "DeploymentAvailable"
)

// IAMConfig specifies the pre-provisioned AWS IAM role bound to this service's
// dedicated Kubernetes ServiceAccount via IRSA / STS Web Identity.
type IAMConfig struct {
	// roleARN is the AWS IAM role ARN assumed exclusively by this service's controller.
	// The umbrella operator never creates or modifies IAM roles.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Pattern=`^arn:aws(-cn|-us-gov)?:iam::[0-9]{12}:role/[A-Za-z0-9+=,.@_/-]+$`
	RoleARN string `json:"roleARN"`

	// audience is the projected ServiceAccount token audience used for STS AssumeRoleWithWebIdentity.
	// Explicitly set to sts.amazonaws.com by default so OpenShift/ROSA does not project "openshift".
	// +kubebuilder:default="sts.amazonaws.com"
	// +kubebuilder:validation:MinLength=1
	// +optional
	Audience string `json:"audience,omitempty"`
}

// CRDManagementSpec configures how the umbrella manages the service's ACK CRDs.
type CRDManagementSpec struct {
	// mode selects whether the umbrella applies/upgrades pinned CRDs via Server-Side Apply.
	// Disabling or deleting an ACKServiceController never deletes CRDs or application CRs.
	// +kubebuilder:default="Apply"
	// +optional
	Mode CRDManagementMode `json:"mode,omitempty"`
}

// WorkloadConfig carries optional tuning and ACK runtime flags for the child controller Deployment.
type WorkloadConfig struct {
	// nodeSelector constrains scheduling of the child controller Pod.
	// +optional
	NodeSelector map[string]string `json:"nodeSelector,omitempty"`

	// resources overrides container CPU/memory requests and limits.
	// +optional
	Resources *corev1.ResourceRequirements `json:"resources,omitempty"`

	// logLevel sets ACK_LOG_LEVEL (e.g. debug, info, warn, error).
	// +kubebuilder:default="info"
	// +kubebuilder:validation:Enum=debug;info;warn;error
	// +optional
	LogLevel string `json:"logLevel,omitempty"`

	// enableCARM toggles Cross Account Resource Management (--enable-carm).
	// +kubebuilder:default=false
	// +optional
	EnableCARM bool `json:"enableCARM,omitempty"`

	// enableLeaderElection toggles controller leader election (--enable-leader-election).
	// +kubebuilder:default=false
	// +optional
	EnableLeaderElection bool `json:"enableLeaderElection,omitempty"`

	// resourceTags sets ACK_RESOURCE_TAGS applied by the controller to created AWS resources.
	// +optional
	ResourceTags string `json:"resourceTags,omitempty"`

	// featureGates sets ACK FEATURE_GATES (for example "ResourceAdoption=false,ReadOnlyResources=false").
	// +optional
	FeatureGates string `json:"featureGates,omitempty"`

	// endpointURL optionally overrides AWS_ENDPOINT_URL.
	// +optional
	EndpointURL string `json:"endpointURL,omitempty"`
}

// ACKServiceControllerSpec defines the desired state of a managed ACK service controller.
type ACKServiceControllerSpec struct {
	// service is the short ACK service identifier from the operator's pinned lockfile (e.g. "s3", "sqs").
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Pattern=`^[a-z0-9-]+$`
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="service is immutable"
	Service string `json:"service"`

	// mode controls whether the child controller is held at zero replicas (Staged) or allowed to run (Active).
	// Defaults to Staged so administrators can verify RBAC, CRDs, and IAM before activating.
	// +kubebuilder:default="Staged"
	// +optional
	Mode ActivationMode `json:"mode,omitempty"`

	// region is the AWS region passed to the child ACK controller (e.g. "us-east-2").
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Pattern=`^[a-z]{2}(-[a-z]+)+-[0-9]+$`
	Region string `json:"region"`

	// watchNamespaces restricts which namespaces the child controller watches.
	// Empty means watch all namespaces.
	// +optional
	WatchNamespaces []string `json:"watchNamespaces,omitempty"`

	// iam configures the per-service AWS IAM role and projected token audience.
	// +kubebuilder:validation:Required
	IAM IAMConfig `json:"iam"`

	// crdManagement controls whether pinned upstream CRDs are applied via Server-Side Apply.
	// +optional
	CRDManagement CRDManagementSpec `json:"crdManagement,omitempty"`

	// workload holds optional scheduling, resource, and ACK controller runtime settings.
	// +optional
	Workload WorkloadConfig `json:"workload,omitempty"`
}

// ACKServiceControllerStatus defines the observed state of ACKServiceController.
type ACKServiceControllerStatus struct {
	// observedGeneration reflects the generation most recently reconciled.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// phase summarizes the current lifecycle state of the managed service controller.
	// +optional
	Phase ControllerPhase `json:"phase,omitempty"`

	// resolvedVersion is the pinned upstream ACK controller version from the lockfile.
	// +optional
	ResolvedVersion string `json:"resolvedVersion,omitempty"`

	// resolvedImage is the exact digest-pinned container image used for the child Deployment.
	// +optional
	ResolvedImage string `json:"resolvedImage,omitempty"`

	// serviceAccountName is the dedicated Kubernetes ServiceAccount bound to this service.
	// +optional
	ServiceAccountName string `json:"serviceAccountName,omitempty"`

	// appliedCRDs lists the CRD names applied or verified by this operator.
	// +optional
	AppliedCRDs []string `json:"appliedCRDs,omitempty"`

	// blockingReason explains why an Active controller is currently held at zero replicas.
	// +optional
	BlockingReason string `json:"blockingReason,omitempty"`

	// conditions represent detailed observations of the controller's state.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster,shortName=acksvc
// +kubebuilder:printcolumn:name="Service",type="string",JSONPath=".spec.service"
// +kubebuilder:printcolumn:name="Mode",type="string",JSONPath=".spec.mode"
// +kubebuilder:printcolumn:name="Phase",type="string",JSONPath=".status.phase"
// +kubebuilder:printcolumn:name="Version",type="string",JSONPath=".status.resolvedVersion"
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"

// ACKServiceController registers and manages an independent upstream ACK service controller
// with its own Deployment, ServiceAccount, RBAC, and AWS IAM role.
type ACKServiceController struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata.
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec defines the desired state of ACKServiceController.
	// +required
	Spec ACKServiceControllerSpec `json:"spec"`

	// status defines the observed state of ACKServiceController.
	// +optional
	Status ACKServiceControllerStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// ACKServiceControllerList contains a list of ACKServiceController.
type ACKServiceControllerList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []ACKServiceController `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &ACKServiceController{}, &ACKServiceControllerList{})
		return nil
	})
}
