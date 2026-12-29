package operator

import (
	"context"
	"crypto/sha256"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	kiongav1 "github.com/kiongahq/platform/pkg/kube/v1alpha1"
)

const (
	buildContainer = "buildkit"
	// buildScript runs a daemonless rootless BuildKit build and writes only the
	// pushed image digest to the termination message, where the operator
	// reads it. The build arguments arrive as "$@", never through the shell.
	buildScript = `set -eu
buildctl-daemonless.sh build "$@" --metadata-file /tmp/kionga-build/metadata.json
digest=$(tr -d ' \n\t' < /tmp/kionga-build/metadata.json | sed -n 's/.*"containerimage.digest":"\(sha256:[0-9a-f]\{64\}\)".*/\1/p')
test -n "$digest"
printf '%s' "$digest" > /dev/termination-log
`
)

// digestGrace is how long a completed build may go without a readable
// digest before the operator calls it failed.
const digestGrace = 2 * time.Minute

var digestPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// BuildJobName is the Job that builds one source revision of a workload.
func BuildJobName(workload, sourceHash string) string { return workload + "-build-" + sourceHash }

// SourceHash identifies a build request: the source fields plus
// spec.restartedAt, so a redeploy of a moving ref builds again.
func SourceHash(source *kiongav1.SourceSpec, redeploy string) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{source.Git, source.Ref, source.ContextDir, source.Dockerfile, redeploy}, "\x00")))
	return fmt.Sprintf("%x", sum)[:10]
}

// BuildContext is the BuildKit Git context: <url>#<ref>:<dir>.
func BuildContext(source *kiongav1.SourceSpec) string {
	if source.Ref == "" && source.ContextDir == "" {
		return source.Git
	}
	value := source.Git + "#" + source.Ref
	if source.ContextDir != "" {
		value += ":" + strings.Trim(source.ContextDir, "/")
	}
	return value
}

// BuildRepository is the image repository builds of a workload push to.
func BuildRepository(registry, namespace, workload string) string {
	return registry + "/" + namespace + "-" + workload
}

// resolveImage returns the image the Deployment should run. For a prebuilt
// image that is spec.image. For a source workload it drives the build Job
// and returns the last successfully built digest, or "" when no build has
// succeeded yet.
func (r *WorkloadReconciler) resolveImage(ctx context.Context, object client.Object, spec *kiongav1.WorkloadSpec, status *kiongav1.WorkloadStatus) (string, error) {
	if spec.Source == nil {
		// An image workload has no build. A build left from when it had a
		// source says nothing about it.
		apimeta.RemoveStatusCondition(&status.Conditions, ConditionBuild)
		status.LastBuild = nil
		return spec.Image, nil
	}
	if err := validateGitURL(spec.Source.Git); err != nil {
		return "", err
	}
	if r.Config.Build.Registry == "" {
		return "", invalid("BuildNotConfigured", "source builds need KIONGA_BUILD_REGISTRY on the operator")
	}
	hash := SourceHash(spec.Source, spec.RestartedAt)
	current := status.Image
	if build := status.LastBuild; build != nil && build.SourceHash == hash && build.Phase == "Succeeded" && build.Image != "" {
		return build.Image, nil
	}
	if build := status.LastBuild; build != nil && build.SourceHash == hash && build.Phase == "Failed" {
		// A failed build of this exact source is final until the source or
		// the redeploy annotation changes. Keep serving the previous image.
		return current, nil
	}
	name := BuildJobName(object.GetName(), hash)
	var job batchv1.Job
	err := r.Get(ctx, client.ObjectKey{Name: name, Namespace: object.GetNamespace()}, &job)
	if apierrors.IsNotFound(err) {
		created := r.buildJob(object, spec.Source, name, hash)
		if err := controllerutil.SetControllerReference(object, created, r.Scheme()); err != nil {
			return "", err
		}
		if err := r.Create(ctx, created); err != nil && !apierrors.IsAlreadyExists(err) {
			return "", err
		}
		started := r.now()
		status.LastBuild = &kiongav1.BuildStatus{Name: name, SourceHash: hash, Phase: "Running", StartedAt: &started, Message: "build started"}
		r.setBuildCondition(object, status, metav1.ConditionUnknown, "Building", "building "+BuildContext(spec.Source))
		return current, nil
	}
	if err != nil {
		return "", err
	}
	build := &kiongav1.BuildStatus{Name: name, SourceHash: hash, Phase: "Running", StartedAt: job.Status.StartTime, Message: "build running"}
	if status.LastBuild != nil && status.LastBuild.Name == name && build.StartedAt == nil {
		build.StartedAt = status.LastBuild.StartedAt
	}
	status.LastBuild = build
	switch {
	case jobFinished(&job, batchv1.JobComplete):
		build.CompletedAt = job.Status.CompletionTime
		digest, err := buildDigest(ctx, r, &job)
		if err != nil {
			return "", err
		}
		if digest == "" && job.Status.CompletionTime != nil && r.now().Sub(job.Status.CompletionTime.Time) < digestGrace {
			// The pod cache can trail the Job's Complete condition.
			build.Message = "build complete; reading the image digest"
			return current, nil
		}
		if digest == "" {
			build.Phase, build.Message = "Failed", "the build finished without reporting an image digest"
			r.setBuildCondition(object, status, metav1.ConditionFalse, "NoDigest", build.Message)
			return current, nil
		}
		build.Phase, build.Message = "Succeeded", "pushed "+digest
		build.Image = BuildRepository(r.Config.Build.Registry, object.GetNamespace(), object.GetName()) + "@" + digest
		r.setBuildCondition(object, status, metav1.ConditionTrue, "Built", "built "+build.Image)
		return build.Image, nil
	case jobFailure(&job) != nil:
		now := r.now()
		build.CompletedAt = &now
		build.Phase, build.Message = "Failed", "the build failed; see the logs of Job "+name
		if reason := jobFailure(&job).Message; reason != "" {
			build.Message = "the build failed: " + reason
		}
		r.setBuildCondition(object, status, metav1.ConditionFalse, "BuildFailed", build.Message)
		return current, nil
	default:
		r.setBuildCondition(object, status, metav1.ConditionUnknown, "Building", "building "+BuildContext(spec.Source))
		return current, nil
	}
}

