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

// FeatureState explicitly enables or disables an optional controller capability.
// +kubebuilder:validation:Enum=Enabled;Disabled
type FeatureState string

const (
	// FeatureStateEnabled enables the optional capability.
	FeatureStateEnabled FeatureState = "Enabled"
	// FeatureStateDisabled disables the optional capability.
	FeatureStateDisabled FeatureState = "Disabled"
)

// LogLevel controls ACK service controller log verbosity.
// +kubebuilder:validation:Enum=debug;info;warn;error
type LogLevel string

const (
	LogLevelDebug LogLevel = "debug"
	LogLevelInfo  LogLevel = "info"
	LogLevelWarn  LogLevel = "warn"
	LogLevelError LogLevel = "error"
)

// TopologySpreadPolicy controls how pod topology spread constraints handle
// clusters where a zone or host skew constraint cannot be satisfied.
// +kubebuilder:validation:Enum=ScheduleAnyway;DoNotSchedule
type TopologySpreadPolicy string

const (
	// TopologySpreadScheduleAnyway prefers spreading replicas across AWS availability
	// zones and hosts without blocking scheduling on single-AZ or small clusters.
	TopologySpreadScheduleAnyway TopologySpreadPolicy = "ScheduleAnyway"
	// TopologySpreadDoNotSchedule strictly enforces zone and host skew constraints.
	TopologySpreadDoNotSchedule TopologySpreadPolicy = "DoNotSchedule"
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
	// +required
	// +kubebuilder:validation:MinLength=20
	// +kubebuilder:validation:MaxLength=2048
	// +kubebuilder:validation:XValidation:rule="self.matches('^arn:aws(-cn|-us-gov)?:iam::[0-9]{12}:role/[A-Za-z0-9+=,.@_/-]+$')",message="roleARN must be a valid AWS IAM role ARN"
	RoleARN string `json:"roleARN,omitempty"`

	// audience is the projected ServiceAccount token audience used for STS AssumeRoleWithWebIdentity.
	// Explicitly set to sts.amazonaws.com by default so OpenShift/ROSA does not project "openshift".
	// +optional
	// +default="sts.amazonaws.com"
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=256
	Audience string `json:"audience,omitempty"`
}

// CRDManagementSpec configures how the umbrella manages the service's ACK CRDs.
type CRDManagementSpec struct {
	// mode selects whether the umbrella applies/upgrades pinned CRDs via Server-Side Apply.
	// Disabling or deleting an ACKServiceController never deletes CRDs or application CRs.
	// +optional
	// +default="Apply"
	Mode CRDManagementMode `json:"mode,omitempty"`
}

// ProxyConfig specifies HTTP/HTTPS proxy environment variables for the child ACK controller.
// Non-empty fields override any proxy settings inherited from the manager's environment.
// +kubebuilder:validation:MinProperties=1
type ProxyConfig struct {
	// httpProxy sets HTTP_PROXY on the child controller container.
	// +optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=2048
	HTTPProxy string `json:"httpProxy,omitempty"`

	// httpsProxy sets HTTPS_PROXY on the child controller container.
	// +optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=2048
	HTTPSProxy string `json:"httpsProxy,omitempty"`

	// noProxy sets NO_PROXY on the child controller container.
	// +optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=4096
	NoProxy string `json:"noProxy,omitempty"`
}

// TrustedCABundleConfig mounts a custom or OpenShift-injected CA certificate bundle
// into the child ACK controller container and sets AWS_CA_BUNDLE and SSL_CERT_FILE.
// +kubebuilder:validation:MinProperties=1
// +kubebuilder:validation:XValidation:rule="!(has(self.injectOpenShiftTrustedCA) && self.injectOpenShiftTrustedCA == 'Enabled' && has(self.configMapName))",message="injectOpenShiftTrustedCA and configMapName are mutually exclusive"
type TrustedCABundleConfig struct {
	// injectOpenShiftTrustedCA creates a managed ConfigMap in ack-system labeled
	// config.openshift.io/inject-trusted-cabundle=true so OpenShift automatically
	// populates and rotates the cluster's trusted CA bundle (ca-bundle.crt).
	// +optional
	// +default="Disabled"
	InjectOpenShiftTrustedCA FeatureState `json:"injectOpenShiftTrustedCA,omitempty"`

	// configMapName references a pre-existing ConfigMap in ack-system containing a PEM CA bundle.
	// +optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	ConfigMapName string `json:"configMapName,omitempty"`

	// key is the ConfigMap data key containing the PEM CA bundle.
	// +optional
	// +default="ca-bundle.crt"
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Key string `json:"key,omitempty"`
}

