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

package main

import (
	"crypto/tls"
	"flag"
	"os"

	// Import all Kubernetes client auth plugins (e.g. Azure, GCP, OIDC, etc.)
	// to ensure that exec-entrypoint and run can make use of them.
	_ "k8s.io/client-go/plugin/pkg/client/auth"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/metrics/filters"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/webhook"

	ackv1alpha1 "github.com/cuppett/ack-service-operator/api/v1alpha1"
	"github.com/cuppett/ack-service-operator/internal/controller"
	"github.com/cuppett/ack-service-operator/internal/crds"
	"github.com/cuppett/ack-service-operator/internal/lockfile"
	"github.com/cuppett/ack-service-operator/internal/overlap"
	"github.com/cuppett/ack-service-operator/internal/render"
	// +kubebuilder:scaffold:imports
)

const defaultControllersNamespace = "ack-system"

var (
	scheme   = runtime.NewScheme()
	setupLog = ctrl.Log.WithName("setup")
)

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(apiextensionsv1.AddToScheme(scheme))
	utilruntime.Must(ackv1alpha1.AddToScheme(scheme))
	// +kubebuilder:scaffold:scheme
}

// nolint:gocyclo
func main() {
	var metricsAddr string
	var metricsCertPath, metricsCertName, metricsCertKey string
	var webhookCertPath, webhookCertName, webhookCertKey string
	var webhookPort int
	var enableLeaderElection bool
	var probeAddr string
	var secureMetrics bool
	var enableHTTP2 bool
	var operatorNamespace string
	var controllersNamespace string
	var tlsOpts []func(*tls.Config)

	flag.StringVar(&metricsAddr, "metrics-bind-address", "0", "The address the metrics endpoint binds to. "+
		"Use :8443 for HTTPS or :8080 for HTTP, or leave as 0 to disable the metrics service.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "The address the probe endpoint binds to.")
	flag.BoolVar(&enableLeaderElection, "leader-elect", false,
		"Enable leader election for controller manager. "+
			"Enabling this will ensure there is only one active controller manager.")
	flag.BoolVar(&secureMetrics, "metrics-secure", true,
		"If set, the metrics endpoint is served securely via HTTPS. Use --metrics-secure=false to use HTTP instead.")
	flag.StringVar(&webhookCertPath, "webhook-cert-path", "", "The directory that contains the webhook certificate.")
	flag.StringVar(&webhookCertName, "webhook-cert-name", "tls.crt", "The name of the webhook certificate file.")
	flag.StringVar(&webhookCertKey, "webhook-cert-key", "tls.key", "The name of the webhook key file.")
	flag.IntVar(&webhookPort, "webhook-port", 9443, "Port the webhook server listens on. "+
		"Defaults to 9443. Set -1 to disable the webhook server.")
	flag.StringVar(&metricsCertPath, "metrics-cert-path", "",
		"The directory that contains the metrics server certificate.")
	flag.StringVar(&metricsCertName, "metrics-cert-name", "tls.crt", "The name of the metrics server certificate file.")
	flag.StringVar(&metricsCertKey, "metrics-cert-key", "tls.key", "The name of the metrics server key file.")
	flag.BoolVar(&enableHTTP2, "enable-http2", false,
		"If set, HTTP/2 will be enabled for the metrics and webhook servers")
	flag.StringVar(&operatorNamespace, "operator-namespace", os.Getenv("OPERATOR_NAMESPACE"),
		"Namespace where the umbrella manager runs and holds its leader-election lease (or set OPERATOR_NAMESPACE via Downward API).")
	flag.StringVar(&controllersNamespace, "controllers-namespace", os.Getenv("CONTROLLERS_NAMESPACE"),
		"Namespace where managed child ACK service controllers are deployed (defaults to ack-system; must differ from --operator-namespace).")

	opts := zap.Options{
		Development: true,
	}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))

	if operatorNamespace == "" {
		setupLog.Error(nil, "operator namespace is required: pass --operator-namespace or set OPERATOR_NAMESPACE")
		os.Exit(1)
	}
	if controllersNamespace == "" {
		controllersNamespace = defaultControllersNamespace
	}
	if controllersNamespace == operatorNamespace {
		setupLog.Error(nil, "operator-namespace and controllers-namespace must be distinct to isolate manager and child controllers",
			"operatorNamespace", operatorNamespace, "controllersNamespace", controllersNamespace)
		os.Exit(1)
	}

	lf, err := lockfile.Load()
	if err != nil {
		setupLog.Error(err, "Failed to load embedded ACK lockfile")
		os.Exit(1)
	}
	setupLog.Info("Loaded embedded ACK lockfile", "services", lf.SupportedServices(), "updatedAt", lf.UpdatedAt)

	disableHTTP2 := func(c *tls.Config) {
		setupLog.Info("Disabling HTTP/2")
		c.NextProtos = []string{"http/1.1"}
	}
	if !enableHTTP2 {
		tlsOpts = append(tlsOpts, disableHTTP2)
	}

	webhookServerOptions := webhook.Options{
		TLSOpts: tlsOpts,
		Port:    webhookPort,
	}
	if len(webhookCertPath) > 0 {
		webhookServerOptions.CertDir = webhookCertPath
		webhookServerOptions.CertName = webhookCertName
		webhookServerOptions.KeyName = webhookCertKey
	}
	webhookServer := webhook.NewServer(webhookServerOptions)

	metricsServerOptions := metricsserver.Options{
		BindAddress:   metricsAddr,
		SecureServing: secureMetrics,
		TLSOpts:       tlsOpts,
	}
	if secureMetrics {
		metricsServerOptions.FilterProvider = filters.WithAuthenticationAndAuthorization
	}
	if len(metricsCertPath) > 0 {
		metricsServerOptions.CertDir = metricsCertPath
		metricsServerOptions.CertName = metricsCertName
		metricsServerOptions.KeyName = metricsCertKey
	}

	managedSelector := labels.SelectorFromSet(labels.Set{
		overlap.ManagedByLabel: render.ManagedByValue,
	})
	nsScope := map[string]cache.Config{
		controllersNamespace: {},
	}

	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme:                  scheme,
		Metrics:                 metricsServerOptions,
		WebhookServer:           webhookServer,
		HealthProbeBindAddress:  probeAddr,
		LeaderElection:          enableLeaderElection,
		LeaderElectionID:        "aa2e9344.cuppett.dev",
		LeaderElectionNamespace: operatorNamespace,
		Cache: cache.Options{
			ByObject: map[client.Object]cache.ByObject{
				&appsv1.Deployment{}:         {Namespaces: nsScope},
				&corev1.ServiceAccount{}:     {Namespaces: nsScope},
				&corev1.ConfigMap{}:          {Namespaces: nsScope},
				&corev1.Pod{}:                {Namespaces: nsScope},
				&rbacv1.Role{}:               {Namespaces: nsScope},
				&rbacv1.RoleBinding{}:        {Namespaces: nsScope},
				&rbacv1.ClusterRole{}:        {Label: managedSelector},
				&rbacv1.ClusterRoleBinding{}: {Label: managedSelector},
			},
		},
		Client: client.Options{
			Cache: &client.CacheOptions{
				// Never spin up a cluster-wide informer caching all OpenShift CRDs.
				DisableFor: []client.Object{
					&apiextensionsv1.CustomResourceDefinition{},
				},
			},
		},
	})
	if err != nil {
		setupLog.Error(err, "Failed to start manager")
		os.Exit(1)
	}

	if err := (&controller.ACKServiceControllerReconciler{
		Client:               mgr.GetClient(),
		Scheme:               mgr.GetScheme(),
		OperatorNamespace:    operatorNamespace,
		ControllersNamespace: controllersNamespace,
		Lockfile:             lf,
		OverlapDetector:      &overlap.Detector{Client: mgr.GetAPIReader()},
		CRDApplier:           &crds.Applier{Client: mgr.GetClient(), Lockfile: lf},
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to create controller", "controller", "ackservicecontroller")
		os.Exit(1)
	}
	// +kubebuilder:scaffold:builder

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		setupLog.Error(err, "Failed to set up health check")
		os.Exit(1)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		setupLog.Error(err, "Failed to set up ready check")
		os.Exit(1)
	}

	setupLog.Info("Starting manager", "operatorNamespace", operatorNamespace, "controllersNamespace", controllersNamespace)
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		setupLog.Error(err, "Failed to run manager")
		os.Exit(1)
	}
}
