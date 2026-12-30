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
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/intstr"

	ackv1alpha1 "github.com/cuppett/ack-service-operator/api/v1alpha1"
	"github.com/cuppett/ack-service-operator/internal/lockfile"
	"github.com/cuppett/ack-service-operator/internal/overlap"
)

const (
	ManagedByValue       = "ack-service-operator"
	ServiceLabel         = "ack.cuppett.dev/service"
	InstanceLabel        = "ack.cuppett.dev/controller"
	ConfigHashAnnotation = "ack.cuppett.dev/config-hash"
	OpenShiftInjectCALbl = "config.openshift.io/inject-trusted-cabundle"
	DefaultAudience      = "sts.amazonaws.com"
	DefaultLogLevel      = "info"
	DefaultFeatureGt     = "ResourceAdoption=false,ReadOnlyResources=false"
	DefaultCABundleKey   = "ca-bundle.crt"
	caMountPath          = "/etc/pki/ca-trust/extracted/pem"
	caBundleFile         = caMountPath + "/tls-ca-bundle.pem"
	webIDTokenMountPath  = "/var/run/secrets/ack.cuppett.dev/serviceaccount"
	webIDTokenFile       = webIDTokenMountPath + "/token"
	staticCredsMountPath = "/var/run/secrets/ack.cuppett.dev/aws-credentials"
	staticCredsFile      = staticCredsMountPath + "/credentials"
	defaultSPIFFEDriver  = "csi.spiffe.io"
	defaultSPIFFEMount   = "/run/spire/tokens"
	defaultSPIFFESocket  = "/run/spire/sockets/agent.sock"
	defaultRolesAnyPort  = int32(9911)
	defaultStaticKey     = "credentials"
	defaultStaticProfile = "default"
	spiffeVolumeName     = "spiffe-workload-api"

	ackSharedAPIGroup = "services.k8s.aws"
	verbGet           = "get"
	metricsPortName   = "http"
)

// ProxyEnv carries proxy settings inherited from the manager pod's environment.
type ProxyEnv struct {
	HTTPProxy  string
	HTTPSProxy string
	NoProxy    string
}

// Options carries manager-level runtime inputs for child manifest rendering.
type Options struct {
	InheritedProxy ProxyEnv
}

// Bundle holds all Kubernetes objects managed for one ACKServiceController instance.
type Bundle struct {
	ServiceAccount          *corev1.ServiceAccount
	ConfigMap               *corev1.ConfigMap
	TrustedCAConfigMap      *corev1.ConfigMap
	Role                    *rbacv1.Role
	RoleBinding             *rbacv1.RoleBinding
	ClusterRole             *rbacv1.ClusterRole
	ClusterRoleBinding      *rbacv1.ClusterRoleBinding
	TenantEditorClusterRole *rbacv1.ClusterRole
	TenantViewerClusterRole *rbacv1.ClusterRole
	Deployment              *appsv1.Deployment
	MetricsService          *corev1.Service
	ServiceMonitor          *unstructured.Unstructured
	PodDisruptionBudget     *policyv1.PodDisruptionBudget
}

// ServiceMonitorGVK identifies Prometheus Operator's ServiceMonitor resource without
// adding a heavy Go module dependency.
var ServiceMonitorGVK = schema.GroupVersionKind{
	Group:   "monitoring.coreos.com",
	Version: "v1",
	Kind:    "ServiceMonitor",
}

// MetricsServiceName returns the deterministic ClusterIP metrics Service name for a service.
func MetricsServiceName(service string) string {
	return fmt.Sprintf("ack-%s-managed-metrics", service)
}

// TrustedCAConfigMapName returns the deterministic ConfigMap name for an
// OpenShift-injected trusted CA bundle belonging to a managed service.
func TrustedCAConfigMapName(service string) string {
	return fmt.Sprintf("ack-%s-managed-trusted-ca", service)
}

// ResourceName returns the deterministic base name for managed child resources of a service.
func ResourceName(service string) string {
	return fmt.Sprintf("ack-%s-managed", service)
}

// TenantEditorRoleName returns the opt-in per-service tenant editor ClusterRole name.
func TenantEditorRoleName(service string) string {
	return fmt.Sprintf("ack-%s-editor", service)
}

