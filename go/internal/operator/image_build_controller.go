package operator

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	kiongav1 "github.com/kiongahq/platform/pkg/kube/v1alpha1"
)

const (
	// ImageBuildLabel names the KiongaImageBuild on its Job and pod.
	ImageBuildLabel = "kionga.dev/image-build"
	// MaxImageBuildNameLength leaves room for the Job suffix inside a
	// 63-character label.
	MaxImageBuildNameLength = 57

	// imageRepositoryAnnotation keeps where a Job pushes to on the Job: the
	// operator's registry may be set to another one before the Job finishes.
	imageRepositoryAnnotation = "kionga.dev/image-repository"

	imageBuildSuffix = "-image"
	// imageBuildPoll is how often a waiting build looks for a free slot. A
	// finished Job also wakes the build that owns it, not the ones waiting.
	imageBuildPoll = 10 * time.Second
	// imageBuildClaim is how long a recorded start waits for its Job, in case
	// the answer to its creation was lost. After that the build may have run
	// and nobody can tell, so it is never repeated.
	imageBuildClaim = time.Minute
	// imageBuildStopPoll is how often a cancelled build looks whether its
	// container has stopped, which Kubernetes gives half a minute.
	imageBuildStopPoll = 2 * time.Second
	// imageBuildStop is how long it waits for that. A node that is gone never
	// says so, and then the Job is deleted all the same.
	imageBuildStop = 2 * time.Minute
	// imageBuildStartLimit is how long Kubernetes may refuse to start a build.
	imageBuildStartLimit = time.Hour
	// conditionStartRefused is set while Kubernetes refuses a build's Job.
	conditionStartRefused = "StartRefused"
	// conditionStopping says since when a cancelled build stops.
	conditionStopping = "Stopping"

	inlineDockerfileDir = "/run/kionga-dockerfile"
	inlineContextDir    = "/run/kionga-context"
	gitTokenDir         = "/run/kionga-git"
)