// MetricsConfig configures Prometheus observability resources for the child ACK controller.
// +kubebuilder:validation:MinProperties=1
type MetricsConfig struct {
	// serviceMonitor creates a monitoring.coreos.com/v1 ServiceMonitor in ack-system
	// targeting the managed controller's metrics Service (gracefully skipped if the
	// Prometheus Operator ServiceMonitor CRD is not installed).
	// +optional
	// +default="Disabled"
	ServiceMonitor FeatureState `json:"serviceMonitor,omitempty"`
}

// WorkloadConfig carries optional tuning and ACK runtime flags for the child controller Deployment.
// +kubebuilder:validation:XValidation:rule="!has(self.replicas) || self.replicas <= 1 || (has(self.leaderElection) && self.leaderElection == 'Enabled')",message="workload.leaderElection must be Enabled when workload.replicas > 1"
type WorkloadConfig struct {
	// replicas sets the desired child controller replica count when spec.mode is Active.
	// Setting replicas to 2 (with leaderElection: Enabled) runs active/standby high availability
	// across AWS availability zones with a PodDisruptionBudget (minAvailable: 1).
	// +optional
	// +default=1
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=3
	Replicas int32 `json:"replicas,omitempty"`

	// topologySpreadPolicy controls whenUnsatisfiable on the zone and host topologySpreadConstraints
	// rendered whenever replicas > 1 (ScheduleAnyway or DoNotSchedule).
	// +optional
	// +default="ScheduleAnyway"
	TopologySpreadPolicy TopologySpreadPolicy `json:"topologySpreadPolicy,omitempty"`

	// nodeSelector constrains scheduling of the child controller Pod.
	// +optional
	// +kubebuilder:validation:MinProperties=1
	// +kubebuilder:validation:MaxProperties=32
	NodeSelector map[string]string `json:"nodeSelector,omitempty"`

	// tolerations allow scheduling the child controller Pod onto tainted nodes
	// (for example OpenShift infra nodes).
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=32
	Tolerations []corev1.Toleration `json:"tolerations,omitempty"`

	// affinity sets Pod node/pod affinity and anti-affinity rules for the child controller.
	// +optional
	Affinity *corev1.Affinity `json:"affinity,omitempty"`

	// priorityClassName assigns a Kubernetes PriorityClass to the child controller Pod.
	// +optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	PriorityClassName string `json:"priorityClassName,omitempty"`

	// podAnnotations adds extra annotations to the child controller Pod template.
	// Reserved operator annotations (openshift.io/required-scc, ack.cuppett.dev/config-hash)
	// are always preserved by the operator.
	// +optional
	// +kubebuilder:validation:MinProperties=1
	// +kubebuilder:validation:MaxProperties=32
	PodAnnotations map[string]string `json:"podAnnotations,omitempty"`

	// podLabels adds extra labels to the child controller Pod template.
	// Reserved operator selector labels are always preserved by the operator.
	// +optional
	// +kubebuilder:validation:MinProperties=1
	// +kubebuilder:validation:MaxProperties=32
	PodLabels map[string]string `json:"podLabels,omitempty"`

	// maxConcurrentSyncs sets RECONCILE_DEFAULT_MAX_CONCURRENT_SYNCS for the child ACK controller.
	// +optional
	// +default=1
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=32
	MaxConcurrentSyncs int32 `json:"maxConcurrentSyncs,omitempty"`

	// resources overrides container CPU/memory requests and limits.
	// +optional
	Resources *corev1.ResourceRequirements `json:"resources,omitempty"`

	// logLevel sets ACK_LOG_LEVEL (debug, info, warn, error).
	// +optional
	// +default="info"
	LogLevel LogLevel `json:"logLevel,omitempty"`

	// carm controls Cross Account Resource Management (--enable-carm).
	// +optional
	// +default="Disabled"
	CARM FeatureState `json:"carm,omitempty"`

	// leaderElection controls child controller leader election (--enable-leader-election).
	// +optional
	// +default="Disabled"
	LeaderElection FeatureState `json:"leaderElection,omitempty"`

	// resourceTags sets ACK_RESOURCE_TAGS applied by the controller to created AWS resources.
	// +optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=1024
	ResourceTags string `json:"resourceTags,omitempty"`

	// featureGates sets ACK FEATURE_GATES (for example "ResourceAdoption=false,ReadOnlyResources=false").
	// +optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=512
	FeatureGates string `json:"featureGates,omitempty"`

	// endpointURL optionally overrides AWS_ENDPOINT_URL.
	// +optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=512
	EndpointURL string `json:"endpointURL,omitempty"`

	// proxy overrides HTTP_PROXY, HTTPS_PROXY, and NO_PROXY inherited from the manager environment.
	// +optional
	Proxy ProxyConfig `json:"proxy,omitzero"`

	// trustedCABundle mounts a corporate or OpenShift-injected CA bundle into the child controller.
	// +optional
	TrustedCABundle TrustedCABundleConfig `json:"trustedCABundle,omitzero"`

	// metrics configures optional Prometheus ServiceMonitor creation for the child controller.
	// +optional
	Metrics MetricsConfig `json:"metrics,omitzero"`
}