// TenantViewerRoleName returns the opt-in per-service tenant viewer ClusterRole name.
func TenantViewerRoleName(service string) string {
	return fmt.Sprintf("ack-%s-viewer", service)
}

// ConfigMapName returns the deterministic ConfigMap name for a managed service.
func ConfigMapName(service string) string {
	return fmt.Sprintf("ack-%s-managed-config", service)
}

// Labels returns the standard identifying labels for all umbrella-managed child objects.
func Labels(cr *ackv1alpha1.ACKServiceController) map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":       ResourceName(cr.Spec.Service),
		"app.kubernetes.io/instance":   cr.Name,
		"app.kubernetes.io/part-of":    "ack-service-operator",
		"app.kubernetes.io/managed-by": ManagedByValue,
		overlap.ManagedByLabel:         ManagedByValue,
		ServiceLabel:                   cr.Spec.Service,
		InstanceLabel:                  cr.Name,
	}
}

// ForController renders all child Kubernetes manifests for a single ACKServiceController
// using default manager options.
func ForController(
	cr *ackv1alpha1.ACKServiceController,
	entry lockfile.ServiceEntry,
	namespace string,
	replicas int32,
) *Bundle {
	return ForControllerWithOptions(cr, entry, namespace, replicas, Options{})
}

// ForControllerWithOptions renders all child Kubernetes manifests for a single
// ACKServiceController with explicit manager-level options (such as inherited proxy env).
// replicas MUST be 0 whenever mode is Staged or overlap detection reports Blocked.
func ForControllerWithOptions(
	cr *ackv1alpha1.ACKServiceController,
	entry lockfile.ServiceEntry,
	namespace string,
	replicas int32,
	opts Options,
) *Bundle {
	baseName := ResourceName(cr.Spec.Service)
	cmName := ConfigMapName(cr.Spec.Service)
	labels := Labels(cr)

	audience := cr.Spec.IAM.Audience
	if audience == "" {
		audience = DefaultAudience
	}

	saAnnotations := map[string]string{}
	authType := cr.Spec.IAM.AuthType
	if authType == "" {
		authType = ackv1alpha1.IAMAuthTypeWebIdentity
	}
	if authType == ackv1alpha1.IAMAuthTypeWebIdentity && cr.Spec.IAM.RoleARN != "" {
		saAnnotations["eks.amazonaws.com/role-arn"] = cr.Spec.IAM.RoleARN
		saAnnotations["eks.amazonaws.com/audience"] = audience
	}
	if len(saAnnotations) == 0 {
		saAnnotations = nil
	}

	sa := &corev1.ServiceAccount{
		Name:        baseName,
		Namespace:   namespace,
		Labels:      copyMap(labels),
		Annotations: saAnnotations,
	}

	var workload ackv1alpha1.WorkloadConfig
	if cr.Spec.Workload != nil {
		workload = *cr.Spec.Workload
	}
	logLevel := string(workload.LogLevel)
	if logLevel == "" {
		logLevel = DefaultLogLevel
	}
	featureGates := workload.FeatureGates
	if featureGates == "" {
		featureGates = DefaultFeatureGt
	}
	watchNS := strings.Join(cr.Spec.WatchNamespaces, ",")

	maxConcurrentSyncs := max(workload.MaxConcurrentSyncs, 1)

	cmData := map[string]string{
		"AWS_REGION":                             cr.Spec.Region,
		"AWS_ENDPOINT_URL":                       workload.EndpointURL,
		"ACK_ENABLE_DEVELOPMENT_LOGGING":         "false",
		"ACK_LOG_LEVEL":                          logLevel,
		"ACK_RESOURCE_TAGS":                      workload.ResourceTags,
		"ACK_WATCH_NAMESPACE":                    watchNS,
		"ENABLE_LEADER_ELECTION":                 strconv.FormatBool(workload.LeaderElection == ackv1alpha1.FeatureStateEnabled),
		"LEADER_ELECTION_NAMESPACE":              namespace,
		"RECONCILE_DEFAULT_MAX_CONCURRENT_SYNCS": strconv.Itoa(int(maxConcurrentSyncs)),
		"FEATURE_GATES":                          featureGates,
		"ENABLE_CARM":                            strconv.FormatBool(workload.CARM == ackv1alpha1.FeatureStateEnabled),
		"LAZY_BIND_RECONCILERS":                  "false",
		"LAZY_BIND_RETRY_INTERVAL":               "10s",
	}

	cm := &corev1.ConfigMap{
		Name:      cmName,
		Namespace: namespace,
		Labels:    copyMap(labels),
		Data:      cmData,
	}

	role := &rbacv1.Role{
		Name:      baseName,
		Namespace: namespace,
		Labels:    copyMap(labels),
		Rules:     deepCopyRules(entry.NamespaceRules),
	}

	roleBinding := &rbacv1.RoleBinding{
		Name:      baseName,
		Namespace: namespace,
		Labels:    copyMap(labels),
		RoleRef: rbacv1.RoleRef{
			APIGroup: rbacv1.GroupName,
			Kind:     "Role",
			Name:     baseName,
		},
		Subjects: []rbacv1.Subject{
			{
				Kind:      rbacv1.ServiceAccountKind,
				Name:      baseName,
				Namespace: namespace,
			},
		},
	}

	clusterRole := &rbacv1.ClusterRole{
		Name:   baseName,
		Labels: copyMap(labels),
		Rules:  deepCopyRules(entry.ClusterRules),
	}

	clusterRoleBinding := &rbacv1.ClusterRoleBinding{
		Name:   baseName,
		Labels: copyMap(labels),
		RoleRef: rbacv1.RoleRef{
			APIGroup: rbacv1.GroupName,
			Kind:     "ClusterRole",
			Name:     baseName,
		},
		Subjects: []rbacv1.Subject{
			{
				Kind:      rbacv1.ServiceAccountKind,
				Name:      baseName,
				Namespace: namespace,
			},
		},
	}

	env := make([]corev1.EnvVar, 0, len(cmData)+2)
	env = append(env, corev1.EnvVar{
		Name: "ACK_SYSTEM_NAMESPACE",
		ValueFrom: &corev1.EnvVarSource{
			FieldRef: &corev1.ObjectFieldSelector{
				FieldPath: "metadata.namespace",
			},
		},
	})
	keys := make([]string, 0, len(cmData))
	for k := range cmData {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		env = append(env, corev1.EnvVar{
			Name: k,
			ValueFrom: &corev1.EnvVarSource{
				ConfigMapKeyRef: &corev1.ConfigMapKeySelector{
					Name: cmName,
					Key:  k,
				},
			},
		})
	}
	// Block IMDS fallback so the controller can only authenticate via its dedicated STS role.
	env = append(env, corev1.EnvVar{
		Name:  "AWS_EC2_METADATA_DISABLED",
		Value: "true",
	})

	effectiveProxy := resolveProxy(opts.InheritedProxy, workload.Proxy)
	env = appendProxyEnv(env, effectiveProxy)

	trustedCACM, caVolumes, caMounts, caEnv := resolveTrustedCA(cr.Spec.Service, namespace, labels, workload.TrustedCABundle)
	env = append(env, caEnv...)

	iamEnv, iamVolumes, iamMounts, sidecarContainers := resolveIAMAuth(cr.Spec.IAM, audience)
	env = append(env, iamEnv...)

	podVolumes := append(caVolumes, iamVolumes...)
	containerMounts := append(caMounts, iamMounts...)

	hashInputs := copyMap(cmData)
	hashInputs["HTTP_PROXY"] = effectiveProxy.HTTPProxy
	hashInputs["HTTPS_PROXY"] = effectiveProxy.HTTPSProxy
	hashInputs["NO_PROXY"] = effectiveProxy.NoProxy
	hashInputs["IAM_AUTH_TYPE"] = string(authType)
	hashInputs["IAM_ROLE_ARN"] = cr.Spec.IAM.RoleARN

	resources := defaultResources()
	if workload.Resources != nil {
		resources = *workload.Resources.DeepCopy()
	}

	runAsNonRoot := true
	allowPrivEsc := false
	privileged := false
	selectorLabels := map[string]string{
		ServiceLabel:           cr.Spec.Service,
		overlap.ManagedByLabel: ManagedByValue,
	}

	strategy := appsv1.DeploymentStrategy{
		Type: appsv1.RecreateDeploymentStrategyType,
	}
	if replicas > 1 || workload.LeaderElection == ackv1alpha1.FeatureStateEnabled {
		maxSurge := intstr.FromInt32(1)
		maxUnavail := intstr.FromInt32(0)
		strategy = appsv1.DeploymentStrategy{
			Type: appsv1.RollingUpdateDeploymentStrategyType,
			RollingUpdate: &appsv1.RollingUpdateDeployment{
				MaxSurge:       &maxSurge,
				MaxUnavailable: &maxUnavail,
			},
		}
	}

	var spreadConstraints []corev1.TopologySpreadConstraint
	var pdb *policyv1.PodDisruptionBudget
	if replicas > 1 {
		whenUnsatisfiable := corev1.ScheduleAnyway
		if workload.TopologySpreadPolicy == ackv1alpha1.TopologySpreadDoNotSchedule {
			whenUnsatisfiable = corev1.DoNotSchedule
		}
		spreadSelector := &metav1.LabelSelector{MatchLabels: copyMap(selectorLabels)}
		spreadConstraints = []corev1.TopologySpreadConstraint{
			{
				MaxSkew:           1,
				TopologyKey:       corev1.LabelTopologyZone,
				WhenUnsatisfiable: whenUnsatisfiable,
				LabelSelector:     spreadSelector.DeepCopy(),
			},
			{
				MaxSkew:           1,
				TopologyKey:       corev1.LabelHostname,
				WhenUnsatisfiable: whenUnsatisfiable,
				LabelSelector:     spreadSelector.DeepCopy(),
			},
		}
		minAvailable := intstr.FromInt32(1)
		pdb = &policyv1.PodDisruptionBudget{
			Name:      baseName,
			Namespace: namespace,
			Labels:    copyMap(labels),
			Spec: policyv1.PodDisruptionBudgetSpec{
				MinAvailable: &minAvailable,
				Selector:     spreadSelector.DeepCopy(),
			},
		}
	}

	podLabels := make(map[string]string, len(workload.PodLabels)+len(labels))
	maps.Copy(podLabels, workload.PodLabels)
	maps.Copy(podLabels, labels)

	podAnnotations := make(map[string]string, len(workload.PodAnnotations)+2)
	maps.Copy(podAnnotations, workload.PodAnnotations)
	podAnnotations["openshift.io/required-scc"] = "restricted-v2"
	podAnnotations[ConfigHashAnnotation] = configDataHash(hashInputs)

	var tolerations []corev1.Toleration
	if len(workload.Tolerations) > 0 {
		tolerations = make([]corev1.Toleration, len(workload.Tolerations))
		for i := range workload.Tolerations {
			tolerations[i] = *workload.Tolerations[i].DeepCopy()
		}
	}
	var affinity *corev1.Affinity
	if workload.Affinity != nil {
		affinity = workload.Affinity.DeepCopy()
	}

	effectiveImage := entry.Image
	if cr.Spec.ImageOverride != "" {
		effectiveImage = cr.Spec.ImageOverride
	}

	dep := &appsv1.Deployment{
		Name:      baseName,
		Namespace: namespace,
		Labels:    copyMap(labels),
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Strategy: strategy,
			Selector: &metav1.LabelSelector{
				MatchLabels: copyMap(selectorLabels),
			},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels:      podLabels,
					Annotations: podAnnotations,
				},
				Spec: corev1.PodSpec{
					ServiceAccountName:        baseName,
					NodeSelector:              copyMap(workload.NodeSelector),
					Tolerations:               tolerations,
					Affinity:                  affinity,
					PriorityClassName:         workload.PriorityClassName,
					TopologySpreadConstraints: spreadConstraints,
					Volumes:                   podVolumes,
					SecurityContext: &corev1.PodSecurityContext{
						RunAsNonRoot: &runAsNonRoot,
						SeccompProfile: &corev1.SeccompProfile{
							Type: corev1.SeccompProfileTypeRuntimeDefault,
						},
					},
					Containers: append([]corev1.Container{
						{
							Name:    "controller",
							Image:   effectiveImage,
							Command: []string{"./bin/controller"},
							Args: []string{
								"--aws-region", "$(AWS_REGION)",
								"--aws-endpoint-url", "$(AWS_ENDPOINT_URL)",
								"--enable-development-logging=$(ACK_ENABLE_DEVELOPMENT_LOGGING)",
								"--log-level", "$(ACK_LOG_LEVEL)",
								"--resource-tags", "$(ACK_RESOURCE_TAGS)",
								"--watch-namespace", "$(ACK_WATCH_NAMESPACE)",
								"--enable-leader-election=$(ENABLE_LEADER_ELECTION)",
								"--leader-election-namespace", "$(LEADER_ELECTION_NAMESPACE)",
								"--reconcile-default-max-concurrent-syncs", "$(RECONCILE_DEFAULT_MAX_CONCURRENT_SYNCS)",
								"--feature-gates", "$(FEATURE_GATES)",
								"--enable-carm=$(ENABLE_CARM)",
								"--lazy-bind-reconcilers=$(LAZY_BIND_RECONCILERS)",
								"--lazy-bind-retry-interval", "$(LAZY_BIND_RETRY_INTERVAL)",
							},
							Env:          env,
							VolumeMounts: containerMounts,
							Ports: []corev1.ContainerPort{
								{Name: metricsPortName, ContainerPort: 8080, Protocol: corev1.ProtocolTCP},
							},
							LivenessProbe: &corev1.Probe{
								HTTPGet: &corev1.HTTPGetAction{
									Path: "/healthz",
									Port: intstr.FromInt32(8081),
								},
								InitialDelaySeconds: 15,
								PeriodSeconds:       20,
							},
							ReadinessProbe: &corev1.Probe{
								HTTPGet: &corev1.HTTPGetAction{
									Path: "/readyz",
									Port: intstr.FromInt32(8081),
								},
								InitialDelaySeconds: 5,
								PeriodSeconds:       10,
							},
							Resources: resources,
							SecurityContext: &corev1.SecurityContext{
								AllowPrivilegeEscalation: &allowPrivEsc,
								Privileged:               &privileged,
								RunAsNonRoot:             &runAsNonRoot,
								Capabilities: &corev1.Capabilities{
									Drop: []corev1.Capability{"ALL"},
								},
							},
						},
					}, sidecarContainers...),
				},
			},
		},
	}

	metricsSvc := &corev1.Service{
		Name:      MetricsServiceName(cr.Spec.Service),
		Namespace: namespace,
		Labels:    copyMap(labels),
		Spec: corev1.ServiceSpec{
			Type:     corev1.ServiceTypeClusterIP,
			Selector: copyMap(selectorLabels),
			Ports: []corev1.ServicePort{
				{
					Name:       metricsPortName,
					Protocol:   corev1.ProtocolTCP,
					Port:       8080,
					TargetPort: intstr.FromString(metricsPortName),
				},
			},
		},
	}

	var serviceMonitor *unstructured.Unstructured
	if workload.Metrics.ServiceMonitor == ackv1alpha1.FeatureStateEnabled {
		sm := &unstructured.Unstructured{}
		sm.SetGroupVersionKind(ServiceMonitorGVK)
		sm.SetName(baseName)
		sm.SetNamespace(namespace)
		sm.SetLabels(copyMap(labels))
		sm.Object["spec"] = map[string]any{
			"selector": map[string]any{
				"matchLabels": map[string]any{
					ServiceLabel:           cr.Spec.Service,
					overlap.ManagedByLabel: ManagedByValue,
				},
			},
			"endpoints": []any{
				map[string]any{
					"port":     metricsPortName,
					"path":     "/metrics",
					"interval": "30s",
				},
			},
		}
		serviceMonitor = sm
	}

	tenantEditor, tenantViewer := renderTenantRoles(cr, entry, labels)

	return &Bundle{
		ServiceAccount:          sa,
		ConfigMap:               cm,
		TrustedCAConfigMap:      trustedCACM,
		Role:                    role,
		RoleBinding:             roleBinding,
		ClusterRole:             clusterRole,
		ClusterRoleBinding:      clusterRoleBinding,
		TenantEditorClusterRole: tenantEditor,
		TenantViewerClusterRole: tenantViewer,
		Deployment:              dep,
		MetricsService:          metricsSvc,
		ServiceMonitor:          serviceMonitor,
		PodDisruptionBudget:     pdb,
	}
}

