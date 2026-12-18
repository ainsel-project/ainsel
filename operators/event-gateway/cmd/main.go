package main

import (
	"context"
	"crypto/tls"
	"flag"
	"fmt"
	"os"
	"strings"

	// Import all Kubernetes client auth plugins (e.g. Azure, GCP, OIDC, etc.)
	// to ensure that exec-entrypoint and run can make use of them.
	_ "k8s.io/client-go/plugin/pkg/client/auth"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/metrics/filters"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/webhook"

	"github.com/google/go-containerregistry/pkg/authn"
	k8sauth "github.com/google/go-containerregistry/pkg/authn/kubernetes"

	"github.com/ainsel-project/ainsel/operators/event-gateway/internal/controller"
	"github.com/ainsel-project/ainsel/operators/event-gateway/internal/signing"
	commonv1alpha1 "github.com/ainsel-project/ainsel/shared/api/api/v1alpha1"
	// +kubebuilder:scaffold:imports
)

var (
	scheme   = runtime.NewScheme()
	setupLog = ctrl.Log.WithName("setup")
)

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))

	utilruntime.Must(commonv1alpha1.AddToScheme(scheme))
	// +kubebuilder:scaffold:scheme
}

// nolint:gocyclo
func main() {
	var metricsAddr string
	var metricsCertPath, metricsCertName, metricsCertKey string
	var webhookCertPath, webhookCertName, webhookCertKey string
	var enableLeaderElection bool
	var probeAddr string
	var secureMetrics bool
	var enableHTTP2 bool
	var tlsOpts []func(*tls.Config)
	var pluginSigningPolicyPath string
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
	flag.StringVar(&metricsCertPath, "metrics-cert-path", "",
		"The directory that contains the metrics server certificate.")
	flag.StringVar(&metricsCertName, "metrics-cert-name", "tls.crt", "The name of the metrics server certificate file.")
	flag.StringVar(&metricsCertKey, "metrics-cert-key", "tls.key", "The name of the metrics server key file.")
	flag.BoolVar(&enableHTTP2, "enable-http2", false,
		"If set, HTTP/2 will be enabled for the metrics and webhook servers")
	flag.StringVar(&pluginSigningPolicyPath, "plugin-signing-policy", signing.DefaultPolicyPath,
		"Path to the plugin signing policy file. A missing file means no signing "+
			"is required; an unreadable or invalid one makes the operator fail closed.")
	opts := zap.Options{
		Development: true,
	}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))

	// The signing policy is read once at startup: it is operator configuration
	// (a ConfigMap mount), not per-plugin data, and the chart annotates the pod
	// template with its checksum so a change rolls the operator.
	//
	// A bad policy must not silently mean "no trust configured" — that would
	// fail open every plugin. Log it and hand the reconciler a policy that
	// requires a signature with nothing trusted, plus the error, so plugin
	// status can say why nothing verifies.
	signingPolicy, signingPolicyErr := signing.LoadPolicy(pluginSigningPolicyPath)
	if signingPolicyErr != nil {
		setupLog.Error(signingPolicyErr, "Invalid plugin signing policy; failing closed",
			"path", pluginSigningPolicyPath)
		signingPolicy = &signing.Policy{RequireSignature: true}
	} else {
		setupLog.Info("Loaded plugin signing policy",
			"path", pluginSigningPolicyPath,
			"requireSignature", signingPolicy.RequireSignature,
			"keys", len(signingPolicy.Keys),
			"keyless", len(signingPolicy.Keyless),
			"hash", signingPolicy.Hash())
	}

	podNamespace := os.Getenv("POD_NAMESPACE")
	var registryKeychain authn.Keychain

	// Create the verifier from the signing policy. Registry credentials are
	// only needed when a policy can actually verify a signature.
	var verifier signing.Verifier
	var verifierErr error
	if signingPolicy != nil {
		// Registry auth for signature verification
		// (PLUGIN_REGISTRY_AUTH_SECRETS, rendered from
		// plugins.signing.registryAuthSecrets): the named docker-server Secrets
		// in the operator's namespace become a keychain so signatures of images
		// in private registries can be verified. Empty keeps verification
		// anonymous, as before. The keychain reads and parses the Secrets once
		// at startup; restart the operator after rotating or replacing one.
		if secretNames := envList(os.Getenv("PLUGIN_REGISTRY_AUTH_SECRETS")); len(secretNames) > 0 {
			if podNamespace == "" {
				setupLog.Error(fmt.Errorf("POD_NAMESPACE is not set"),
					"PLUGIN_REGISTRY_AUTH_SECRETS requires POD_NAMESPACE; refusing to start")
				os.Exit(1)
			}
			kc, kcErr := buildRegistryKeychain(podNamespace, secretNames)
			if kcErr != nil {
				setupLog.Error(kcErr, "Failed to load registry auth Secrets; refusing to start",
					"secrets", strings.Join(secretNames, ","))
				os.Exit(1)
			}
			registryKeychain = kc
			setupLog.Info("Registry auth keychain enabled for signature verification",
				"namespace", podNamespace, "secrets", strings.Join(secretNames, ","))
		}

		verifier, verifierErr = signing.NewCosignVerifier(signingPolicy, registryKeychain)
		if verifierErr != nil {
			setupLog.Error(verifierErr, "Failed to create cosign verifier; failing closed",
				"path", pluginSigningPolicyPath)
			signingPolicyErr = verifierErr
		}
	}

	// if the enable-http2 flag is false (the default), http/2 should be disabled
	// due to its vulnerabilities. More specifically, disabling http/2 will
	// prevent from being vulnerable to the HTTP/2 Stream Cancellation and
	// Rapid Reset CVEs. For more information see:
	// - https://github.com/advisories/GHSA-qppj-fm5r-hxr3
	// - https://github.com/advisories/GHSA-4374-p667-p6c8
	disableHTTP2 := func(c *tls.Config) {
		setupLog.Info("Disabling HTTP/2")
		c.NextProtos = []string{"http/1.1"}
	}

	if !enableHTTP2 {
		tlsOpts = append(tlsOpts, disableHTTP2)
	}

	// Initial webhook TLS options
	webhookTLSOpts := tlsOpts
	webhookServerOptions := webhook.Options{
		TLSOpts: webhookTLSOpts,
	}

	if len(webhookCertPath) > 0 {
		setupLog.Info("Initializing webhook certificate watcher using provided certificates",
			"webhook-cert-path", webhookCertPath, "webhook-cert-name", webhookCertName, "webhook-cert-key", webhookCertKey)

		webhookServerOptions.CertDir = webhookCertPath
		webhookServerOptions.CertName = webhookCertName
		webhookServerOptions.KeyName = webhookCertKey
	}

	webhookServer := webhook.NewServer(webhookServerOptions)

	// Metrics endpoint is enabled in 'config/default/kustomization.yaml'. The Metrics options configure the server.
	// More info:
	// - https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.23.3/pkg/metrics/server
	// - https://book.kubebuilder.io/reference/metrics.html
	metricsServerOptions := metricsserver.Options{
		BindAddress:   metricsAddr,
		SecureServing: secureMetrics,
		TLSOpts:       tlsOpts,
	}

	if secureMetrics {
		// FilterProvider is used to protect the metrics endpoint with authn/authz.
		// These configurations ensure that only authorized users and service accounts
		// can access the metrics endpoint. The RBAC are configured in 'config/rbac/kustomization.yaml'. More info:
		// https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.23.3/pkg/metrics/filters#WithAuthenticationAndAuthorization
		metricsServerOptions.FilterProvider = filters.WithAuthenticationAndAuthorization
	}

	// If the certificate is not specified, controller-runtime will automatically
	// generate self-signed certificates for the metrics server. While convenient for development and testing,
	// this setup is not recommended for production.
	//
	// cert-manager is intentionally not used; certificates are provisioned by the Helm chart.
	if len(metricsCertPath) > 0 {
		setupLog.Info("Initializing metrics certificate watcher using provided certificates",
			"metrics-cert-path", metricsCertPath, "metrics-cert-name", metricsCertName, "metrics-cert-key", metricsCertKey)

		metricsServerOptions.CertDir = metricsCertPath
		metricsServerOptions.CertName = metricsCertName
		metricsServerOptions.KeyName = metricsCertKey
	}

	// Restrict the operator's watch scope to a single namespace when
	// POD_NAMESPACE is set (injected via the downward API in the Helm chart).
	// Without this, the manager creates cluster-scoped informers which fail
	// when the operator only has a namespaced Role (the default in the chart).
	if podNamespace == "" {
		setupLog.Info("POD_NAMESPACE not set; operator will run cluster-wide. Set POD_NAMESPACE to restrict to a single namespace.")
	}

	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsServerOptions,
		WebhookServer:          webhookServer,
		HealthProbeBindAddress: probeAddr,
		LeaderElection:         enableLeaderElection,
		LeaderElectionID:       "23ef7b7e.ainsel.dev",
		Cache: cache.Options{
			DefaultNamespaces: func() map[string]cache.Config {
				if podNamespace == "" {
					return nil
				}
				return map[string]cache.Config{podNamespace: {}}
			}(),
		},
		// LeaderElectionReleaseOnCancel defines if the leader should step down voluntarily
		// when the Manager ends. This requires the binary to immediately end when the
		// Manager is stopped, otherwise, this setting is unsafe. Setting this significantly
		// speeds up voluntary leader transitions as the new leader don't have to wait
		// LeaseDuration time first.
		//
		// In the default scaffold provided, the program ends immediately after
		// the manager stops, so would be fine to enable this option. However,
		// if you are doing or is intended to do any operation such as perform cleanups
		// after the manager stops then its usage might be unsafe.
		// LeaderElectionReleaseOnCancel: true,
	})
	if err != nil {
		setupLog.Error(err, "Failed to start manager")
		os.Exit(1)
	}

	if err := (&controller.WebhookConnectorReconciler{
		Client:                   mgr.GetClient(),
		Scheme:                   mgr.GetScheme(),
		HubURL:                   requireEnv("HUB_URL"),
		HubInternalSecret:        os.Getenv("HUB_INTERNAL_VALIDATE_SECRET"),
		ConnectorImagePullPolicy: connectorImagePullPolicy(),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to create controller", "controller", "WebhookConnector")
		os.Exit(1)
	}
	if err := (&controller.PluginReconciler{
		Client:           mgr.GetClient(),
		Scheme:           mgr.GetScheme(),
		SigningPolicy:    signingPolicy,
		SigningPolicyErr: signingPolicyErr,
		Verifier:         verifier,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to create controller", "controller", "Plugin")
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

	setupLog.Info("Starting manager")
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		setupLog.Error(err, "Failed to run manager")
		os.Exit(1)
	}
}

func requireEnv(key string) string {
	v := os.Getenv(key)
	if v == "" {
		setupLog.Error(fmt.Errorf("%s is required", key), "missing environment variable")
		os.Exit(1)
	}
	return v
}

// connectorImagePullPolicy resolves the pull policy applied to webhook-receiver
// connector pods from CONNECTOR_IMAGE_PULL_POLICY. Mutable tags (e.g. :dev) need
// Always to pick up newly built images; immutable release tags can use
// IfNotPresent. Unset or invalid values fall back to IfNotPresent, matching the
// Kubernetes default.
func connectorImagePullPolicy() corev1.PullPolicy {
	switch v := os.Getenv("CONNECTOR_IMAGE_PULL_POLICY"); v {
	case string(corev1.PullAlways), string(corev1.PullNever), string(corev1.PullIfNotPresent):
		return corev1.PullPolicy(v)
	case "":
		return corev1.PullIfNotPresent
	default:
		setupLog.Info("invalid CONNECTOR_IMAGE_PULL_POLICY, defaulting to IfNotPresent", "value", v)
		return corev1.PullIfNotPresent
	}
}

// envList splits a comma-separated environment variable value into trimmed,
// non-empty entries. An empty value yields nil.
func envList(value string) []string {
	v := strings.TrimSpace(value)
	if v == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(v, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

// buildRegistryKeychain builds a go-containerregistry keychain from the named
// docker-server Secrets (scoped to namespace) so registry reads during plugin
// signature verification can authenticate. The operator's own ServiceAccount
// is deliberately not consulted: the chart names the pull Secrets to use.
func buildRegistryKeychain(namespace string, secretNames []string) (authn.Keychain, error) {
	restConfig, err := ctrl.GetConfig()
	if err != nil {
		return nil, fmt.Errorf("load kubernetes config: %w", err)
	}
	clientset, err := kubernetes.NewForConfig(restConfig)
	if err != nil {
		return nil, fmt.Errorf("create kubernetes client: %w", err)
	}
	kc, err := registryKeychainFromClient(context.Background(), clientset, namespace, secretNames)
	if err != nil {
		return nil, err
	}
	return kc, nil
}

// registryKeychainFromClient loads the named docker-server Secrets and builds
// a keychain from them. Looking up each Secret explicitly is important:
// authn/kubernetes.New ignores missing Secrets, which would silently turn an
// explicitly configured private-registry verification into anonymous access.
func registryKeychainFromClient(ctx context.Context, clientset kubernetes.Interface, namespace string, secretNames []string) (authn.Keychain, error) {
	secrets := make([]corev1.Secret, 0, len(secretNames))
	for _, name := range secretNames {
		secret, err := clientset.CoreV1().Secrets(namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, fmt.Errorf("get registry auth secret %s/%s: %w", namespace, name, err)
		}
		configKey := corev1.DockerConfigJsonKey
		if secret.Type == corev1.SecretTypeDockercfg {
			configKey = corev1.DockerConfigKey
		} else if secret.Type != corev1.SecretTypeDockerConfigJson {
			return nil, fmt.Errorf("registry auth secret %s/%s has type %q; want %q or %q", namespace, name, secret.Type, corev1.SecretTypeDockerConfigJson, corev1.SecretTypeDockercfg)
		}
		if len(secret.Data[configKey]) == 0 {
			return nil, fmt.Errorf("registry auth secret %s/%s has no %q data", namespace, name, configKey)
		}
		secrets = append(secrets, *secret)
	}
	kc, err := k8sauth.NewFromPullSecrets(ctx, secrets)
	if err != nil {
		return nil, fmt.Errorf("build registry auth keychain: %w", err)
	}
	return kc, nil
}