// ACKServiceControllerSpec defines the desired state of a managed ACK service controller.
type ACKServiceControllerSpec struct {
	// service is the short ACK service identifier from the operator's pinned lockfile (e.g. "s3", "sqs").
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:XValidation:rule="self.matches('^[a-z0-9-]+$')",message="service must contain only lowercase ASCII letters, digits, and hyphens"
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="service is immutable"
	Service string `json:"service,omitempty"`

	// mode controls whether the child controller is held at zero replicas (Staged) or allowed to run (Active).
	// Defaults to Staged so administrators can verify RBAC, CRDs, and IAM before activating.
	// +optional
	// +default="Staged"
	Mode ActivationMode `json:"mode,omitempty"`

	// region is the AWS region passed to the child ACK controller (e.g. "us-east-2").
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=64
	// +kubebuilder:validation:XValidation:rule="self.matches('^[a-z]{2}(-[a-z]+)+-[0-9]+$')",message="region must be a valid AWS region identifier (e.g. us-east-2)"
	Region string `json:"region,omitempty"`

	// watchNamespaces restricts which namespaces the child controller watches.
	// Empty means watch all namespaces.
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=256
	// +kubebuilder:validation:items:MinLength=1
	// +kubebuilder:validation:items:MaxLength=63
	WatchNamespaces []string `json:"watchNamespaces,omitempty"`

	// iam configures the per-service AWS IAM role and projected token audience.
	// +required
	IAM IAMConfig `json:"iam,omitzero"`

	// crdManagement controls whether pinned upstream CRDs are applied via Server-Side Apply.
	// +optional
	CRDManagement *CRDManagementSpec `json:"crdManagement,omitempty"`

	// workload holds optional scheduling, resource, and ACK controller runtime settings.
	// +optional
	Workload *WorkloadConfig `json:"workload,omitempty"`
}

// ACKServiceControllerStatus defines the observed state of ACKServiceController.
type ACKServiceControllerStatus struct {
	// conditions represent detailed observations of the controller's state.
	// +optional
	// +listType=map
	// +listMapKey=type
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=16
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// observedGeneration reflects the generation most recently reconciled.
	// +optional
	// +kubebuilder:validation:Minimum=1
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// resolvedVersion is the pinned upstream ACK controller version from the lockfile.
	// +optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=64
	ResolvedVersion string `json:"resolvedVersion,omitempty"`

	// resolvedImage is the exact digest-pinned container image used for the child Deployment.
	// +optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=512
	ResolvedImage string `json:"resolvedImage,omitempty"`

	// serviceAccountName is the dedicated Kubernetes ServiceAccount bound to this service.
	// +optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	ServiceAccountName string `json:"serviceAccountName,omitempty"`

	// appliedCRDs lists the CRD names applied or verified by this operator.
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=128
	// +kubebuilder:validation:items:MinLength=1
	// +kubebuilder:validation:items:MaxLength=253
	AppliedCRDs []string `json:"appliedCRDs,omitempty"`

	// blockingReason explains why an Active controller is currently held at zero replicas.
	// +optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=1024
	BlockingReason string `json:"blockingReason,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster,shortName=acksvc
// +kubebuilder:printcolumn:name="Service",type="string",JSONPath=".spec.service"
// +kubebuilder:printcolumn:name="Mode",type="string",JSONPath=".spec.mode"
// +kubebuilder:printcolumn:name="Ready",type="string",JSONPath=".status.conditions[?(@.type=='Ready')].status"
// +kubebuilder:printcolumn:name="Reason",type="string",JSONPath=".status.conditions[?(@.type=='Ready')].reason"
// +kubebuilder:printcolumn:name="Version",type="string",JSONPath=".status.resolvedVersion"
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"

// ACKServiceController registers and manages an independent upstream ACK service controller
// with its own Deployment, ServiceAccount, RBAC, and AWS IAM role.
type ACKServiceController struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata.
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty,omitzero"`

	// spec defines the desired state of ACKServiceController.
	// +required
	Spec ACKServiceControllerSpec `json:"spec,omitzero"`

	// status defines the observed state of ACKServiceController.
	// +optional
	Status ACKServiceControllerStatus `json:"status,omitempty,omitzero"`
}

// +kubebuilder:object:root=true

// ACKServiceControllerList contains a list of ACKServiceController.
type ACKServiceControllerList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty,omitzero"`
	Items           []ACKServiceController `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &ACKServiceController{}, &ACKServiceControllerList{})
		return nil
	})
}