// renderTenantRoles builds opt-in per-service ClusterRoles (ack-<svc>-editor and
// ack-<svc>-viewer) intended to be bound per tenant namespace via RoleBinding.
// Tenants receive access ONLY to <svc>.services.k8s.aws resources and FieldExports;
// IAMRoleSelector is explicitly excluded and reserved for the platform provider persona.
func renderTenantRoles(
	cr *ackv1alpha1.ACKServiceController,
	entry lockfile.ServiceEntry,
	baseLabels map[string]string,
) (*rbacv1.ClusterRole, *rbacv1.ClusterRole) {
	ownGroup := fmt.Sprintf("%s.services.k8s.aws", cr.Spec.Service)
	mainResSet := make(map[string]struct{})
	statusResSet := make(map[string]struct{})

	for _, rule := range entry.ClusterRules {
		if !slices.Contains(rule.APIGroups, ownGroup) {
			continue
		}
		for _, res := range rule.Resources {
			if strings.HasSuffix(res, "/status") {
				statusResSet[res] = struct{}{}
			} else {
				mainResSet[res] = struct{}{}
			}
		}
	}

	mainRes := sortedKeys(mainResSet)
	statusRes := sortedKeys(statusResSet)

	editorVerbs := []string{"create", "delete", verbGet, "list", "patch", "update", "watch"}
	viewerVerbs := []string{verbGet, "list", "watch"}

	editorRules := []rbacv1.PolicyRule{
		{
			APIGroups: []string{ownGroup},
			Resources: mainRes,
			Verbs:     slices.Clone(editorVerbs),
		},
	}
	viewerRules := []rbacv1.PolicyRule{
		{
			APIGroups: []string{ownGroup},
			Resources: mainRes,
			Verbs:     slices.Clone(viewerVerbs),
		},
	}
	if len(statusRes) > 0 {
		statusRule := rbacv1.PolicyRule{
			APIGroups: []string{ownGroup},
			Resources: statusRes,
			Verbs:     []string{verbGet},
		}
		editorRules = append(editorRules, statusRule)
		viewerRules = append(viewerRules, *statusRule.DeepCopy())
	}

	// FieldExport lets tenants project AWS resource outputs into ConfigMaps/Secrets
	// in their own namespace. IAMRoleSelector is intentionally excluded.
	editorRules = append(editorRules,
		rbacv1.PolicyRule{
			APIGroups: []string{ackSharedAPIGroup},
			Resources: []string{"fieldexports"},
			Verbs:     slices.Clone(editorVerbs),
		},
		rbacv1.PolicyRule{
			APIGroups: []string{ackSharedAPIGroup},
			Resources: []string{"fieldexports/status"},
			Verbs:     []string{verbGet},
		},
	)
	viewerRules = append(viewerRules,
		rbacv1.PolicyRule{
			APIGroups: []string{ackSharedAPIGroup},
			Resources: []string{"fieldexports"},
			Verbs:     slices.Clone(viewerVerbs),
		},
		rbacv1.PolicyRule{
			APIGroups: []string{ackSharedAPIGroup},
			Resources: []string{"fieldexports/status"},
			Verbs:     []string{verbGet},
		},
	)

	editorLabels := copyMap(baseLabels)
	editorLabels["ack.cuppett.dev/persona"] = "tenant-editor"
	viewerLabels := copyMap(baseLabels)
	viewerLabels["ack.cuppett.dev/persona"] = "tenant-viewer"

	editor := &rbacv1.ClusterRole{
		Name:   TenantEditorRoleName(cr.Spec.Service),
		Labels: editorLabels,
		Rules:  editorRules,
	}
	viewer := &rbacv1.ClusterRole{
		Name:   TenantViewerRoleName(cr.Spec.Service),
		Labels: viewerLabels,
		Rules:  viewerRules,
	}
	return editor, viewer
}