// unbuiltSource reports a source workload whose current source (and redeploy
// request) has no built image: the build is running, or it failed. It returns
// the phase and the Ready condition for that, or nil when the spec has an
// image or its build succeeded. Ready for a generation must mean the pods run
// the image built for it, so a Deployment that still runs an earlier build is
// never Ready here. previous says what became of that earlier build; it is
// empty when there is none.
func unbuiltSource(spec *kiongav1.WorkloadSpec, status *kiongav1.WorkloadStatus, previous string) (string, *metav1.Condition) {
	build := status.LastBuild
	if spec.Source == nil || build == nil || build.SourceHash != SourceHash(spec.Source, spec.RestartedAt) {
		return "", nil
	}
	sentence := func(text string) string {
		if previous == "" {
			return text
		}
		return strings.TrimRight(text, ".") + ". " + previous
	}
	switch build.Phase {
	case "Running":
		return "Building", &metav1.Condition{Type: ConditionReady, Status: metav1.ConditionFalse, Reason: "Building", Message: sentence("building " + BuildContext(spec.Source))}
	case "Failed":
		return "Failed", &metav1.Condition{Type: ConditionReady, Status: metav1.ConditionFalse, Reason: "BuildFailed", Message: sentence(build.Message)}
	}
	return "", nil
}

func (r *WorkloadReconciler) setBuildCondition(object client.Object, status *kiongav1.WorkloadStatus, value metav1.ConditionStatus, reason, message string) {
	apimeta.SetStatusCondition(&status.Conditions, metav1.Condition{Type: ConditionBuild, Status: value, Reason: reason, Message: message, ObservedGeneration: object.GetGeneration()})
}

// buildKept is how long the Job of a build stays after its end, for the log.
const buildKept = 24 * time.Hour

// jobFailure returns the condition that says why a Job failed, or nil. From
// Kubernetes 1.31 on FailureTarget says it first. Failed follows once the pod
// has stopped, which a node that is gone never reports.
func jobFailure(job *batchv1.Job) *batchv1.JobCondition {
	for i, condition := range job.Status.Conditions {
		if (condition.Type == batchv1.JobFailed || condition.Type == batchv1.JobFailureTarget) && condition.Status == corev1.ConditionTrue {
			return &job.Status.Conditions[i]
		}
	}
	return nil
}

