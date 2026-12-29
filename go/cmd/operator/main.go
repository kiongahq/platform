package main

import (
	"flag"
	"github.com/kiongahq/platform/internal/runtimeconfig"
	"log"
	"os"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/discovery"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/kiongahq/platform/internal/functrigger"
	"github.com/kiongahq/platform/internal/integrations"
	platformoperator "github.com/kiongahq/platform/internal/operator"
	kiongav1 "github.com/kiongahq/platform/pkg/kube/v1alpha1"
)

func main() {
	// A function's schedule CronJob runs this image with the invoke
	// subcommand; it needs none of the operator's configuration.
	if len(os.Args) > 1 && os.Args[1] == functrigger.Command {
		os.Exit(functrigger.Main(os.Args[2:], os.Stdout, os.Stderr))
	}
	if err := runtimeconfig.Load(); err != nil {
		log.Fatal(err)
	}
	var metricsAddress, probeAddress string
	var leaderElection bool
	flag.StringVar(&metricsAddress, "metrics-bind-address", ":8080", "Metrics endpoint address")
	flag.StringVar(&probeAddress, "health-probe-bind-address", ":8082", "Health endpoint address")
	flag.BoolVar(&leaderElection, "leader-elect", true, "Enable leader election")
	flag.Parse()
	ctrl.SetLogger(zap.New(zap.UseDevMode(os.Getenv("ENVIRONMENT") != "production")))
	scheme := runtime.NewScheme()
	must(clientgoscheme.AddToScheme(scheme))
	must(appsv1.AddToScheme(scheme))
	must(corev1.AddToScheme(scheme))
	must(kiongav1.AddToScheme(scheme))
	cacheOptions := cache.Options{}
	if target := os.Getenv("KIONGA_TARGET_NAMESPACE"); target != "" {
		cacheOptions.DefaultNamespaces = map[string]cache.Config{target: {}, os.Getenv("KIONGA_CONTROL_NAMESPACE"): {}}
		if os.Getenv("KIONGA_CONTROL_NAMESPACE") == "" {
			log.Fatal("KIONGA_CONTROL_NAMESPACE is required with namespace-scoped operator")
		}
	}
	manager, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Cache:  cacheOptions,
		Scheme: scheme, LeaderElection: leaderElection, LeaderElectionID: "kionga-operator.kionga.dev",
		HealthProbeBindAddress: probeAddress, Metrics: metricsserver.Options{BindAddress: metricsAddress},
	})
	must(err)
	// Private registries: Secret names in each workload namespace, referenced
	// by every pod the operator creates.
	pullSecrets := platformoperator.ParseImagePullSecrets(os.Getenv("KIONGA_IMAGE_PULL_SECRETS"))
	workloads, err := platformoperator.LoadWorkloadConfig(os.Getenv)
	must(err)
	// KEDA's HTTP add-on and KServe are optional. Detect them once; a missing
	// one degrades the affected resources with a status condition.
	discoveryClient, err := discovery.NewDiscoveryClientForConfig(manager.GetConfig())
	must(err)
	capabilities, err := platformoperator.DetectCapabilities(discoveryClient)
	must(err)
	log.Printf("cluster capabilities: %s", capabilities)
	must((&platformoperator.AgentReconciler{Client: manager.GetClient(), TraceProxyImage: env("TRACE_PROXY_IMAGE", "ghcr.io/kiongahq/trace-proxy:latest"), LangflowSidecarImage: env("LANGFLOW_SIDECAR_IMAGE", "ghcr.io/kiongahq/langflow-sidecar:latest"), GatewayURL: env("KIONGA_URL", "http://kionga-gateway.kionga-system:8080"),
		ImagePullSecrets: pullSecrets, ProviderKeySecret: os.Getenv("KIONGA_LLM_PROVIDER_SECRET"), Config: workloads, Capabilities: capabilities}).SetupWithManager(manager))
	must((&platformoperator.WorkspaceReconciler{
		Client: manager.GetClient(), WorkbenchImage: env("WORKBENCH_IMAGE", "ghcr.io/kiongahq/jupyter:latest"),
		IDEImage: env("IDE_IMAGE", "ghcr.io/kiongahq/ide:latest"), LangflowImage: env("LANGFLOW_IMAGE", "ghcr.io/kiongahq/langflow:latest"), LangflowSidecarImage: env("LANGFLOW_SIDECAR_IMAGE", "ghcr.io/kiongahq/langflow-sidecar:latest"), GatewayURL: env("KIONGA_URL", "http://kionga-gateway.kionga-system:8080"),
		FeatureURL: env("WORKSPACE_FEATURE_URL", "http://kionga-feature-gateway.kionga-system:8083"), StorageURL: env("WORKSPACE_STORAGE_URL", "http://kionga-storage-proxy.kionga-system:8084"),
		MLflowURL: env("WORKSPACE_MLFLOW_URL", "http://mlflow.kionga-system:5000"), PrefectURL: env("WORKSPACE_PREFECT_URL", "http://prefect-server.kionga-system:4200/api"),
		LangfuseURL: env("WORKSPACE_LANGFUSE_URL", "http://langfuse.kionga-system:3000"), KafkaRESTURL: env("WORKSPACE_KAFKA_REST_URL", "http://kafka-rest.kionga-system:8082"),
		StorageClass:          os.Getenv("WORKSPACE_STORAGE_CLASS"),
		AllowedStorageClasses: platformoperator.ParseStorageClasses(os.Getenv("WORKSPACE_ALLOWED_STORAGE_CLASSES")),
		ImagePullSecrets:      pullSecrets,
	}).SetupWithManager(manager))
	for _, kind := range []platformoperator.WorkloadKind{platformoperator.ApplicationKind, platformoperator.FunctionKind} {
		must((&platformoperator.WorkloadReconciler{Client: manager.GetClient(), Kind: kind, Config: workloads, Capabilities: capabilities}).SetupWithManager(manager))
	}
	if capabilities.ImageBuilds {
		must((&platformoperator.ImageBuildReconciler{Client: manager.GetClient(), Live: manager.GetAPIReader(), Config: workloads}).SetupWithManager(manager))
	} else {
		log.Printf("image builds are off: the cluster has no KiongaImageBuild definition; upgrade the Kionga chart")
	}
	mlflow := integrations.NewMLflow(os.Getenv("MLFLOW_URL"), os.Getenv("MLFLOW_TOKEN"))
	must((&platformoperator.ModelPromotionReconciler{Client: manager.GetClient(), MLflow: mlflow}).SetupWithManager(manager))
	must((&platformoperator.ModelDeploymentReconciler{
		Client: manager.GetClient(), MLflow: mlflow, Capabilities: capabilities,
		Storage: platformoperator.ModelStorageConfig{
			CredentialsSecret: os.Getenv("KIONGA_MODEL_STORAGE_SECRET"), Endpoint: os.Getenv("KIONGA_MODEL_S3_ENDPOINT"),
			UseHTTPS: os.Getenv("KIONGA_MODEL_S3_USE_HTTPS"), Region: os.Getenv("KIONGA_MODEL_S3_REGION"),
			ArtifactsDestination: os.Getenv("KIONGA_MLFLOW_ARTIFACTS_DESTINATION"), DeploymentMode: os.Getenv("KIONGA_KSERVE_DEPLOYMENT_MODE"),
		},
	}).SetupWithManager(manager))
	must(manager.AddHealthzCheck("healthz", healthz.Ping))
	must(manager.AddReadyzCheck("readyz", healthz.Ping))
	log.Printf("starting kionga Kubernetes operator")
	must(manager.Start(ctrl.SetupSignalHandler()))
}

func must(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

func env(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}
