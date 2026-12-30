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
	"os"
	"path/filepath"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"sigs.k8s.io/yaml"

	ackv1alpha1 "github.com/cuppett/ack-service-operator/api/v1alpha1"
	"github.com/cuppett/ack-service-operator/internal/lockfile"
)

const (
	testRegion    = "us-east-2"
	testS3RoleARN = "arn:aws:iam::111122223333:role/ack-s3"
	testTrue      = "true"
)

func TestForControllerIsolatesIdentitiesAndHardensPods(t *testing.T) {
	lf, err := lockfile.Load()
	if err != nil {
		t.Fatalf("load lockfile: %v", err)
	}

	s3Entry, _ := lf.Lookup("s3")
	sqsEntry, _ := lf.Lookup("sqs")

	s3CR := &ackv1alpha1.ACKServiceController{
		Name: "s3",
		Spec: ackv1alpha1.ACKServiceControllerSpec{
			Service:         "s3",
			Mode:            ackv1alpha1.ActivationModeStaged,
			Region:          testRegion,
			WatchNamespaces: []string{"app-a", "app-b"},
			IAM: ackv1alpha1.IAMConfig{
				RoleARN: testS3RoleARN,
			},
		},
	}
	sqsCR := &ackv1alpha1.ACKServiceController{
		Name: "sqs",
		Spec: ackv1alpha1.ACKServiceControllerSpec{
			Service: "sqs",
			Mode:    ackv1alpha1.ActivationModeActive,
			Region:  testRegion,
			IAM: ackv1alpha1.IAMConfig{
				RoleARN:  "arn:aws:iam::111122223333:role/ack-sqs",
				Audience: "sts.amazonaws.com",
			},
		},
	}

	bS3 := ForController(s3CR, s3Entry, "ack-system", 0)
	bSQS := ForController(sqsCR, sqsEntry, "ack-system", 1)

	if bS3.ServiceAccount.Name == bSQS.ServiceAccount.Name {
		t.Fatalf("S3 and SQS must not share a ServiceAccount (%s)", bS3.ServiceAccount.Name)
	}
	if bS3.ServiceAccount.Annotations["eks.amazonaws.com/role-arn"] != testS3RoleARN {
		t.Errorf("unexpected S3 role-arn: %v", bS3.ServiceAccount.Annotations)
	}
	if bS3.ServiceAccount.Annotations["eks.amazonaws.com/audience"] != DefaultAudience {
		t.Errorf("expected default STS audience %q, got %q", DefaultAudience, bS3.ServiceAccount.Annotations["eks.amazonaws.com/audience"])
	}
	if bSQS.ServiceAccount.Annotations["eks.amazonaws.com/role-arn"] != "arn:aws:iam::111122223333:role/ack-sqs" {
		t.Errorf("unexpected SQS role-arn: %v", bSQS.ServiceAccount.Annotations)
	}
	if *bS3.Deployment.Spec.Replicas != 0 {
		t.Errorf("expected S3 staged replicas=0, got %d", *bS3.Deployment.Spec.Replicas)
	}
	if *bSQS.Deployment.Spec.Replicas != 1 {
		t.Errorf("expected SQS active replicas=1, got %d", *bSQS.Deployment.Spec.Replicas)
	}
	if bS3.ConfigMap.Data["ACK_WATCH_NAMESPACE"] != "app-a,app-b" {
		t.Errorf("unexpected watch namespaces: %q", bS3.ConfigMap.Data["ACK_WATCH_NAMESPACE"])
	}
	if bS3.Deployment.Spec.Template.Annotations["openshift.io/required-scc"] != "restricted-v2" {
		t.Errorf("missing restricted-v2 SCC annotation")
	}

	c := bS3.Deployment.Spec.Template.Spec.Containers[0]
	if c.Image != s3Entry.Image {
		t.Errorf("expected digest-pinned image %q, got %q", s3Entry.Image, c.Image)
	}
	foundIMDS := false
	for _, e := range c.Env {
		if e.Name == "AWS_EC2_METADATA_DISABLED" && e.Value == testTrue {
			foundIMDS = true
		}
	}
	if !foundIMDS {
		t.Errorf("AWS_EC2_METADATA_DISABLED=true missing from child container env")
	}
}