func jobFinished(job *batchv1.Job, kind batchv1.JobConditionType) bool {
	for _, condition := range job.Status.Conditions {
		if condition.Type == kind && condition.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}

// buildDigest reads the digest the build script wrote to its termination
// message.
func buildDigest(ctx context.Context, reader client.Reader, job *batchv1.Job) (string, error) {
	pods, err := buildPods(ctx, reader, job)
	return podDigest(pods), err
}

func podDigest(pods []corev1.Pod) string {
	for _, pod := range pods {
		for _, container := range pod.Status.ContainerStatuses {
			terminated := container.State.Terminated
			if container.Name != buildContainer || terminated == nil || terminated.ExitCode != 0 {
				continue
			}
			if digest := strings.TrimSpace(terminated.Message); digestPattern.MatchString(digest) {
				return digest
			}
		}
	}
	return ""
}

// buildRequest is one image to build and push, whoever asked for it:
// applications, functions and image builds share newBuildJob.
type buildRequest struct {
	name, namespace string
	// labels are added to the ones every build carries; the chart's network
	// policy selects build pods by those. annotations go on the Job and its pod.
	labels, annotations map[string]string
	repository, tag     string
	// inputs are the buildctl arguments that say what to build. They reach
	// buildctl as they are, one element each, never through a shell.
	inputs  []string
	volumes []corev1.Volume
	mounts  []corev1.VolumeMount
}

// gitInputs are the buildctl arguments for a Git source.
func gitInputs(source *kiongav1.SourceSpec) []string {
	inputs := []string{"--opt", "context=" + BuildContext(source)}
	if source.Dockerfile != "" {
		inputs = append(inputs, "--opt", "filename="+source.Dockerfile)
	}
	return inputs
}

func (r *WorkloadReconciler) buildJob(object client.Object, source *kiongav1.SourceSpec, name, hash string) *batchv1.Job {
	return newBuildJob(r.Config, buildRequest{
		name: name, namespace: object.GetNamespace(),
		labels:     map[string]string{"kionga.dev/workload": object.GetName(), "kionga.dev/source-hash": hash},
		repository: BuildRepository(r.Config.Build.Registry, object.GetNamespace(), object.GetName()), tag: hash,
		inputs: gitInputs(source),
	})
}

// newBuildJob is the rootless BuildKit Job for one image.
func newBuildJob(workloads WorkloadConfig, request buildRequest) *batchv1.Job {
	config := workloads.Build
	output := "type=image,name=" + request.repository + ":" + request.tag + ",push=true"
	if config.Insecure {
		output += ",registry.insecure=true"
	}
	args := append([]string{"--frontend", "dockerfile.v0"}, request.inputs...)
	args = append(args, "--output", output)
	for i := range args {
		// The kubelet replaces $(NAME) in a command with the container's
		// environment, which holds cluster addresses. $$ is a literal $.
		args[i] = strings.ReplaceAll(args[i], "$", "$$")
	}
	backoff, deadline, ttl := int32(0), int64(3600), int32(buildKept/time.Second)
	user, automount := int64(1000), false
	volumes := []corev1.Volume{
		{Name: "buildkitd", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
		{Name: "metadata", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
	}
	mounts := []corev1.VolumeMount{
		{Name: "buildkitd", MountPath: "/home/user/.local/share/buildkit"},
		{Name: "metadata", MountPath: "/tmp/kionga-build"},
	}
	env := []corev1.EnvVar{{Name: "BUILDKITD_FLAGS", Value: "--oci-worker-no-process-sandbox"}}
	if config.PushSecret != "" {
		volumes = append(volumes, corev1.Volume{Name: "push", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
			SecretName: config.PushSecret, Items: []corev1.KeyToPath{{Key: corev1.DockerConfigJsonKey, Path: "config.json"}},
		}}})
		mounts = append(mounts, corev1.VolumeMount{Name: "push", MountPath: "/home/user/.docker", ReadOnly: true})
		env = append(env, corev1.EnvVar{Name: "DOCKER_CONFIG", Value: "/home/user/.docker"})
	}
	volumes = append(volumes, request.volumes...)
	mounts = append(mounts, request.mounts...)
	labels := map[string]string{"app.kubernetes.io/managed-by": "kionga-operator", "app.kubernetes.io/component": "build"}
	maps.Copy(labels, request.labels)
	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: request.name, Namespace: request.namespace, Labels: labels, Annotations: request.annotations},
		Spec: batchv1.JobSpec{
			BackoffLimit: &backoff, ActiveDeadlineSeconds: &deadline, TTLSecondsAfterFinished: &ttl,
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels, Annotations: request.annotations},
				Spec: corev1.PodSpec{
					RestartPolicy:                corev1.RestartPolicyNever,
					AutomountServiceAccountToken: &automount,
					ImagePullSecrets:             workloads.ImagePullSecrets,
					Volumes:                      volumes,
					Containers: []corev1.Container{{
						Name: buildContainer, Image: config.Image,
						Command: append([]string{"sh", "-c", buildScript, "kionga-build"}, args...),
						Env:     env, VolumeMounts: mounts,
						TerminationMessagePolicy: corev1.TerminationMessageReadFile,
						Resources: corev1.ResourceRequirements{
							Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("500m"), corev1.ResourceMemory: resource.MustParse("1Gi")},
							Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2"), corev1.ResourceMemory: resource.MustParse("4Gi")},
						},
						// Rootless BuildKit needs user namespaces: an unconfined
						// seccomp and AppArmor profile, never privileged mode.
						SecurityContext: &corev1.SecurityContext{
							RunAsUser: &user, RunAsGroup: &user,
							SeccompProfile:  &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeUnconfined},
							AppArmorProfile: &corev1.AppArmorProfile{Type: corev1.AppArmorProfileTypeUnconfined},
						},
					}},
				},
			},
		},
	}
}

// validateGitURL accepts public HTTPS repositories only. Builds carry no Git
// credentials, so an SSH URL could never clone, and credentials in the URL
// would sit in the custom resource and the Job spec in plain text. The CRD
// schema enforces the same rule; this covers objects written before it.
func validateGitURL(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil || parsed.Fragment != "" || strings.ContainsAny(raw, "#@ \t\n") {
		return invalid("UnsupportedSource", "source.git must be a public https:// URL without credentials, got %q", raw)
	}
	return nil
}