func sortedKeys(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func defaultResources() corev1.ResourceRequirements {
	return corev1.ResourceRequirements{
		Requests: corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse("100m"),
			corev1.ResourceMemory: resource.MustParse("200Mi"),
		},
		Limits: corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse("100m"),
			corev1.ResourceMemory: resource.MustParse("300Mi"),
		},
	}
}

func copyMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	maps.Copy(out, in)
	return out
}

func configDataHash(data map[string]string) string {
	keys := make([]string, 0, len(data))
	for k := range data {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	h := sha256.New()
	for _, k := range keys {
		_, _ = fmt.Fprintf(h, "%s=%s\n", k, data[k])
	}
	return hex.EncodeToString(h.Sum(nil))
}

func resolveProxy(inherited ProxyEnv, override ackv1alpha1.ProxyConfig) ProxyEnv {
	out := inherited
	if override.HTTPProxy != "" {
		out.HTTPProxy = override.HTTPProxy
	}
	if override.HTTPSProxy != "" {
		out.HTTPSProxy = override.HTTPSProxy
	}
	if override.NoProxy != "" {
		out.NoProxy = override.NoProxy
	}
	return out
}

func appendProxyEnv(env []corev1.EnvVar, p ProxyEnv) []corev1.EnvVar {
	if p.HTTPProxy != "" {
		env = append(env, corev1.EnvVar{Name: "HTTP_PROXY", Value: p.HTTPProxy})
	}
	if p.HTTPSProxy != "" {
		env = append(env, corev1.EnvVar{Name: "HTTPS_PROXY", Value: p.HTTPSProxy})
	}
	if p.NoProxy != "" {
		env = append(env, corev1.EnvVar{Name: "NO_PROXY", Value: p.NoProxy})
	}
	return env
}

func resolveTrustedCA(
	service, namespace string,
	labels map[string]string,
	cfg ackv1alpha1.TrustedCABundleConfig,
) (*corev1.ConfigMap, []corev1.Volume, []corev1.VolumeMount, []corev1.EnvVar) {
	key := cfg.Key
	if key == "" {
		key = DefaultCABundleKey
	}
	var cmName string
	var managedCM *corev1.ConfigMap
	switch cfg.SourceType {
	case ackv1alpha1.TrustedCABundleSourceOpenShiftInjected:
		cmName = TrustedCAConfigMapName(service)
		caLabels := copyMap(labels)
		caLabels[OpenShiftInjectCALbl] = "true"
		managedCM = &corev1.ConfigMap{
			Name:      cmName,
			Namespace: namespace,
			Labels:    caLabels,
		}
	case ackv1alpha1.TrustedCABundleSourceConfigMap:
		if cfg.ConfigMapName == "" {
			return nil, nil, nil, nil
		}
		cmName = cfg.ConfigMapName
	default:
		return nil, nil, nil, nil
	}

	volumes := []corev1.Volume{
		{
			Name: "trusted-ca",
			ConfigMap: &corev1.ConfigMapVolumeSource{
				Name: cmName,
				Items: []corev1.KeyToPath{
					{Key: key, Path: "tls-ca-bundle.pem"},
				},
			},
		},
	}
	mounts := []corev1.VolumeMount{
		{
			Name:      "trusted-ca",
			MountPath: caMountPath,
			ReadOnly:  true,
		},
	}
	caEnv := []corev1.EnvVar{
		{Name: "AWS_CA_BUNDLE", Value: caBundleFile},
		{Name: "SSL_CERT_FILE", Value: caBundleFile},
	}
	return managedCM, volumes, mounts, caEnv
}

func resolveIAMAuth(
	iam ackv1alpha1.IAMConfig,
	audience string,
) ([]corev1.EnvVar, []corev1.Volume, []corev1.VolumeMount, []corev1.Container) {
	authType := iam.AuthType
	if authType == "" {
		authType = ackv1alpha1.IAMAuthTypeWebIdentity
	}

	switch authType {
	case ackv1alpha1.IAMAuthTypeSPIFFE:
		driver := iam.SPIFFE.CSIDriver
		if driver == "" {
			driver = defaultSPIFFEDriver
		}
		mountPath := iam.SPIFFE.MountPath
		if mountPath == "" {
			mountPath = defaultSPIFFEMount
		}
		readOnly := true
		return []corev1.EnvVar{
				{Name: "AWS_ROLE_ARN", Value: iam.RoleARN},
				{Name: "AWS_WEB_IDENTITY_TOKEN_FILE", Value: iam.SPIFFE.TokenPath},
				{Name: "AWS_STS_REGIONAL_ENDPOINTS", Value: "regional"},
			},
			[]corev1.Volume{
				{
					Name: spiffeVolumeName,
					CSI: &corev1.CSIVolumeSource{
						Driver:   driver,
						ReadOnly: &readOnly,
					},
				},
			},
			[]corev1.VolumeMount{
				{Name: spiffeVolumeName, MountPath: mountPath, ReadOnly: true},
			},
			nil

	case ackv1alpha1.IAMAuthTypeRolesAnywhere:
		driver := iam.RolesAnywhere.CSIDriver
		if driver == "" {
			driver = defaultSPIFFEDriver
		}
		socketPath := iam.RolesAnywhere.SocketPath
		if socketPath == "" {
			socketPath = defaultSPIFFESocket
		}
		port := iam.RolesAnywhere.ServerPort
		if port == 0 {
			port = defaultRolesAnyPort
		}
		readOnly := true
		runAsNonRoot := true
		allowPrivEsc := false
		privileged := false
		readOnlyFS := true
		socketDir := path.Dir(socketPath)
		sidecar := corev1.Container{
			Name:  "roles-anywhere-helper",
			Image: iam.RolesAnywhere.SigningHelperImage,
			Args: []string{
				"serve",
				"--port", strconv.Itoa(int(port)),
				"--trust-anchor-arn", iam.RolesAnywhere.TrustAnchorARN,
				"--profile-arn", iam.RolesAnywhere.ProfileARN,
				"--role-arn", iam.RoleARN,
				"--spiffe-endpoint", "unix://" + socketPath,
			},
			VolumeMounts: []corev1.VolumeMount{
				{Name: spiffeVolumeName, MountPath: socketDir, ReadOnly: true},
			},
			SecurityContext: &corev1.SecurityContext{
				AllowPrivilegeEscalation: &allowPrivEsc,
				Privileged:               &privileged,
				RunAsNonRoot:             &runAsNonRoot,
				ReadOnlyRootFilesystem:   &readOnlyFS,
				Capabilities: &corev1.Capabilities{
					Drop: []corev1.Capability{"ALL"},
				},
			},
		}
		return []corev1.EnvVar{
				{
					Name:  "AWS_CONTAINER_CREDENTIALS_FULL_URI",
					Value: fmt.Sprintf("http://127.0.0.1:%d/latest/meta-data/iam/security-credentials/", port),
				},
			},
			[]corev1.Volume{
				{
					Name: spiffeVolumeName,
					CSI: &corev1.CSIVolumeSource{
						Driver:   driver,
						ReadOnly: &readOnly,
					},
				},
			},
			nil,
			[]corev1.Container{sidecar}

	case ackv1alpha1.IAMAuthTypeStaticSecret:
		key := iam.StaticSecret.CredentialsKey
		if key == "" {
			key = defaultStaticKey
		}
		profile := iam.StaticSecret.Profile
		if profile == "" {
			profile = defaultStaticProfile
		}
		mode := int32(0o400)
		return []corev1.EnvVar{
				{Name: "AWS_SHARED_CREDENTIALS_FILE", Value: staticCredsFile},
				{Name: "AWS_PROFILE", Value: profile},
			},
			[]corev1.Volume{
				{
					Name: "aws-static-credentials",
					Secret: &corev1.SecretVolumeSource{
						SecretName:  iam.StaticSecret.SecretName,
						DefaultMode: &mode,
						Items: []corev1.KeyToPath{
							{Key: key, Path: "credentials"},
						},
					},
				},
			},
			[]corev1.VolumeMount{
				{Name: "aws-static-credentials", MountPath: staticCredsMountPath, ReadOnly: true},
			},
			nil

	default:
		// Direct Kubernetes ServiceAccountToken projection works identically on KIND,
		// vanilla K8s, GKE, AKS, EKS, and OpenShift with zero external webhook dependency.
		exp := int64(3600)
		return []corev1.EnvVar{
				{Name: "AWS_ROLE_ARN", Value: iam.RoleARN},
				{Name: "AWS_WEB_IDENTITY_TOKEN_FILE", Value: webIDTokenFile},
				{Name: "AWS_STS_REGIONAL_ENDPOINTS", Value: "regional"},
			},
			[]corev1.Volume{
				{
					Name: "ack-aws-iam-token",
					Projected: &corev1.ProjectedVolumeSource{
						Sources: []corev1.VolumeProjection{
							{
								ServiceAccountToken: &corev1.ServiceAccountTokenProjection{
									Audience:          audience,
									ExpirationSeconds: &exp,
									Path:              "token",
								},
							},
						},
					},
				},
			},
			[]corev1.VolumeMount{
				{Name: "ack-aws-iam-token", MountPath: webIDTokenMountPath, ReadOnly: true},
			},
			nil
	}
}

func deepCopyRules(rules []rbacv1.PolicyRule) []rbacv1.PolicyRule {
	out := make([]rbacv1.PolicyRule, len(rules))
	for i := range rules {
		rules[i].DeepCopyInto(&out[i])
	}
	return out
}