var (
	imageRepository = regexp.MustCompile(`^[a-z0-9]+((\.|-+)[a-z0-9]+)*$`)
	buildArgName    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	sourcePath      = regexp.MustCompile(`^[A-Za-z0-9._/-]*$`)
	gitHost         = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?(:[0-9]{1,5})?$`)
)

// ImageBuildReconciler runs KiongaImageBuild resources with the build Job
// that applications and functions use.
type ImageBuildReconciler struct {
	client.Client
	// Live reads from the API server, never the cache. The decisions that
	// start, stop or give up on a build use it: a cache that trails by a
	// moment would start a build twice or call a running one lost.
	Live   client.Reader
	Config WorkloadConfig
	Now    func() time.Time
}

func (r *ImageBuildReconciler) now() metav1.Time {
	if r.Now != nil {
		return metav1.NewTime(r.Now())
	}
	return metav1.Now()
}

// ImageBuildJobName is the Job, the ConfigMap with an inline Dockerfile and the
// Secret with the Git token of one image build. Build Jobs of workloads end in ten hexadecimal digits,
// so the two never share a name.
func ImageBuildJobName(build string) string { return build + imageBuildSuffix }

// ImageBuildRepository is the image repository an image build pushes to. The
// dots keep it apart from BuildRepository: a workload name has none.
func ImageBuildRepository(registry, namespace, repository string) string {
	return registry + "/" + namespace + ".images." + repository
}

func imageBuildFinal(phase string) bool {
	return phase == kiongav1.ImageBuildSucceeded || phase == kiongav1.ImageBuildFailed || phase == kiongav1.ImageBuildCancelled
}

func cancelRequested(build *kiongav1.KiongaImageBuild) bool {
	return build.Annotations[kiongav1.ImageBuildCancelAnnotation] == "true"
}

func (r *ImageBuildReconciler) Reconcile(ctx context.Context, request ctrl.Request) (ctrl.Result, error) {
	var build kiongav1.KiongaImageBuild
	if err := r.Get(ctx, request.NamespacedName, &build); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !build.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}
	if imageBuildFinal(build.Status.Phase) {
		// Owner references remove the Job, the ConfigMap and the token with the build. A
		// final phase never changes: the Job may be long gone.
		return r.removeJob(ctx, &build)
	}
	before := build.Status.DeepCopy()
	result, err := r.reconcile(ctx, &build)
	var bad errInvalid
	if errors.As(err, &bad) {
		r.finish(&build, kiongav1.ImageBuildFailed, bad.reason, bad.Error())
		result, err = ctrl.Result{}, nil
	}
	if err == nil && imageBuildFinal(build.Status.Phase) {
		err = r.dropToken(ctx, &build)
	}
	if err != nil {
		return ctrl.Result{}, err
	}
	build.Status.ObservedGeneration = build.Generation
	err = updateStatusIfChanged(ctx, r.Client, &build, before, &build.Status)
	if err == nil && imageBuildFinal(build.Status.Phase) {
		return r.removeJob(ctx, &build)
	}
	return result, err
}

func (r *ImageBuildReconciler) reconcile(ctx context.Context, build *kiongav1.KiongaImageBuild) (ctrl.Result, error) {
	name := ImageBuildJobName(build.Name)
	var job batchv1.Job
	err := r.Live.Get(ctx, client.ObjectKey{Name: name, Namespace: build.Namespace}, &job)
	if err != nil && !apierrors.IsNotFound(err) {
		return ctrl.Result{}, err
	}
	if err == nil {
		if !metav1.IsControlledBy(&job, build) {
			return ctrl.Result{}, invalid("NameTaken", "another Job in the namespace already has this build's name; start a new build")
		}
		return r.follow(ctx, build, &job)
	}
	claimed, started := build.Status.JobName != "", build.Status.StartedAt
	if claimed && build.Status.Phase != kiongav1.ImageBuildRunning && started != nil && r.now().Sub(started.Time) < imageBuildClaim {
		// The Job may still appear, and a cancel has to stop it then.
		return ctrl.Result{RequeueAfter: imageBuildPoll}, nil
	}
	if cancelRequested(build) {
		r.finish(build, kiongav1.ImageBuildCancelled, "Cancelled", "the build was cancelled")
		return ctrl.Result{}, nil
	}
	if claimed || build.Status.Phase == kiongav1.ImageBuildRunning {
		return ctrl.Result{}, invalid("JobMissing", "the build's Job is gone and left no result, so the result is unknown; start a new build")
	}
	return r.start(ctx, build, name)
}

// start waits for a free slot and creates the Job. The Job's name is recorded
// in the status first. Only a clear refusal takes that back: any other missing
// Job may have run.
func (r *ImageBuildReconciler) start(ctx context.Context, build *kiongav1.KiongaImageBuild, name string) (ctrl.Result, error) {
	if r.Config.Build.Registry == "" {
		return ctrl.Result{}, invalid("BuildNotConfigured", "image builds need a registry: KIONGA_BUILD_REGISTRY is not set on the operator")
	}
	if err := validateImageBuild(build); err != nil {
		return ctrl.Result{}, err
	}
	// Checked before the queue: a refused build may wait for a slot as well.
	if first := apimeta.FindStatusCondition(build.Status.Conditions, conditionStartRefused); first != nil && r.now().Sub(first.LastTransitionTime.Time) >= imageBuildStartLimit {
		return ctrl.Result{}, invalid(conditionStartRefused, "the build could not start in the hour after Kubernetes first refused it, because of a quota or a policy in the workload namespace, or too many requests; start a new build once that is solved")
	}
	token, err := r.checkGitSecret(ctx, build)
	if err != nil {
		return ctrl.Result{}, err
	}
	ahead, err := r.ahead(ctx, build)
	if err != nil {
		return ctrl.Result{}, err
	}
	if limit := r.Config.Build.concurrency(); ahead >= limit {
		r.report(build, kiongav1.ImageBuildPending, metav1.ConditionUnknown, "WaitingForSlot", fmt.Sprintf("waiting: this install runs %d image build(s) at a time", limit))
		return ctrl.Result{RequeueAfter: imageBuildPoll}, nil
	}
	if err := r.saveDockerfile(ctx, build, name); startRefused(err) {
		return r.refused(ctx, build, err), nil
	} else if err != nil {
		return ctrl.Result{}, err
	}
	tokenCopy, err := r.saveToken(ctx, build, name, token)
	if startRefused(err) {
		return r.refused(ctx, build, err), nil
	} else if err != nil {
		return ctrl.Result{}, err
	}
	job := r.job(build, name, tokenCopy)
	if err := controllerutil.SetControllerReference(build, job, r.Scheme()); err != nil {
		return ctrl.Result{}, err
	}
	started := r.now()
	build.Status.JobName, build.Status.StartedAt = name, &started
	build.Status.ObservedGeneration = build.Generation
	r.report(build, kiongav1.ImageBuildPending, metav1.ConditionUnknown, "Starting", "starting the build")
	if err := r.Status().Update(ctx, build); err != nil {
		return ctrl.Result{}, err
	}
	err = r.Create(ctx, job)
	switch {
	case apierrors.IsAlreadyExists(err):
		// An earlier attempt created it. The next pass reads and follows it.
		return ctrl.Result{RequeueAfter: time.Second}, nil
	case startRefused(err):
		// Kubernetes says that there is no Job, so the start is taken back. That
		// is written here: the status may now equal the one of the last attempt.
		build.Status.JobName, build.Status.StartedAt = "", nil
		result := r.refused(ctx, build, err)
		if err := r.Status().Update(ctx, build); err != nil {
			return ctrl.Result{}, err
		}
		return result, nil
	case apierrors.IsInvalid(err):
		log.FromContext(ctx).Error(err, "the build Job is invalid", "imageBuild", build.Name)
		return ctrl.Result{}, invalid("JobInvalid", "Kubernetes did not accept the build; the operator's log has the reason")
	case err != nil:
		return ctrl.Result{}, err
	}
	r.handOverToken(ctx, build, job)
	apimeta.RemoveStatusCondition(&build.Status.Conditions, conditionStartRefused)
	r.report(build, kiongav1.ImageBuildRunning, metav1.ConditionUnknown, "Building", "building")
	return ctrl.Result{}, nil
}

// startRefused reports an answer that says that Kubernetes created nothing: a
// quota, an admission policy or too many requests.
func startRefused(err error) bool {
	return apierrors.IsForbidden(err) || apierrors.IsTooManyRequests(err)
}

// refused reports that Kubernetes stopped a build before it has a Job. It can
// clear, so the build tries again, for an hour. The API server's text names
// internal objects, so it stays in the operator's log.
func (r *ImageBuildReconciler) refused(ctx context.Context, build *kiongav1.KiongaImageBuild, err error) ctrl.Result {
	log.FromContext(ctx).Error(err, "the build was refused", "imageBuild", build.Name)
	reason := "a quota or a policy in the workload namespace"
	if apierrors.IsTooManyRequests(err) {
		reason = "too many requests"
	}
	apimeta.SetStatusCondition(&build.Status.Conditions, metav1.Condition{Type: conditionStartRefused, Status: metav1.ConditionTrue, Reason: "Refused", Message: "Kubernetes refuses to start the build", LastTransitionTime: r.now(), ObservedGeneration: build.Generation})
	r.report(build, kiongav1.ImageBuildPending, metav1.ConditionUnknown, conditionStartRefused, "waiting: Kubernetes refuses to start the build, because of "+reason)
	return ctrl.Result{RequeueAfter: 3 * imageBuildPoll}
}

// succeeded finishes a build whose container ended well and named its image.
func (r *ImageBuildReconciler) succeeded(ctx context.Context, build *kiongav1.KiongaImageBuild, job *batchv1.Job) (bool, error) {
	digest, err := buildDigest(ctx, r.Live, job)
	if err != nil || digest == "" {
		return false, err
	}
	r.built(build, job, digest)
	return true, nil
}

func (r *ImageBuildReconciler) built(build *kiongav1.KiongaImageBuild, job *batchv1.Job, digest string) {
	build.Status.Image = job.Annotations[imageRepositoryAnnotation] + "@" + digest
	r.finish(build, kiongav1.ImageBuildSucceeded, "Built", "pushed "+digest)
	if job.Status.CompletionTime != nil {
		build.Status.CompletedAt = job.Status.CompletionTime
	}
}

// stopped looks at a build whose Job a cancel suspended. It returns the image if
// the build still pushed one, and whether no container works any more. Both come
// from one list of the pods: one that ends between two looks can be gone.
func (r *ImageBuildReconciler) stopped(ctx context.Context, build *kiongav1.KiongaImageBuild, job *batchv1.Job) (digest string, stopped bool, err error) {
	pods, err := buildPods(ctx, r.Live, job)
	if err != nil {
		return "", false, err
	}
	if digest := podDigest(pods); digest != "" {
		return digest, true, nil
	}
	// The wait has its own clock: what a Job says about itself, and whether it says
	// anything, depends on the version of Kubernetes.
	since := metav1.Condition{Type: conditionStopping, Status: metav1.ConditionTrue, Reason: "Cancelled", Message: "waiting for the container to stop", LastTransitionTime: r.now(), ObservedGeneration: build.Generation}
	apimeta.SetStatusCondition(&build.Status.Conditions, since)
	if since := apimeta.FindStatusCondition(build.Status.Conditions, conditionStopping); r.now().Sub(since.LastTransitionTime.Time) >= imageBuildStop {
		return "", true, nil
	}
	// Until its controller has seen that it is suspended, a Job can create a pod.
	// Kubernetes can count a pod that was stopped as failed.
	settled := jobFinished(job, batchv1.JobSuspended) || jobFailure(job) != nil
	return "", settled && !slices.ContainsFunc(pods, func(pod corev1.Pod) bool {
		return pod.Status.Phase != corev1.PodSucceeded && pod.Status.Phase != corev1.PodFailed
	}), nil
}

// removeJob deletes the Job of a build whose outcome is stored, where Kubernetes
// does not. Until then the Job and its pod are what an operator that starts again
// reads the outcome from.
func (r *ImageBuildReconciler) removeJob(ctx context.Context, build *kiongav1.KiongaImageBuild) (ctrl.Result, error) {
	reader := client.Reader(r.Client)
	if cancelRequested(build) {
		reader = r.Live // it was suspended a moment ago
	}
	var job batchv1.Job
	err := reader.Get(ctx, client.ObjectKey{Name: ImageBuildJobName(build.Name), Namespace: build.Namespace}, &job)
	if err != nil || !metav1.IsControlledBy(&job, build) {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	complete := jobFinished(&job, batchv1.JobComplete)
	// A cancel suspended it. One that completed all the same keeps its log.
	stopped := cancelRequested(build) && suspended(&job) && !(complete && build.Status.Phase == kiongav1.ImageBuildSucceeded)
	if !stopped {
		if complete || jobFinished(&job, batchv1.JobFailed) || build.Status.CompletedAt == nil {
			return ctrl.Result{}, nil // Kubernetes deletes it a day after its end
		}
		// On a node that is gone it never ends, and would keep its token for good.
		if left := buildKept - r.now().Sub(build.Status.CompletedAt.Time); left > 0 {
			return ctrl.Result{RequeueAfter: left}, nil
		}
	}
	return ctrl.Result{}, client.IgnoreNotFound(r.Delete(ctx, &job, client.PropagationPolicy(metav1.DeletePropagationBackground), client.Preconditions{UID: &job.UID}))
}

func suspended(job *batchv1.Job) bool { return job.Spec.Suspend != nil && *job.Spec.Suspend }

// follow turns the state of an existing Job into status.
func (r *ImageBuildReconciler) follow(ctx context.Context, build *kiongav1.KiongaImageBuild, job *batchv1.Job) (ctrl.Result, error) {
	r.handOverToken(ctx, build, job)
	build.Status.JobName = job.Name
	if job.Status.StartTime != nil {
		build.Status.StartedAt = job.Status.StartTime
	}
	cancelled := func() {
		r.finish(build, kiongav1.ImageBuildCancelled, "Cancelled", "the build was cancelled")
	}
	stopping := cancelRequested(build) && suspended(job)
	switch {
	case jobFinished(job, batchv1.JobComplete):
		// A finished build keeps its image even when a cancel arrived late.
		if done, err := r.succeeded(ctx, build, job); done || err != nil {
			return ctrl.Result{}, err
		}
		if stopping { // it ended in the last moment, and its pod is gone
			cancelled()
			return ctrl.Result{}, nil
		}
		if job.Status.CompletionTime != nil && r.now().Sub(job.Status.CompletionTime.Time) < digestGrace {
			r.report(build, kiongav1.ImageBuildRunning, metav1.ConditionUnknown, "Building", "build complete; reading the image digest")
			return ctrl.Result{RequeueAfter: imageBuildPoll}, nil
		}
		return ctrl.Result{}, invalid("NoDigest", "the build finished without reporting an image digest; start a new build")
	case jobFailure(job) != nil && !stopping:
		reason, message, err := r.failure(ctx, job)
		if err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, invalid(reason, "%s", message)
	case stopping:
		digest, stopped, err := r.stopped(ctx, build, job)
		switch {
		case err != nil:
			return ctrl.Result{}, err
		case digest != "":
			r.built(build, job, digest)
			return ctrl.Result{}, nil
		case stopped:
			cancelled()
			return ctrl.Result{}, nil
		}
		return ctrl.Result{RequeueAfter: imageBuildStopPoll}, nil
	case cancelRequested(build):
		// The pod knows of its image before the Job does.
		if done, err := r.succeeded(ctx, build, job); done || err != nil {
			return ctrl.Result{}, err
		}
		// A suspended Job stops its pod and stays, with a pod that has ended. So
		// nothing is lost when the operator stops as well. A Job that changed
		// since it was read is a conflict, and is read again.
		suspend := true
		job.Spec.Suspend = &suspend
		if err := r.Update(ctx, job); err != nil {
			return ctrl.Result{}, err
		}
		r.report(build, kiongav1.ImageBuildRunning, metav1.ConditionUnknown, "Stopping", "stopping the build")
		return ctrl.Result{RequeueAfter: imageBuildStopPoll}, nil
	}
	message, err := r.progress(ctx, job)
	if err != nil {
		return ctrl.Result{}, err
	}
	r.report(build, kiongav1.ImageBuildRunning, metav1.ConditionUnknown, "Building", message)
	return ctrl.Result{RequeueAfter: 3 * imageBuildPoll}, nil
}

// ahead counts the image builds that hold or are owed a slot before this one:
// every unfinished build Job, and every older build still waiting. A build that
// Kubernetes refuses to start holds nobody up. Jobs are read live and one worker
// reconciles, so two builds never take one slot.
func (r *ImageBuildReconciler) ahead(ctx context.Context, build *kiongav1.KiongaImageBuild) (int, error) {
	var jobs batchv1.JobList
	if err := r.Live.List(ctx, &jobs, client.InNamespace(build.Namespace), client.HasLabels{ImageBuildLabel}); err != nil {
		return 0, err
	}
	busy := map[string]bool{}
	for i := range jobs.Items {
		job := &jobs.Items[i]
		if jobFinished(job, batchv1.JobComplete) || jobFinished(job, batchv1.JobFailed) {
			continue
		}
		// The pod of a build that failed still ends. One on a node that is gone never
		// does, and would hold the slot for good.
		if failure := jobFailure(job); failure == nil || r.now().Sub(failure.LastTransitionTime.Time) < imageBuildStop {
			busy[job.Labels[ImageBuildLabel]] = true
		}
	}
	var builds kiongav1.KiongaImageBuildList
	if err := r.Live.List(ctx, &builds, client.InNamespace(build.Namespace)); err != nil {
		return 0, err
	}
	for i := range builds.Items {
		other := &builds.Items[i]
		if other.Name == build.Name || imageBuildFinal(other.Status.Phase) || !other.DeletionTimestamp.IsZero() || cancelRequested(other) {
			continue
		}
		if other.Status.JobName == "" && apimeta.IsStatusConditionTrue(other.Status.Conditions, conditionStartRefused) {
			continue
		}
		if older := cmp.Or(other.CreationTimestamp.Compare(build.CreationTimestamp.Time), strings.Compare(other.Name, build.Name)); older < 0 || other.Status.JobName != "" {
			busy[other.Name] = true
		}
	}
	return len(busy), nil
}

// saveDockerfile stores an inline Dockerfile in a ConfigMap the build owns.
// The Job mounts it as a file, so its text reaches no command line.
func (r *ImageBuildReconciler) saveDockerfile(ctx context.Context, build *kiongav1.KiongaImageBuild, name string) error {
	if build.Spec.InlineDockerfile == "" {
		return nil
	}
	immutable := true
	config := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: build.Namespace, Labels: map[string]string{"app.kubernetes.io/managed-by": "kionga-operator", ImageBuildLabel: build.Name}},
		Immutable:  &immutable,
		Data:       map[string]string{"Dockerfile": build.Spec.InlineDockerfile},
	}
	if err := controllerutil.SetControllerReference(build, config, r.Scheme()); err != nil {
		return err
	}
	err := r.Create(ctx, config)
	if !apierrors.IsAlreadyExists(err) {
		return err
	}
	var existing corev1.ConfigMap
	if err := r.Live.Get(ctx, client.ObjectKeyFromObject(config), &existing); err != nil {
		return err
	}
	if !metav1.IsControlledBy(&existing, build) || existing.Data["Dockerfile"] != build.Spec.InlineDockerfile {
		return invalid("NameTaken", "another ConfigMap in the namespace already has this build's name; start a new build")
	}
	return nil
}

// checkGitSecret refuses a credentials Secret that is missing, not meant for
// workloads or unusable, before a pod waits an hour for it. It returns the
// token. No message repeats what the Secret holds.
func (r *ImageBuildReconciler) checkGitSecret(ctx context.Context, build *kiongav1.KiongaImageBuild) (string, error) {
	ref := build.Spec.GitSecretRef
	if ref == nil {
		return "", nil
	}
	var secret corev1.Secret
	err := r.Live.Get(ctx, client.ObjectKey{Name: ref.Name, Namespace: build.Namespace}, &secret)
	if err != nil && !apierrors.IsNotFound(err) {
		return "", err
	}
	// Missing and unlabelled get one answer: the Secrets of the platform
	// itself are not to be found by asking.
	if err != nil || !labelledWorkloadSecret(&secret) {
		return "", invalid("GitSecretUnavailable", "the Git credentials Secret %q does not exist or is not labelled %s=true", ref.Name, WorkloadSecretLabel)
	}
	token := string(secret.Data[kiongav1.GitTokenKey])
	if token == "" {
		return "", invalid("GitSecretInvalid", "the Git credentials Secret %q has no value under the key %q", ref.Name, kiongav1.GitTokenKey)
	}
	if strings.ContainsAny(token, " \t\r\n") {
		return "", invalid("GitSecretInvalid", "the token in the Git credentials Secret %q contains a space or a line break; store it without one", ref.Name)
	}
	if len(token) < kiongav1.MinGitTokenLength {
		return "", invalid("GitSecretInvalid", "the token in the Git credentials Secret %q is shorter than %d characters, so it could not be kept out of build logs", ref.Name, kiongav1.MinGitTokenLength)
	}
	return token, nil
}

// saveToken gives the build its own copy of the token and returns what names
// it. A kubelet may mount an older state of a Secret that other pods of the node
// use, so nobody could tell which token the build had, and the gateway has to
// find that one in the log. This copy never changes and no other pod has it.
// Without the workload label nobody can name it in a request.
func (r *ImageBuildReconciler) saveToken(ctx context.Context, build *kiongav1.KiongaImageBuild, name, token string) (string, error) {
	if token == "" {
		return "", nil
	}
	immutable := true
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: build.Namespace, Labels: map[string]string{"app.kubernetes.io/managed-by": "kionga-operator", ImageBuildLabel: build.Name}},
		Immutable:  &immutable, Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{kiongav1.GitTokenKey: []byte(token)},
	}
	if err := controllerutil.SetControllerReference(build, secret, r.Scheme()); err != nil {
		return "", err
	}
	err := r.Create(ctx, secret)
	if !apierrors.IsAlreadyExists(err) {
		return kiongav1.GitTokenCopy(secret), err
	}
	var existing corev1.Secret
	if err := r.Live.Get(ctx, client.ObjectKeyFromObject(secret), &existing); err != nil {
		return "", err
	}
	if !metav1.IsControlledBy(&existing, build) {
		return "", invalid("NameTaken", "another Secret in the namespace already has this build's name; start a new build")
	}
	if existing.Immutable != nil && *existing.Immutable && string(existing.Data[kiongav1.GitTokenKey]) == token {
		return kiongav1.GitTokenCopy(&existing), nil
	}
	// An earlier attempt left it, and the token was replaced since. No pod has
	// mounted it: the build has no Job yet.
	if err := r.Delete(ctx, &existing, client.Preconditions{UID: &existing.UID}); client.IgnoreNotFound(err) != nil {
		return "", err
	}
	// The UID is there once the Secret is.
	err = r.Create(ctx, secret)
	return kiongav1.GitTokenCopy(secret), err
}

// handOverToken makes the Job the owner of the build's token, so the token goes
// when the log does: a day after the end, or with a cancel. A failure must not
// hold up the build; the next pass tries again.
func (r *ImageBuildReconciler) handOverToken(ctx context.Context, build *kiongav1.KiongaImageBuild, job *batchv1.Job) {
	if build.Spec.GitSecretRef == nil {
		return
	}
	var secret corev1.Secret
	err := r.Live.Get(ctx, client.ObjectKeyFromObject(job), &secret)
	if err == nil && metav1.IsControlledBy(&secret, build) {
		secret.OwnerReferences = nil
		if err = controllerutil.SetControllerReference(job, &secret, r.Scheme(), controllerutil.WithBlockOwnerDeletion(false)); err == nil {
			err = r.Update(ctx, &secret)
		}
	}
	if client.IgnoreNotFound(err) != nil {
		log.FromContext(ctx).Error(err, "the build's token was not handed over to its Job", "imageBuild", build.Name)
	}
}

// dropToken removes the token of a finished build that no Job owns.
func (r *ImageBuildReconciler) dropToken(ctx context.Context, build *kiongav1.KiongaImageBuild) error {
	if build.Spec.GitSecretRef == nil {
		return nil
	}
	var secret corev1.Secret
	err := r.Live.Get(ctx, client.ObjectKey{Name: ImageBuildJobName(build.Name), Namespace: build.Namespace}, &secret)
	if err != nil || !metav1.IsControlledBy(&secret, build) {
		return client.IgnoreNotFound(err)
	}
	return client.IgnoreNotFound(r.Delete(ctx, &secret, client.Preconditions{UID: &secret.UID}))
}

func validateImageBuild(build *kiongav1.KiongaImageBuild) error {
	spec := &build.Spec
	if len(build.Name) > MaxImageBuildNameLength {
		return invalid("InvalidName", "the build name must be at most %d characters", MaxImageBuildNameLength)
	}
	if len(spec.Repository) > 128 || !imageRepository.MatchString(spec.Repository) {
		return invalid("InvalidRepository", "repository must be lowercase letters, digits, dots and hyphens")
	}
	if (spec.Source == nil) == (spec.InlineDockerfile == "") {
		return invalid("InvalidSource", "set exactly one of source or inlineDockerfile")
	}
	if spec.Source != nil {
		if validateGitURL(spec.Source.Git) != nil || strings.Contains(spec.Source.Git, "?") {
			// Its own text repeats the URL, which may hold a credential.
			return invalid("UnsupportedSource", "source.git must be an https:// URL without credentials or a query (?); name a Secret in gitSecretRef to read a private repository")
		}
		for _, value := range []string{spec.Source.Ref, spec.Source.ContextDir, spec.Source.Dockerfile} {
			if !sourcePath.MatchString(value) {
				return invalid("UnsupportedSource", "source.ref, source.contextDir and source.dockerfile take letters, digits, dots, slashes, underscores and hyphens")
			}
		}
	}
	if len(spec.InlineDockerfile) > 65536 {
		return invalid("InvalidSource", "inlineDockerfile must be at most 64 KiB")
	}
	seen := map[string]bool{}
	for _, arg := range spec.BuildArgs {
		if !buildArgName.MatchString(arg.Name) || seen[arg.Name] || strings.ContainsRune(arg.Value, 0) {
			return invalid("InvalidBuildArg", "build argument names must be unique and look like variable names")
		}
		seen[arg.Name] = true
	}
	if spec.GitSecretRef != nil {
		if spec.Source == nil {
			return invalid("InvalidSource", "gitSecretRef needs source")
		}
		// A name that the client itself refuses would be an error to retry, and
		// every newer build would wait for it. It may be long, so it is not
		// repeated.
		if len(validation.IsDNS1123Subdomain(spec.GitSecretRef.Name)) > 0 {
			return invalid("GitSecretInvalid", "gitSecretRef.name is not a valid Secret name")
		}
		if _, err := gitCredentialHost(spec.Source.Git); err != nil {
			return err
		}
	}
	return nil
}

// gitCredentialHost is the host, with its port, that BuildKit looks a token
// up by. It becomes part of a comma-separated option, so nothing but a plain
// host passes.
func gitCredentialHost(git string) (string, error) {
	parsed, err := url.Parse(git)
	if err != nil || !gitHost.MatchString(parsed.Host) {
		return "", invalid("UnsupportedSource", "source.git needs a plain host name to use a credentials Secret")
	}
	return parsed.Host, nil
}

// job describes the build to the code applications and functions use.
// tokenCopy names the build's own Secret with the Git token, if it has one.
func (r *ImageBuildReconciler) job(build *kiongav1.KiongaImageBuild, name, tokenCopy string) *batchv1.Job {
	request := buildRequest{
		name: name, namespace: build.Namespace,
		labels:     map[string]string{ImageBuildLabel: build.Name},
		repository: ImageBuildRepository(r.Config.Build.Registry, build.Namespace, build.Spec.Repository), tag: build.Name,
	}
	request.annotations = map[string]string{imageRepositoryAnnotation: request.repository}
	if tokenCopy != "" {
		request.annotations[kiongav1.GitTokenCopyAnnotation] = tokenCopy
	}
	if project := build.Labels["kionga.dev/project"]; project != "" {
		request.labels["kionga.dev/project"] = project
	}
	if source := build.Spec.Source; source != nil {
		request.inputs = gitInputs(source)
	} else {
		request.inputs = []string{"--local", "context=" + inlineContextDir, "--local", "dockerfile=" + inlineDockerfileDir, "--opt", "filename=Dockerfile"}
		request.volumes = append(request.volumes,
			corev1.Volume{Name: "context", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
			corev1.Volume{Name: "dockerfile", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: name}}}},
		)
		request.mounts = append(request.mounts,
			corev1.VolumeMount{Name: "context", MountPath: inlineContextDir, ReadOnly: true},
			// subPath mounts a plain file. A whole ConfigMap volume is a set of
			// symbolic links, which BuildKit would have to follow.
			corev1.VolumeMount{Name: "dockerfile", MountPath: inlineDockerfileDir + "/Dockerfile", SubPath: "Dockerfile", ReadOnly: true},
		)
	}
	for _, arg := range build.Spec.BuildArgs {
		// The equals sign is always there: buildctl fills a bare name from
		// its own environment.
		request.inputs = append(request.inputs, "--opt", "build-arg:"+arg.Name+"="+arg.Value)
	}
	if build.Spec.GitSecretRef != nil && build.Spec.Source != nil {
		// validateImageBuild has checked the host. The command names a file;
		// the token itself is only in the mounted Secret.
		host, _ := gitCredentialHost(build.Spec.Source.Git)
		request.inputs = append(request.inputs, "--secret", "id=GIT_AUTH_TOKEN."+host+",src="+gitTokenDir+"/"+kiongav1.GitTokenKey)
		request.volumes = append(request.volumes, corev1.Volume{Name: "git-token", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
			SecretName: name, Items: []corev1.KeyToPath{{Key: kiongav1.GitTokenKey, Path: kiongav1.GitTokenKey}},
		}}})
		request.mounts = append(request.mounts, corev1.VolumeMount{Name: "git-token", MountPath: gitTokenDir, ReadOnly: true})
	}
	return newBuildJob(r.Config, request)
}

// buildPods are the pods that the Job itself made. Anyone who may create a pod
// can give it the Job's label.
func buildPods(ctx context.Context, reader client.Reader, job *batchv1.Job) ([]corev1.Pod, error) {
	var pods corev1.PodList
	if err := reader.List(ctx, &pods, client.InNamespace(job.Namespace), client.MatchingLabels{"job-name": job.Name}); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(pods.Items, func(pod corev1.Pod) bool { return !metav1.IsControlledBy(&pod, job) }), nil
}

// failure says in words why a build Job failed.
func (r *ImageBuildReconciler) failure(ctx context.Context, job *batchv1.Job) (string, string, error) {
	if condition := jobFailure(job); condition != nil && condition.Reason == batchv1.JobReasonDeadlineExceeded {
		return "BuildTimedOut", "the build was stopped: it took longer than an hour", nil
	}
	pods, err := buildPods(ctx, r.Live, job)
	if err != nil {
		return "", "", err
	}
	for _, pod := range pods {
		if pod.Status.Reason == "Evicted" {
			return "BuildEvicted", "the node running the build ran short of resources and stopped it; start a new build", nil
		}
		for _, container := range pod.Status.ContainerStatuses {
			if terminated := container.State.Terminated; terminated != nil && terminated.Reason == "OOMKilled" {
				return "BuildOutOfMemory", "the build ran out of memory; it may use 4 GiB", nil
			}
		}
	}
	return "BuildFailed", "the build failed; its log shows the step that failed", nil
}

// progress explains a Job that is not finished: a pod that cannot start looks
// the same as a slow build otherwise.
func (r *ImageBuildReconciler) progress(ctx context.Context, job *batchv1.Job) (string, error) {
	pods, err := buildPods(ctx, r.Live, job)
	if err != nil {
		return "", err
	}
	for _, pod := range pods {
		for _, condition := range pod.Status.Conditions {
			if condition.Type == corev1.PodScheduled && condition.Status == corev1.ConditionFalse {
				return "waiting for a node with 500m CPU and 1 GiB of memory free", nil
			}
		}
		for _, container := range pod.Status.ContainerStatuses {
			if waiting := container.State.Waiting; waiting != nil && (waiting.Reason == "ErrImagePull" || waiting.Reason == "ImagePullBackOff") {
				return "waiting: the cluster cannot pull the BuildKit image", nil
			}
		}
	}
	return "building", nil
}

func (r *ImageBuildReconciler) report(build *kiongav1.KiongaImageBuild, phase string, value metav1.ConditionStatus, reason, message string) {
	build.Status.Phase, build.Status.Message = phase, message
	apimeta.SetStatusCondition(&build.Status.Conditions, metav1.Condition{Type: ConditionBuild, Status: value, Reason: reason, Message: message, ObservedGeneration: build.Generation})
}

func (r *ImageBuildReconciler) finish(build *kiongav1.KiongaImageBuild, phase, reason, message string) {
	value := metav1.ConditionFalse
	if phase == kiongav1.ImageBuildSucceeded {
		value = metav1.ConditionTrue
	}
	now := r.now()
	build.Status.CompletedAt = &now
	apimeta.RemoveStatusCondition(&build.Status.Conditions, conditionStopping)
	r.report(build, phase, value, reason, message)
}

func (r *ImageBuildReconciler) SetupWithManager(manager ctrl.Manager) error {
	// One worker (the default): ahead relies on it.
	return ctrl.NewControllerManagedBy(manager).Named("imagebuild").
		// A cancel request is an annotation, so the generation stays the same.
		For(&kiongav1.KiongaImageBuild{}, builder.WithPredicates(predicate.Or(predicate.GenerationChangedPredicate{}, predicate.AnnotationChangedPredicate{}))).
		Owns(&batchv1.Job{}).
		Complete(r)
}