func TestTenantRolesAcrossAll73Services(t *testing.T) {
	lf, err := lockfile.Load()
	if err != nil {
		t.Fatalf("load lockfile: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "config", "rbac", "role.yaml"))
	if err != nil {
		t.Fatalf("read config/rbac/role.yaml: %v", err)
	}
	var mgrRole rbacv1.ClusterRole
	for doc := range strings.SplitSeq(string(raw), "\n---") {
		doc = strings.TrimSpace(doc)
		if doc == "" {
			continue
		}
		var hdr struct {
			Kind string `json:"kind"`
		}
		if err := yaml.Unmarshal([]byte(doc), &hdr); err != nil {
			t.Fatalf("parse role.yaml header: %v", err)
		}
		if hdr.Kind == "ClusterRole" {
			if err := yaml.Unmarshal([]byte(doc), &mgrRole); err != nil {
				t.Fatalf("parse manager ClusterRole: %v", err)
			}
		}
	}
	if len(mgrRole.Rules) == 0 {
		t.Fatalf("no ClusterRole found in config/rbac/role.yaml")
	}

	type perm struct{ group, resource, verb string }
	granted := make(map[perm]bool)
	for _, r := range mgrRole.Rules {
		for _, g := range r.APIGroups {
			for _, res := range r.Resources {
				for _, v := range r.Verbs {
					granted[perm{g, res, v}] = true
				}
			}
		}
	}

	for _, svc := range lf.SupportedServices() {
		entry, _ := lf.Lookup(svc)
		cr := &ackv1alpha1.ACKServiceController{
			Name: svc,
			Spec: ackv1alpha1.ACKServiceControllerSpec{
				Service: svc,
				Mode:    ackv1alpha1.ActivationModeStaged,
				Region:  testRegion,
				IAM:     ackv1alpha1.IAMConfig{RoleARN: "arn:aws:iam::111122223333:role/ack-" + svc},
			},
		}
		b := ForController(cr, entry, "ack-system", 0)
		for _, role := range []*rbacv1.ClusterRole{b.TenantEditorClusterRole, b.TenantViewerClusterRole} {
			for k := range role.Labels {
				if strings.HasPrefix(k, "rbac.authorization.k8s.io/aggregate-to-") {
					t.Errorf("%s must not carry auto-aggregation label %q", role.Name, k)
				}
			}
			hasFieldExport := false
			for _, r := range role.Rules {
				for _, g := range r.APIGroups {
					for _, res := range r.Resources {
						if res == "iamroleselectors" || res == "iamroleselectors/status" {
							t.Errorf("%s must never grant %s", role.Name, res)
						}
						if g == "services.k8s.aws" && res == "fieldexports" {
							hasFieldExport = true
						}
						for _, v := range r.Verbs {
							if v == "*" {
								t.Errorf("%s contains wildcard verb", role.Name)
							}
							if !granted[perm{g, res, v}] {
								t.Errorf("%s requires (%q, %q, %q) not held by manager-role (would fail without escalate)",
									role.Name, g, res, v)
							}
						}
					}
				}
			}
			if !hasFieldExport {
				t.Errorf("%s missing services.k8s.aws/fieldexports rule", role.Name)
			}
		}
	}
}

func TestForControllerHighAvailability(t *testing.T) {
	lf, err := lockfile.Load()
	if err != nil {
		t.Fatalf("load lockfile: %v", err)
	}
	const svcRDS = "rds"
	rdsEntry, _ := lf.Lookup(svcRDS)

	singleCR := &ackv1alpha1.ACKServiceController{
		Name: svcRDS,
		Spec: ackv1alpha1.ACKServiceControllerSpec{
			Service: svcRDS,
			Mode:    ackv1alpha1.ActivationModeActive,
			Region:  testRegion,
			IAM:     ackv1alpha1.IAMConfig{RoleARN: "arn:aws:iam::111122223333:role/ack-rds"},
		},
	}
	bSingle := ForController(singleCR, rdsEntry, "ack-system", 1)
	if bSingle.Deployment.Spec.Strategy.Type != appsv1.RecreateDeploymentStrategyType {
		t.Errorf("expected Recreate strategy for single non-elected replica, got %s", bSingle.Deployment.Spec.Strategy.Type)
	}
	if len(bSingle.Deployment.Spec.Template.Spec.TopologySpreadConstraints) != 0 {
		t.Errorf("expected no topologySpreadConstraints for 1 replica")
	}
	if bSingle.PodDisruptionBudget != nil {
		t.Errorf("expected nil PodDisruptionBudget for 1 replica")
	}

	haCR := &ackv1alpha1.ACKServiceController{
		Name: svcRDS,
		Spec: ackv1alpha1.ACKServiceControllerSpec{
			Service: svcRDS,
			Mode:    ackv1alpha1.ActivationModeActive,
			Region:  testRegion,
			IAM:     ackv1alpha1.IAMConfig{RoleARN: "arn:aws:iam::111122223333:role/ack-rds"},
			Workload: &ackv1alpha1.WorkloadConfig{
				Replicas:             2,
				LeaderElection:       ackv1alpha1.FeatureStateEnabled,
				TopologySpreadPolicy: ackv1alpha1.TopologySpreadDoNotSchedule,
			},
		},
	}
	bHA := ForController(haCR, rdsEntry, "ack-system", 2)
	if bHA.Deployment.Spec.Strategy.Type != appsv1.RollingUpdateDeploymentStrategyType {
		t.Errorf("expected RollingUpdate strategy for HA, got %s", bHA.Deployment.Spec.Strategy.Type)
	}
	if bHA.ConfigMap.Data["ENABLE_LEADER_ELECTION"] != testTrue {
		t.Errorf("expected ENABLE_LEADER_ELECTION=true for HA")
	}
	tsc := bHA.Deployment.Spec.Template.Spec.TopologySpreadConstraints
	if len(tsc) != 2 {
		t.Fatalf("expected 2 topologySpreadConstraints (zone + hostname), got %d", len(tsc))
	}
	if tsc[0].TopologyKey != corev1.LabelTopologyZone || tsc[0].WhenUnsatisfiable != corev1.DoNotSchedule {
		t.Errorf("unexpected zone constraint: %+v", tsc[0])
	}
	if tsc[1].TopologyKey != corev1.LabelHostname || tsc[1].WhenUnsatisfiable != corev1.DoNotSchedule {
		t.Errorf("unexpected hostname constraint: %+v", tsc[1])
	}
	if bHA.PodDisruptionBudget == nil || bHA.PodDisruptionBudget.Spec.MinAvailable == nil ||
		bHA.PodDisruptionBudget.Spec.MinAvailable.IntVal != 1 {
		t.Errorf("expected PodDisruptionBudget with minAvailable=1, got %+v", bHA.PodDisruptionBudget)
	}
}

func TestConfigHashTriggersRolloutOnConfigChange(t *testing.T) {
	lf, err := lockfile.Load()
	if err != nil {
		t.Fatalf("load lockfile: %v", err)
	}
	s3Entry, _ := lf.Lookup("s3")
	baseCR := &ackv1alpha1.ACKServiceController{
		Name: "s3",
		Spec: ackv1alpha1.ACKServiceControllerSpec{
			Service: "s3",
			Mode:    ackv1alpha1.ActivationModeActive,
			Region:  testRegion,
			IAM:     ackv1alpha1.IAMConfig{RoleARN: testS3RoleARN},
			Workload: &ackv1alpha1.WorkloadConfig{
				LogLevel: ackv1alpha1.LogLevelInfo,
			},
		},
	}

	b1 := ForController(baseCR, s3Entry, "ack-system", 1)
	b2 := ForController(baseCR, s3Entry, "ack-system", 1)
	h1 := b1.Deployment.Spec.Template.Annotations[ConfigHashAnnotation]
	h2 := b2.Deployment.Spec.Template.Annotations[ConfigHashAnnotation]
	if h1 == "" || h1 != h2 {
		t.Fatalf("expected deterministic non-empty config hash, got %q vs %q", h1, h2)
	}

	changedCR := baseCR.DeepCopy()
	changedCR.Spec.Workload.LogLevel = ackv1alpha1.LogLevelDebug
	h3 := ForController(changedCR, s3Entry, "ack-system", 1).Deployment.Spec.Template.Annotations[ConfigHashAnnotation]
	if h3 == h1 {
		t.Fatalf("expected config hash to change when logLevel changes (still %q)", h3)
	}
}

func TestProxyInheritanceOverrideAndTrustedCA(t *testing.T) {
	lf, err := lockfile.Load()
	if err != nil {
		t.Fatalf("load lockfile: %v", err)
	}
	s3Entry, _ := lf.Lookup("s3")
	cr := &ackv1alpha1.ACKServiceController{
		Name: "s3",
		Spec: ackv1alpha1.ACKServiceControllerSpec{
			Service: "s3",
			Mode:    ackv1alpha1.ActivationModeActive,
			Region:  testRegion,
			IAM:     ackv1alpha1.IAMConfig{RoleARN: testS3RoleARN},
			Workload: &ackv1alpha1.WorkloadConfig{
				Proxy: ackv1alpha1.ProxyConfig{
					HTTPSProxy: "http://svc-override.corp:8443",
				},
				TrustedCABundle: ackv1alpha1.TrustedCABundleConfig{
					SourceType: ackv1alpha1.TrustedCABundleSourceOpenShiftInjected,
				},
			},
		},
	}

	b := ForControllerWithOptions(cr, s3Entry, "ack-system", 1, Options{
		InheritedProxy: ProxyEnv{
			HTTPProxy:  "http://cluster-proxy.corp:8080",
			HTTPSProxy: "http://cluster-proxy.corp:8443",
			NoProxy:    ".cluster.local,169.254.169.254",
		},
	})

	envMap := make(map[string]string)
	for _, e := range b.Deployment.Spec.Template.Spec.Containers[0].Env {
		envMap[e.Name] = e.Value
	}
	if envMap["HTTP_PROXY"] != "http://cluster-proxy.corp:8080" {
		t.Errorf("expected inherited HTTP_PROXY, got %q", envMap["HTTP_PROXY"])
	}
	if envMap["HTTPS_PROXY"] != "http://svc-override.corp:8443" {
		t.Errorf("expected overridden HTTPS_PROXY, got %q", envMap["HTTPS_PROXY"])
	}
	if envMap["NO_PROXY"] != ".cluster.local,169.254.169.254" {
		t.Errorf("expected inherited NO_PROXY, got %q", envMap["NO_PROXY"])
	}
	if envMap["AWS_CA_BUNDLE"] != caBundleFile || envMap["SSL_CERT_FILE"] != caBundleFile {
		t.Errorf("expected AWS_CA_BUNDLE and SSL_CERT_FILE=%q, got %q / %q",
			caBundleFile, envMap["AWS_CA_BUNDLE"], envMap["SSL_CERT_FILE"])
	}
	if b.TrustedCAConfigMap == nil || b.TrustedCAConfigMap.Labels[OpenShiftInjectCALbl] != testTrue {
		t.Fatalf("expected OpenShift trusted CA ConfigMap with inject label, got %+v", b.TrustedCAConfigMap)
	}
	if len(b.Deployment.Spec.Template.Spec.Volumes) != 2 ||
		b.Deployment.Spec.Template.Spec.Volumes[0].ConfigMap.Name != TrustedCAConfigMapName("s3") {
		t.Errorf("expected trusted-ca + iam token volumes, got %+v", b.Deployment.Spec.Template.Spec.Volumes)
	}

	// Explicit ConfigMap ref mode must NOT create a managed OpenShift CA ConfigMap.
	explicitCR := cr.DeepCopy()
	explicitCR.Spec.Workload.TrustedCABundle = ackv1alpha1.TrustedCABundleConfig{
		SourceType:    ackv1alpha1.TrustedCABundleSourceConfigMap,
		ConfigMapName: "corp-root-ca",
		Key:           "corp.pem",
	}
	b2 := ForController(explicitCR, s3Entry, "ack-system", 1)
	if b2.TrustedCAConfigMap != nil {
		t.Errorf("expected nil managed TrustedCAConfigMap for explicit ConfigMap ref")
	}
	if len(b2.Deployment.Spec.Template.Spec.Volumes) != 2 ||
		b2.Deployment.Spec.Template.Spec.Volumes[0].ConfigMap.Name != "corp-root-ca" ||
		b2.Deployment.Spec.Template.Spec.Volumes[0].ConfigMap.Items[0].Key != "corp.pem" {
		t.Errorf("unexpected explicit CA volumes: %+v", b2.Deployment.Spec.Template.Spec.Volumes)
	}
}

func TestSchedulingAndRuntimeKnobsPreserveProtectedMetadata(t *testing.T) {
	lf, err := lockfile.Load()
	if err != nil {
		t.Fatalf("load lockfile: %v", err)
	}
	s3Entry, _ := lf.Lookup("s3")
	cr := &ackv1alpha1.ACKServiceController{
		Name: "s3",
		Spec: ackv1alpha1.ACKServiceControllerSpec{
			Service: "s3",
			Mode:    ackv1alpha1.ActivationModeActive,
			Region:  testRegion,
			IAM:     ackv1alpha1.IAMConfig{RoleARN: testS3RoleARN},
			Workload: &ackv1alpha1.WorkloadConfig{
				PriorityClassName:  "system-cluster-critical",
				MaxConcurrentSyncs: 8,
				Tolerations: []corev1.Toleration{
					{Key: "node-role.kubernetes.io/infra", Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoSchedule},
				},
				Affinity: &corev1.Affinity{
					NodeAffinity: &corev1.NodeAffinity{},
				},
				PodLabels: map[string]string{
					"team":                    "platform",
					"ack.cuppett.dev/service": "spoofed",
				},
				PodAnnotations: map[string]string{
					"custom.io/note":            "ok",
					"openshift.io/required-scc": "privileged",
				},
			},
		},
	}

	b := ForController(cr, s3Entry, "ack-system", 1)
	if b.ConfigMap.Data["RECONCILE_DEFAULT_MAX_CONCURRENT_SYNCS"] != "8" {
		t.Errorf("expected maxConcurrentSyncs=8, got %q", b.ConfigMap.Data["RECONCILE_DEFAULT_MAX_CONCURRENT_SYNCS"])
	}
	podSpec := b.Deployment.Spec.Template.Spec
	if podSpec.PriorityClassName != "system-cluster-critical" || len(podSpec.Tolerations) != 1 || podSpec.Affinity == nil {
		t.Errorf("scheduling knobs not rendered cleanly: %+v", podSpec)
	}
	tpl := b.Deployment.Spec.Template
	if tpl.Labels["team"] != "platform" || tpl.Labels[ServiceLabel] != "s3" {
		t.Errorf("podLabels merged improperly or allowed protected label spoof: %+v", tpl.Labels)
	}
	if tpl.Annotations["custom.io/note"] != "ok" || tpl.Annotations["openshift.io/required-scc"] != "restricted-v2" {
		t.Errorf("podAnnotations merged improperly or allowed SCC spoof: %+v", tpl.Annotations)
	}
}

func TestMetricsServiceAndOptionalServiceMonitor(t *testing.T) {
	lf, err := lockfile.Load()
	if err != nil {
		t.Fatalf("load lockfile: %v", err)
	}
	s3Entry, _ := lf.Lookup("s3")
	cr := &ackv1alpha1.ACKServiceController{
		Name: "s3",
		Spec: ackv1alpha1.ACKServiceControllerSpec{
			Service: "s3",
			Mode:    ackv1alpha1.ActivationModeActive,
			Region:  testRegion,
			IAM:     ackv1alpha1.IAMConfig{RoleARN: testS3RoleARN},
		},
	}

	bDefault := ForController(cr, s3Entry, "ack-system", 1)
	if bDefault.MetricsService == nil || bDefault.MetricsService.Name != MetricsServiceName("s3") ||
		len(bDefault.MetricsService.Spec.Ports) != 1 || bDefault.MetricsService.Spec.Ports[0].Port != 8080 {
		t.Fatalf("expected ClusterIP metrics Service on port 8080, got %+v", bDefault.MetricsService)
	}
	if bDefault.ServiceMonitor != nil {
		t.Errorf("expected nil ServiceMonitor when metrics.serviceMonitor is Disabled")
	}

	smCR := cr.DeepCopy()
	smCR.Spec.Workload = &ackv1alpha1.WorkloadConfig{
		Metrics: ackv1alpha1.MetricsConfig{
			ServiceMonitor: ackv1alpha1.FeatureStateEnabled,
		},
	}
	bSM := ForController(smCR, s3Entry, "ack-system", 1)
	if bSM.ServiceMonitor == nil || bSM.ServiceMonitor.GetKind() != "ServiceMonitor" ||
		bSM.ServiceMonitor.GetAPIVersion() != "monitoring.coreos.com/v1" {
		t.Fatalf("expected monitoring.coreos.com/v1 ServiceMonitor, got %+v", bSM.ServiceMonitor)
	}
}

func TestIAMAuthModes(t *testing.T) {
	lf, err := lockfile.Load()
	if err != nil {
		t.Fatalf("load lockfile: %v", err)
	}
	s3Entry, _ := lf.Lookup("s3")
	envMapOf := func(c corev1.Container) map[string]string {
		m := make(map[string]string, len(c.Env))
		for _, e := range c.Env {
			m[e.Name] = e.Value
		}
		return m
	}

	// 1. Default WebIdentity projects SA token directly (zero Pod Identity webhook dependency).
	webCR := &ackv1alpha1.ACKServiceController{
		Name: "s3",
		Spec: ackv1alpha1.ACKServiceControllerSpec{
			Service: "s3",
			Mode:    ackv1alpha1.ActivationModeActive,
			Region:  testRegion,
			IAM:     ackv1alpha1.IAMConfig{RoleARN: testS3RoleARN},
		},
	}
	bWeb := ForController(webCR, s3Entry, "ack-system", 1)
	webEnv := envMapOf(bWeb.Deployment.Spec.Template.Spec.Containers[0])
	if webEnv["AWS_ROLE_ARN"] != testS3RoleARN || webEnv["AWS_WEB_IDENTITY_TOKEN_FILE"] != webIDTokenFile {
		t.Errorf("WebIdentity env missing direct projection: %+v", webEnv)
	}
	if len(bWeb.Deployment.Spec.Template.Spec.Volumes) != 1 ||
		bWeb.Deployment.Spec.Template.Spec.Volumes[0].Projected == nil {
		t.Errorf("expected direct projected SA token volume, got %+v", bWeb.Deployment.Spec.Template.Spec.Volumes)
	}

	// 2. SPIFFE OIDC mounts SPIFFE CSI driver and sets AWS_WEB_IDENTITY_TOKEN_FILE.
	spiffeCR := webCR.DeepCopy()
	spiffeCR.Spec.IAM = ackv1alpha1.IAMConfig{
		AuthType: ackv1alpha1.IAMAuthTypeSPIFFE,
		RoleARN:  testS3RoleARN,
		SPIFFE:   ackv1alpha1.SPIFFEAuthConfig{TokenPath: "/run/spire/tokens/aws.jwt"},
	}
	bSPIFFE := ForController(spiffeCR, s3Entry, "ack-system", 1)
	spiffeEnv := envMapOf(bSPIFFE.Deployment.Spec.Template.Spec.Containers[0])
	if spiffeEnv["AWS_WEB_IDENTITY_TOKEN_FILE"] != "/run/spire/tokens/aws.jwt" ||
		bSPIFFE.Deployment.Spec.Template.Spec.Volumes[0].CSI.Driver != defaultSPIFFEDriver {
		t.Errorf("unexpected SPIFFE rendering: env=%+v vols=%+v", spiffeEnv, bSPIFFE.Deployment.Spec.Template.Spec.Volumes)
	}

	// 3. RolesAnywhere adds hardened aws_signing_helper sidecar + loopback URI.
	raCR := webCR.DeepCopy()
	raCR.Spec.IAM = ackv1alpha1.IAMConfig{
		AuthType: ackv1alpha1.IAMAuthTypeRolesAnywhere,
		RoleARN:  testS3RoleARN,
		RolesAnywhere: ackv1alpha1.RolesAnywhereAuthConfig{
			TrustAnchorARN:     "arn:aws:rolesanywhere:us-east-2:111122223333:trust-anchor/11111111-2222-3333-4444-555555555555",
			ProfileARN:         "arn:aws:rolesanywhere:us-east-2:111122223333:profile/11111111-2222-3333-4444-555555555555",
			SigningHelperImage: "ghcr.io/example/aws-signing-helper:v1",
		},
	}
	bRA := ForController(raCR, s3Entry, "ack-system", 1)
	if len(bRA.Deployment.Spec.Template.Spec.Containers) != 2 ||
		bRA.Deployment.Spec.Template.Spec.Containers[1].Name != "roles-anywhere-helper" {
		t.Fatalf("expected roles-anywhere-helper sidecar, got %+v", bRA.Deployment.Spec.Template.Spec.Containers)
	}
	raEnv := envMapOf(bRA.Deployment.Spec.Template.Spec.Containers[0])
	if raEnv["AWS_CONTAINER_CREDENTIALS_FULL_URI"] != "http://127.0.0.1:9911/latest/meta-data/iam/security-credentials/" {
		t.Errorf("unexpected RolesAnywhere credentials URI: %q", raEnv["AWS_CONTAINER_CREDENTIALS_FULL_URI"])
	}

	// 4. StaticSecret mounts pre-existing Secret directly in child Pod only.
	staticCR := webCR.DeepCopy()
	staticCR.Spec.IAM = ackv1alpha1.IAMConfig{
		AuthType:     ackv1alpha1.IAMAuthTypeStaticSecret,
		StaticSecret: ackv1alpha1.StaticSecretAuthConfig{SecretName: "aws-s3-static"},
	}
	bStatic := ForController(staticCR, s3Entry, "ack-system", 1)
	staticEnv := envMapOf(bStatic.Deployment.Spec.Template.Spec.Containers[0])
	if staticEnv["AWS_SHARED_CREDENTIALS_FILE"] != staticCredsFile ||
		bStatic.Deployment.Spec.Template.Spec.Volumes[0].Secret.SecretName != "aws-s3-static" {
		t.Errorf("unexpected StaticSecret rendering: env=%+v vols=%+v", staticEnv, bStatic.Deployment.Spec.Template.Spec.Volumes)
	}
}

func TestImageOverrideReplacesLockfileImage(t *testing.T) {
	lf, err := lockfile.Load()
	if err != nil {
		t.Fatalf("load lockfile: %v", err)
	}
	rdsEntry, _ := lf.Lookup("rds")
	const customImg = "public.ecr.aws/aws-controllers-k8s/rds-controller:1.15.1"
	cr := &ackv1alpha1.ACKServiceController{
		Name: "rds",
		Spec: ackv1alpha1.ACKServiceControllerSpec{
			Service:       "rds",
			Mode:          ackv1alpha1.ActivationModeActive,
			Region:        testRegion,
			IAM:           ackv1alpha1.IAMConfig{RoleARN: testS3RoleARN},
			ImageOverride: customImg,
		},
	}
	b := ForController(cr, rdsEntry, "ack-system", 1)
	if got := b.Deployment.Spec.Template.Spec.Containers[0].Image; got != customImg {
		t.Fatalf("expected override image %q, got %q", customImg, got)
	}
}
