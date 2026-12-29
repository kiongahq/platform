package operator

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	kiongav1 "github.com/kiongahq/platform/pkg/kube/v1alpha1"
)

var imageBuildEpoch = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

const inlineTrainer = "FROM python:3.12-slim\nRUN pip install scikit-learn # marker-in-dockerfile\n"

// inlineBuild is a build created order minutes after the epoch.
func inlineBuild(name string, order int) *kiongav1.KiongaImageBuild {
	return &kiongav1.KiongaImageBuild{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: testNamespace, Generation: 1, UID: types.UID("uid-" + name),
			CreationTimestamp: metav1.NewTime(imageBuildEpoch.Add(time.Duration(order) * time.Minute)),
			Labels:            map[string]string{"kionga.dev/project": "prj-1"},
		},
		Spec: kiongav1.ImageBuildSpec{Repository: "prj-1.trainer", InlineDockerfile: inlineTrainer},
	}
}

func gitBuild(name, git string) *kiongav1.KiongaImageBuild {
	build := inlineBuild(name, 0)
	build.Spec.InlineDockerfile = ""
	build.Spec.Source = &kiongav1.SourceSpec{Git: git, Ref: "main", ContextDir: "train", Dockerfile: "Dockerfile"}
	return build
}

func imageReconciler(c client.Client, limit int) *ImageBuildReconciler {
	config := testConfig()
	config.Build.Concurrency = limit
	return &ImageBuildReconciler{Client: c, Live: c, Config: config, Now: func() time.Time { return imageBuildEpoch.Add(time.Hour) }}
}

func storedBuild(t *testing.T, c client.Client, name string) *kiongav1.KiongaImageBuild {
	t.Helper()
	var build kiongav1.KiongaImageBuild
	get(t, c, name, &build)
	return &build
}

func imageJob(t *testing.T, c client.Client, build string) *batchv1.Job {
	t.Helper()
	var job batchv1.Job
	get(t, c, ImageBuildJobName(build), &job)
	return &job
}

func buildArguments(job *batchv1.Job) []string {
	return job.Spec.Template.Spec.Containers[0].Command[4:]
}

// endImageJob gives a build's Job a result and one pod with the given state.
func endImageJob(t *testing.T, c client.Client, build string, conditions []batchv1.JobCondition, pod corev1.PodStatus) {
	t.Helper()
	job := imageJob(t, c, build)
	started, completed := metav1.NewTime(imageBuildEpoch.Add(10*time.Minute)), metav1.NewTime(imageBuildEpoch.Add(12*time.Minute))
	job.Status = batchv1.JobStatus{StartTime: &started, Conditions: conditions}
	if jobFinished(&batchv1.Job{Status: job.Status}, batchv1.JobComplete) {
		job.Status.CompletionTime = &completed
	}
	if err := c.Status().Update(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	object := jobPod(job)
	if err := c.Create(context.Background(), object); err != nil {
		t.Fatal(err)
	}
	object.Status = pod
	if err := c.Status().Update(context.Background(), object); err != nil {
		t.Fatal(err)
	}
}

func terminated(state corev1.ContainerStateTerminated) corev1.PodStatus {
	return corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{Name: buildContainer, State: corev1.ContainerState{Terminated: &state}}}}
}

func completeImageJob(t *testing.T, c client.Client, build, digit string) string {
	t.Helper()
	digest := "sha256:" + strings.Repeat(digit, 64)
	endImageJob(t, c, build, []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}, terminated(corev1.ContainerStateTerminated{Message: digest}))
	return digest
}

func TestInlineImageBuildRunsOneJobAndReportsItsDigest(t *testing.T) {
	c := testClient(testScheme(t), inlineBuild("trainer-1", 0))
	reconciler := imageReconciler(c, 1)
	reconcileOnce(t, reconciler, "trainer-1")

	job := imageJob(t, c, "trainer-1")
	ownedBy(t, job, "trainer-1")
	want := []string{
		"--frontend", "dockerfile.v0",
		"--local", "context=/run/kionga-context", "--local", "dockerfile=/run/kionga-dockerfile", "--opt", "filename=Dockerfile",
		"--output", "type=image,name=registry.example.net/kionga/team-a.images.prj-1.trainer:trainer-1,push=true",
	}
	if got := buildArguments(job); !slices.Equal(got, want) {
		t.Fatalf("buildctl arguments:\n got  %q\n want %q", got, want)
	}
	if job.Labels["app.kubernetes.io/component"] != "build" || job.Spec.Template.Labels["app.kubernetes.io/component"] != "build" || job.Spec.Template.Labels[ImageBuildLabel] != "trainer-1" {
		t.Fatalf("the network policy and the log reader select build pods by these labels: %v", job.Spec.Template.Labels)
	}
	raw, err := json.Marshal(job)
	if err != nil || strings.Contains(string(raw), "marker-in-dockerfile") {
		t.Fatalf("the Dockerfile travels in a ConfigMap, never in the Job: %v", err)
	}
	var config corev1.ConfigMap
	get(t, c, ImageBuildJobName("trainer-1"), &config)
	ownedBy(t, &config, "trainer-1")
	if config.Data["Dockerfile"] != inlineTrainer || config.Immutable == nil || !*config.Immutable {
		t.Fatalf("ConfigMap: %+v", config)
	}
	if build := storedBuild(t, c, "trainer-1"); build.Status.Phase != kiongav1.ImageBuildRunning || build.Status.JobName != job.Name || build.Status.StartedAt == nil || build.Status.ObservedGeneration != 1 {
		t.Fatalf("running status: %+v", build.Status)
	}

	digest := completeImageJob(t, c, "trainer-1", "a")
	// The registry setting moved while the build ran. The image is where the
	// Job pushed it.
	reconciler.Config.Build.Registry = "elsewhere.example.net"
	reconcileOnce(t, reconciler, "trainer-1")
	status := storedBuild(t, c, "trainer-1").Status
	if status.Phase != kiongav1.ImageBuildSucceeded || status.Image != "registry.example.net/kionga/team-a.images.prj-1.trainer@"+digest {
		t.Fatalf("succeeded status: %+v", status)
	}
	if status.StartedAt == nil || status.CompletedAt == nil || status.CompletedAt.Sub(status.StartedAt.Time) != 2*time.Minute {
		t.Fatalf("times come from the Job: %v %v", status.StartedAt, status.CompletedAt)
	}
	if condition(status.Conditions, ConditionBuild).Status != metav1.ConditionTrue {
		t.Fatalf("conditions: %+v", status.Conditions)
	}
}

func gitSecret(labelled bool, token string) *corev1.Secret {
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "github-read", Namespace: testNamespace}, Data: map[string][]byte{"token": []byte(token), "other": []byte("x")}}
	if labelled {
		secret.Labels = map[string]string{WorkloadSecretLabel: "true"}
	}
	return secret
}

// tokenCopy is the Secret that the operator made for one build. It can never
// change, holds the token alone and cannot be named in a request.
func tokenCopy(t *testing.T, c client.Client, build string) *corev1.Secret {
	t.Helper()
	var secret corev1.Secret
	get(t, c, ImageBuildJobName(build), &secret)
	if secret.Immutable == nil || !*secret.Immutable || len(secret.Data) != 1 || secret.Labels[WorkloadSecretLabel] != "" || secret.Labels[ImageBuildLabel] != build {
		t.Fatalf("copy of the token: %+v", secret.ObjectMeta)
	}
	return &secret
}

func privateBuild(name string) *kiongav1.KiongaImageBuild {
	build := gitBuild(name, "https://github.com/acme/train.git")
	build.Spec.GitSecretRef = &kiongav1.SecretReference{Name: "github-read"}
	return build
}

func replaceGitToken(t *testing.T, c client.Client, token string) {
	t.Helper()
	var secret corev1.Secret
	get(t, c, "github-read", &secret)
	secret.Data["token"] = []byte(token)
	if err := c.Update(context.Background(), &secret); err != nil {
		t.Fatal(err)
	}
}

// A kubelet can mount an older state of a Secret that people change. The build
// gets a Secret that never had another token.
func TestImageBuildKeepsTheTokenItStartedWith(t *testing.T) {
	base, refuse := testClient(testScheme(t), privateBuild("private-1"), privateBuild("private-2"), gitSecret(true, "tok-the-first")), true
	c := interceptor.NewClient(base.(client.WithWatch), interceptor.Funcs{Create: func(ctx context.Context, inner client.WithWatch, object client.Object, options ...client.CreateOption) error {
		if _, job := object.(*batchv1.Job); job && refuse {
			return apierrors.NewTooManyRequests("later", 1)
		}
		// The API server gives every object its own UID.
		object.SetUID(types.UID(object.GetName() + "-" + time.Now().Format(time.RFC3339Nano)))
		return inner.Create(ctx, object, options...)
	}})
	reconciler := imageReconciler(c, 2)
	reconcileOnce(t, reconciler, "private-1")
	first := tokenCopy(t, c, "private-1")
	ownedBy(t, first, "private-1") // there is no Job yet
	reconcileOnce(t, reconciler, "private-1")
	if again := tokenCopy(t, c, "private-1"); again.UID != first.UID || string(again.Data["token"]) != "tok-the-first" {
		t.Fatalf("the same token needs no new copy: %s, then %s", first.UID, again.UID)
	}
	reconcileOnce(t, reconciler, "private-2")
	refuse = false
	reconcileOnce(t, reconciler, "private-2")
	if named := imageJob(t, c, "private-2").Spec.Template.Annotations[kiongav1.GitTokenCopyAnnotation]; named != kiongav1.GitTokenCopy(tokenCopy(t, c, "private-2")) {
		t.Fatalf("a build that starts after a refusal names %q", named)
	}
	replaceGitToken(t, c, "tok-the-second")
	reconcileOnce(t, reconciler, "private-1")
	second := tokenCopy(t, c, "private-1")
	if second.UID == first.UID || string(second.Data["token"]) != "tok-the-second" {
		t.Fatalf("a build that has not started takes the new token, in a new Secret: %s, then %s", first.UID, second.UID)
	}
	if named := imageJob(t, c, "private-1").Spec.Template.Annotations[kiongav1.GitTokenCopyAnnotation]; named != kiongav1.GitTokenCopy(second) {
		t.Fatalf("the pod names %q", named)
	}
	replaceGitToken(t, c, "tok-the-third")
	reconcileOnce(t, reconciler, "private-1")
	if last := tokenCopy(t, c, "private-1"); last.UID != second.UID || string(last.Data["token"]) != "tok-the-second" {
		t.Fatalf("a running build keeps its token: %+v", last.ObjectMeta)
	}
}

// The token of a build stays exactly as long as its log.
func TestImageBuildLeavesNoTokenBehind(t *testing.T) {
	base, refuse := testClient(testScheme(t), privateBuild("never-ran"), gitSecret(true, "tok-very-secret")), true
	c := interceptor.NewClient(base.(client.WithWatch), interceptor.Funcs{Create: func(ctx context.Context, inner client.WithWatch, object client.Object, options ...client.CreateOption) error {
		if _, job := object.(*batchv1.Job); job && refuse {
			return apierrors.NewTooManyRequests("later", 1)
		}
		return inner.Create(ctx, object, options...)
	}})
	reconciler := imageReconciler(c, 5)
	reconcileOnce(t, reconciler, "never-ran")
	tokenCopy(t, c, "never-ran")
	cancelBuild(t, c, "never-ran")
	reconcileOnce(t, reconciler, "never-ran")
	absent(t, c, ImageBuildJobName("never-ran"), &corev1.Secret{})

	// The operator stopped before the Job became the owner.
	refuse = false
	if err := c.Create(context.Background(), privateBuild("ran")); err != nil {
		t.Fatal(err)
	}
	reconcileOnce(t, reconciler, "ran")
	secret := tokenCopy(t, c, "ran")
	secret.OwnerReferences = nil
	if err := controllerutil.SetControllerReference(storedBuild(t, c, "ran"), secret, c.Scheme()); err != nil {
		t.Fatal(err)
	}
	if err := c.Update(context.Background(), secret); err != nil {
		t.Fatal(err)
	}
	completeImageJob(t, c, "ran", "a")
	reconcileOnce(t, reconciler, "ran")
	if phase := storedBuild(t, c, "ran").Status.Phase; phase != kiongav1.ImageBuildSucceeded || !metav1.IsControlledBy(tokenCopy(t, c, "ran"), imageJob(t, c, "ran")) {
		t.Fatalf("the log of a finished build needs its token: %s", phase)
	}
}

func TestImageBuildTakesNoTokenFromAForeignSecret(t *testing.T) {
	foreign := gitSecret(true, "tok-very-secret")
	foreign.Name = ImageBuildJobName("private-1")
	c := testClient(testScheme(t), privateBuild("private-1"), gitSecret(true, "tok-very-secret"), foreign)
	reconcileOnce(t, imageReconciler(c, 1), "private-1")
	absent(t, c, ImageBuildJobName("private-1"), &batchv1.Job{})
	if status := storedBuild(t, c, "private-1").Status; status.Phase != kiongav1.ImageBuildFailed || condition(status.Conditions, ConditionBuild).Reason != "NameTaken" {
		t.Fatalf("status: %+v", status)
	}
	var kept corev1.Secret
	get(t, c, foreign.Name, &kept)
}

func TestPrivateGitImageBuildHandsTheTokenOverAsAFile(t *testing.T) {
	build := gitBuild("private-1", "https://git.example.com:8443/acme/train.git")
	build.Spec.GitSecretRef = &kiongav1.SecretReference{Name: "github-read"}
	c := testClient(testScheme(t), build, gitSecret(true, "tok-very-secret"))
	reconcileOnce(t, imageReconciler(c, 1), "private-1")
	job := imageJob(t, c, "private-1")
	want := []string{
		"--frontend", "dockerfile.v0",
		"--opt", "context=https://git.example.com:8443/acme/train.git#main:train", "--opt", "filename=Dockerfile",
		"--secret", "id=GIT_AUTH_TOKEN.git.example.com:8443,src=/run/kionga-git/token",
		"--output", "type=image,name=registry.example.net/kionga/team-a.images.prj-1.trainer:private-1,push=true",
	}
	if got := buildArguments(job); !slices.Equal(got, want) {
		t.Fatalf("buildctl arguments:\n got  %q\n want %q", got, want)
	}
	for _, object := range []any{job, storedBuild(t, c, "private-1")} {
		raw, err := json.Marshal(object)
		if err != nil || strings.Contains(string(raw), "tok-very-secret") {
			t.Fatalf("the token must stay in its Secret: %v %s", err, raw)
		}
	}
	copied := tokenCopy(t, c, "private-1")
	if version := job.Spec.Template.Annotations[kiongav1.GitTokenCopyAnnotation]; version == "" || version != kiongav1.GitTokenCopy(copied) {
		t.Fatalf("the pod names its copy of the token: %q", version)
	}
	if !metav1.IsControlledBy(copied, job) || len(copied.OwnerReferences) != 1 {
		t.Fatalf("the copy goes with the Job, whose log it unlocks: %+v", copied.OwnerReferences)
	}
	mounted := false
	for _, volume := range job.Spec.Template.Spec.Volumes {
		if volume.Name == "git-token" {
			mounted = volume.Secret != nil && volume.Secret.SecretName == copied.Name && len(volume.Secret.Items) == 1 && volume.Secret.Items[0].Key == "token"
		}
	}
	if !mounted {
		t.Fatalf("only the build's own copy is mounted: %+v", job.Spec.Template.Spec.Volumes)
	}
	for _, env := range job.Spec.Template.Spec.Containers[0].Env {
		if env.ValueFrom != nil {
			t.Fatalf("no Secret in the environment: %+v", env)
		}
	}
}

func TestImageBuildRefusesUnusableGitSecretsWithoutSayingWhichExist(t *testing.T) {
	run := func(objects ...client.Object) kiongav1.ImageBuildStatus {
		build := gitBuild("private-1", "https://github.com/acme/train.git")
		build.Spec.GitSecretRef = &kiongav1.SecretReference{Name: "github-read"}
		c := testClient(testScheme(t), append(objects, build)...)
		reconcileOnce(t, imageReconciler(c, 1), "private-1")
		absent(t, c, ImageBuildJobName("private-1"), &batchv1.Job{})
		return storedBuild(t, c, "private-1").Status
	}
	missing, unlabelled := run(), run(gitSecret(false, "tok-very-secret"))
	if missing.Phase != kiongav1.ImageBuildFailed || missing.Message != unlabelled.Message || condition(unlabelled.Conditions, ConditionBuild).Reason != "GitSecretUnavailable" {
		t.Fatalf("missing: %+v\nunlabelled: %+v", missing, unlabelled)
	}
	for _, token := range []string{"", "tok-very-secret\n", "tok-very secret", "tok-abc"} {
		status := run(gitSecret(true, token))
		if condition(status.Conditions, ConditionBuild).Reason != "GitSecretInvalid" || (token != "" && strings.Contains(status.Message, strings.TrimSpace(token))) {
			t.Errorf("token %q: %+v", token, status)
		}
	}
}

// Build arguments are untrusted text: each stays one argument of its own.
func TestImageBuildArgumentsReachBuildctlUnchanged(t *testing.T) {
	hostile := []string{"", "a,b=c", "--output=type=local,dest=/", `"; id; "`, "$(DOCKER_CONFIG) $(id) `id` $HOME $$", "line\nbreak"}
	build := inlineBuild("args-1", 0)
	for i, value := range hostile {
		build.Spec.BuildArgs = append(build.Spec.BuildArgs, kiongav1.BuildArg{Name: "ARG_" + string(rune('A'+i)), Value: value})
	}
	c := testClient(testScheme(t), build)
	reconcileOnce(t, imageReconciler(c, 1), "args-1")
	job := imageJob(t, c, "args-1")
	command := job.Spec.Template.Spec.Containers[0].Command
	if command[2] != buildScript {
		t.Fatalf("the script is fixed: %q", command[2])
	}
	for i, value := range hostile {
		// The kubelet turns $$ back into $, and expands nothing else.
		want := "build-arg:ARG_" + string(rune('A'+i)) + "=" + strings.ReplaceAll(value, "$", "$$")
		index := slices.Index(command, want)
		if index < 1 || command[index-1] != "--opt" {
			t.Errorf("%q is not one --opt value in %q", want, command)
		}
	}
	if len(buildArguments(job)) != 10+2*len(hostile) {
		t.Fatalf("extra arguments: %q", buildArguments(job))
	}
}

func TestImageBuildSpecIsCheckedAgainByTheOperator(t *testing.T) {
	cases := map[string]func(*kiongav1.ImageBuildSpec){
		"no input":          func(s *kiongav1.ImageBuildSpec) { s.InlineDockerfile = "" },
		"two inputs":        func(s *kiongav1.ImageBuildSpec) { s.Source = &kiongav1.SourceSpec{Git: "https://github.com/a/b.git"} },
		"repository option": func(s *kiongav1.ImageBuildSpec) { s.Repository = "x,push=false" },
		"repository path":   func(s *kiongav1.ImageBuildSpec) { s.Repository = "../other" },
		"large Dockerfile":  func(s *kiongav1.ImageBuildSpec) { s.InlineDockerfile = strings.Repeat("a", 65537) },
		"argument name":     func(s *kiongav1.ImageBuildSpec) { s.BuildArgs = []kiongav1.BuildArg{{Name: "A=1,B", Value: "x"}} },
		"argument twice":    func(s *kiongav1.ImageBuildSpec) { s.BuildArgs = []kiongav1.BuildArg{{Name: "A"}, {Name: "A"}} },
		"secret name": func(s *kiongav1.ImageBuildSpec) {
			*s = gitBuild("x", "https://github.com/a/b.git").Spec
			s.GitSecretRef = &kiongav1.SecretReference{Name: "bad/name"}
		},
		"secret needs source": func(s *kiongav1.ImageBuildSpec) { s.GitSecretRef = &kiongav1.SecretReference{Name: "github-read"} },
		"plain http":          func(s *kiongav1.ImageBuildSpec) { *s = gitBuild("x", "http://github.com/a/b.git").Spec },
		"credentials in URL": func(s *kiongav1.ImageBuildSpec) {
			*s = gitBuild("x", "https://me:tok-very-secret@github.com/a/b.git").Spec
		},
		"token in a query": func(s *kiongav1.ImageBuildSpec) {
			*s = gitBuild("x", "https://github.com/a/b.git?access_token=tok-very-secret").Spec
		},
		"ref option": func(s *kiongav1.ImageBuildSpec) {
			*s = gitBuild("x", "https://github.com/a/b.git").Spec
			s.Source.Ref = "main --opt x"
		},
		"host with comma": func(s *kiongav1.ImageBuildSpec) {
			*s = gitBuild("x", "https://github.com,src=/etc/passwd/a/b.git").Spec
			s.GitSecretRef = &kiongav1.SecretReference{Name: "github-read"}
		},
	}
	for name, change := range cases {
		build := inlineBuild("checked-1", 0)
		change(&build.Spec)
		c := testClient(testScheme(t), build, gitSecret(true, "tok-very-secret"))
		reconcileOnce(t, imageReconciler(c, 1), "checked-1")
		status := storedBuild(t, c, "checked-1").Status
		if status.Phase != kiongav1.ImageBuildFailed || status.Message == "" || status.CompletedAt == nil || strings.Contains(status.Message, "tok-very-secret") {
			t.Errorf("%s: %+v", name, status)
		}
		absent(t, c, ImageBuildJobName("checked-1"), &batchv1.Job{})
	}
}

// The client refuses such a name itself, with an error that never clears.
// The build ends all the same, and a newer one gets its slot.
func TestImageBuildWithAnImpossibleSecretNameBlocksNobody(t *testing.T) {
	bad := gitBuild("bad-1", "https://github.com/a/b.git")
	bad.Spec.GitSecretRef = &kiongav1.SecretReference{Name: "bad/name"}
	base := testClient(testScheme(t), bad, inlineBuild("next-1", 9))
	c := interceptor.NewClient(base.(client.WithWatch), interceptor.Funcs{Get: func(ctx context.Context, inner client.WithWatch, key client.ObjectKey, object client.Object, options ...client.GetOption) error {
		if strings.Contains(key.Name, "/") {
			return errors.New("invalid resource name")
		}
		return inner.Get(ctx, key, object, options...)
	}})
	reconciler := imageReconciler(c, 1)
	reconcileOnce(t, reconciler, "bad-1")
	if status := storedBuild(t, c, "bad-1").Status; status.Phase != kiongav1.ImageBuildFailed || strings.Contains(status.Message, "bad/name") {
		t.Fatalf("status: %+v", status)
	}
	reconcileOnce(t, reconciler, "next-1")
	imageJob(t, c, "next-1")
}

// Two images of different projects, or an image and a workload, never push to
// one repository.
func TestImageBuildRepositoryIsItsOwn(t *testing.T) {
	image := ImageBuildRepository("r.example.com", "team-a", "prj-1.web")
	for _, workload := range []string{"images", "images-prj-1-web", "web"} {
		if BuildRepository("r.example.com", "team-a", workload) == image {
			t.Fatalf("workload %q shares %s", workload, image)
		}
	}
}

func TestImageBuildsWaitForASlotOldestFirst(t *testing.T) {
	c := testClient(testScheme(t), inlineBuild("one", 1), inlineBuild("two", 2), inlineBuild("three", 3))
	reconciler := imageReconciler(c, 1)
	phase := func(name string) string { return storedBuild(t, c, name).Status.Phase }
	// The newest is looked at first and still gives way.
	for _, name := range []string{"three", "one", "two"} {
		if result := reconcileOnce(t, reconciler, name); name != "one" && result.RequeueAfter == 0 {
			t.Fatalf("%s waits without looking again", name)
		}
	}
	if phase("one") != "Running" || phase("two") != "Pending" || phase("three") != "Pending" {
		t.Fatalf("phases: %s %s %s", phase("one"), phase("two"), phase("three"))
	}
	waiting := storedBuild(t, c, "two").Status
	if condition(waiting.Conditions, ConditionBuild).Reason != "WaitingForSlot" || !strings.Contains(waiting.Message, "1 image build") {
		t.Fatalf("a waiting build says why: %+v", waiting)
	}
	absent(t, c, ImageBuildJobName("two"), &batchv1.Job{})
	completeImageJob(t, c, "one", "a")
	// The slot is free once the finished build has its result.
	for _, name := range []string{"one", "three", "two", "three"} {
		reconcileOnce(t, reconciler, name)
	}
	if phase("two") != "Running" || phase("three") != "Pending" {
		t.Fatalf("after one finished: %s %s", phase("two"), phase("three"))
	}
	// An application's build takes no slot from images, nor waits for one.
	limit := imageReconciler(testClient(testScheme(t), inlineBuild("solo", 0), &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "billing-build-abc", Namespace: testNamespace, Labels: map[string]string{"app.kubernetes.io/component": "build"}}}), 1)
	reconcileOnce(t, limit, "solo")
	imageJob(t, limit.Client, "solo")
}

// A node that is gone never says that a pod has stopped, so Kubernetes says that
// the Job fails and never that it has. The build ends, and its slot is free once
// the pod had time to stop.
func TestImageBuildOnALostNodeEndsAndFreesItsSlot(t *testing.T) {
	c := testClient(testScheme(t), inlineBuild("lost-1", 1), inlineBuild("next-1", 2))
	now := imageBuildEpoch.Add(time.Hour)
	reconciler := imageReconciler(c, 1)
	reconciler.Now = func() time.Time { return now }
	reconcileOnce(t, reconciler, "lost-1")
	addBuildPod(t, c, "lost-1", corev1.PodStatus{Phase: corev1.PodRunning})
	job := imageJob(t, c, "lost-1")
	job.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobFailureTarget, Status: corev1.ConditionTrue, Reason: batchv1.JobReasonDeadlineExceeded, LastTransitionTime: metav1.NewTime(now)}}
	if err := c.Status().Update(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	reconcileOnce(t, reconciler, "lost-1")
	if status := storedBuild(t, c, "lost-1").Status; status.Phase != kiongav1.ImageBuildFailed || condition(status.Conditions, ConditionBuild).Reason != "BuildTimedOut" {
		t.Fatalf("status: %+v", status)
	}
	next := func() string {
		reconcileOnce(t, reconciler, "next-1")
		return storedBuild(t, c, "next-1").Status.Phase
	}
	now = now.Add(imageBuildStop - time.Second)
	if phase := next(); phase != kiongav1.ImageBuildPending {
		t.Fatalf("the pod can still work: %s", phase)
	}
	now = now.Add(time.Second)
	if phase := next(); phase != kiongav1.ImageBuildRunning {
		t.Fatalf("the slot is free: %s", phase)
	}
}

// Kubernetes deletes a Job a day after it has ended. One on a node that is gone
// never ends, so the operator deletes it, and the copy of the token that it owns
// goes with it.
func TestImageBuildOnALostNodeKeepsItsTokenForADay(t *testing.T) {
	for name, test := range map[string]struct {
		job    []batchv1.JobConditionType
		remain bool
	}{
		"never ends": {[]batchv1.JobConditionType{batchv1.JobFailureTarget}, false},
		"failed":     {[]batchv1.JobConditionType{batchv1.JobFailureTarget, batchv1.JobFailed}, true},
	} {
		c := testClient(testScheme(t), privateBuild("lost-1"), gitSecret(true, "tok-very-secret"))
		// Every pass is made by an operator that has just started.
		pass := func(later time.Duration) time.Duration {
			reconciler := imageReconciler(c, 1)
			reconciler.Now = func() time.Time { return imageBuildEpoch.Add(time.Hour + later) }
			return reconcileOnce(t, reconciler, "lost-1").RequeueAfter
		}
		pass(0)
		setJob(t, c, "lost-1", test.job...)
		for _, later := range []time.Duration{0, time.Hour, buildKept - time.Second} {
			want := buildKept - later
			if test.remain {
				want = 0
			}
			if again := pass(later); again != want {
				t.Errorf("%s: after %s it looks again in %s", name, later, again)
			}
			if !metav1.IsControlledBy(tokenCopy(t, c, "lost-1"), imageJob(t, c, "lost-1")) {
				t.Fatalf("%s: the log needs the token for a day", name)
			}
		}
		pass(buildKept)
		if err := c.Get(context.Background(), client.ObjectKey{Name: ImageBuildJobName("lost-1"), Namespace: testNamespace}, &batchv1.Job{}); (err == nil) != test.remain {
			t.Errorf("%s: after a day the Job is there: %v", name, err == nil)
		}
		if phase := storedBuild(t, c, "lost-1").Status.Phase; phase != kiongav1.ImageBuildFailed {
			t.Errorf("%s: %s", name, phase)
		}
	}
}

// Once the Job has failed, its pod has stopped, and nothing holds the slot.
func TestFailedImageBuildFreesItsSlotAtOnce(t *testing.T) {
	c := testClient(testScheme(t), inlineBuild("failed-1", 1), inlineBuild("next-1", 2))
	reconciler := imageReconciler(c, 1)
	reconciler.Now = func() time.Time { return imageBuildEpoch.Add(time.Hour) }
	reconcileOnce(t, reconciler, "failed-1")
	setJob(t, c, "failed-1", batchv1.JobFailureTarget, batchv1.JobFailed)
	reconcileOnce(t, reconciler, "failed-1")
	reconcileOnce(t, reconciler, "next-1")
	if phase := storedBuild(t, c, "next-1").Status.Phase; phase != kiongav1.ImageBuildRunning {
		t.Fatalf("the slot is free: %s", phase)
	}
}

// The start is written down before the Job exists. When it cannot be written,
// nothing runs.
func TestImageBuildRecordsItsStartBeforeTheJob(t *testing.T) {
	base := testClient(testScheme(t), inlineBuild("claim-1", 0))
	failing := interceptor.NewClient(base.(client.WithWatch), interceptor.Funcs{
		SubResourceUpdate: func(context.Context, client.Client, string, client.Object, ...client.SubResourceUpdateOption) error {
			return errors.New("API server went away")
		},
	})
	if _, err := imageReconciler(failing, 1).Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "claim-1", Namespace: testNamespace}}); err == nil {
		t.Fatal("the failure must be returned, to try again")
	}
	absent(t, base, ImageBuildJobName("claim-1"), &batchv1.Job{})
}

func TestImageBuildThatMayHaveRunIsNeverStartedAgain(t *testing.T) {
	now := imageBuildEpoch.Add(time.Hour)
	at := func(age time.Duration) *metav1.Time { value := metav1.NewTime(now.Add(-age)); return &value }
	cases := map[string]struct {
		status kiongav1.ImageBuildStatus
		phase  string
	}{
		"running, Job gone":         {kiongav1.ImageBuildStatus{Phase: "Running", JobName: "again-1-image", StartedAt: at(time.Minute)}, "Failed"},
		"claimed a minute ago":      {kiongav1.ImageBuildStatus{Phase: "Pending", JobName: "again-1-image", StartedAt: at(time.Minute)}, "Failed"},
		"claimed, no time":          {kiongav1.ImageBuildStatus{Phase: "Pending", JobName: "again-1-image"}, "Failed"},
		"claimed a moment ago":      {kiongav1.ImageBuildStatus{Phase: "Pending", JobName: "again-1-image", StartedAt: at(time.Second)}, "Pending"},
		"succeeded, Job cleaned up": {kiongav1.ImageBuildStatus{Phase: "Succeeded", Image: "r/x@sha256:1", JobName: "again-1-image"}, "Succeeded"},
		"cancelled":                 {kiongav1.ImageBuildStatus{Phase: "Cancelled"}, "Cancelled"},
	}
	for name, test := range cases {
		build := inlineBuild("again-1", 0)
		build.Status = test.status
		c := testClient(testScheme(t), build)
		reconcileOnce(t, imageReconciler(c, 1), "again-1")
		if got := storedBuild(t, c, "again-1").Status; got.Phase != test.phase || (test.phase == "Failed" && !strings.Contains(got.Message, "unknown")) {
			t.Errorf("%s: %+v", name, got)
		}
		absent(t, c, ImageBuildJobName("again-1"), &batchv1.Job{})
	}
}

func reconcileAgain(t *testing.T, reconciler *ImageBuildReconciler, name string) error {
	t.Helper()
	_, err := reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: name, Namespace: testNamespace}})
	return err
}

// The Job exists, but the operator could not write that down, or never got the
// answer. The Job then goes before anybody reads its result.
func TestBuildWhoseStartWasNotConfirmedRunsOnce(t *testing.T) {
	for _, lost := range []string{"status", "answer"} {
		base := testClient(testScheme(t), inlineBuild("once-1", 0))
		created, writes, now := 0, 0, imageBuildEpoch.Add(time.Hour)
		c := interceptor.NewClient(base.(client.WithWatch), interceptor.Funcs{
			Create: func(ctx context.Context, inner client.WithWatch, object client.Object, options ...client.CreateOption) error {
				err := inner.Create(ctx, object, options...)
				if _, job := object.(*batchv1.Job); job {
					if created++; lost == "answer" {
						return errors.New("connection reset")
					}
				}
				return err
			},
			SubResourceUpdate: func(ctx context.Context, inner client.Client, sub string, object client.Object, options ...client.SubResourceUpdateOption) error {
				if writes++; writes == 2 && lost == "status" {
					return errors.New("API server went away")
				}
				return inner.SubResource(sub).Update(ctx, object, options...)
			},
		})
		reconciler := imageReconciler(c, 1)
		reconciler.Now = func() time.Time { return now }
		if reconcileAgain(t, reconciler, "once-1") == nil {
			t.Fatalf("%s: the failure must be returned", lost)
		}
		if err := base.Delete(context.Background(), imageJob(t, base, "once-1")); err != nil {
			t.Fatal(err)
		}
		// It waits for a Job that may still appear, and then gives up.
		if result := reconcileOnce(t, reconciler, "once-1"); result.RequeueAfter == 0 || storedBuild(t, base, "once-1").Status.Phase != kiongav1.ImageBuildPending {
			t.Errorf("%s: gave up at once: %+v", lost, storedBuild(t, base, "once-1").Status)
		}
		now = now.Add(imageBuildClaim)
		reconcileOnce(t, reconciler, "once-1")
		if status := storedBuild(t, base, "once-1").Status; status.Phase != kiongav1.ImageBuildFailed || !strings.Contains(status.Message, "unknown") || created != 1 {
			t.Errorf("%s: %d Jobs, %+v", lost, created, status)
		}
	}
}

// A cancel that comes while the Job may still appear stops that Job.
func TestCancelWaitsForAJobThatMayStillAppear(t *testing.T) {
	started := metav1.NewTime(imageBuildEpoch.Add(time.Hour - time.Second))
	build := inlineBuild("late-1", 0)
	build.Status = kiongav1.ImageBuildStatus{Phase: "Pending", JobName: "late-1-image", StartedAt: &started}
	c := testClient(testScheme(t), build)
	reconciler, now := imageReconciler(c, 1), imageBuildEpoch.Add(time.Hour)
	reconciler.Now = func() time.Time { return now }
	cancelBuild(t, c, "late-1")
	if result := reconcileOnce(t, reconciler, "late-1"); result.RequeueAfter == 0 || storedBuild(t, c, "late-1").Status.Phase != kiongav1.ImageBuildPending {
		t.Fatalf("cancelled while its Job may appear: %+v", storedBuild(t, c, "late-1").Status)
	}
	now = now.Add(imageBuildClaim)
	reconcileOnce(t, reconciler, "late-1")
	if phase := storedBuild(t, c, "late-1").Status.Phase; phase != kiongav1.ImageBuildCancelled {
		t.Fatalf("phase %s", phase)
	}
}

func TestUnreadableStateIsNotAFailedBuild(t *testing.T) {
	base := testClient(testScheme(t), inlineBuild("blind-1", 0))
	reconcileOnce(t, imageReconciler(base, 1), "blind-1")
	completeImageJob(t, base, "blind-1", "a")
	for name, funcs := range map[string]interceptor.Funcs{
		"Job": {Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, object client.Object, options ...client.GetOption) error {
			if _, job := object.(*batchv1.Job); job {
				return errors.New("timeout")
			}
			return c.Get(ctx, key, object, options...)
		}},
		"pods": {List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
			return errors.New("timeout")
		}},
	} {
		c := interceptor.NewClient(base.(client.WithWatch), funcs)
		if _, err := imageReconciler(c, 1).Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "blind-1", Namespace: testNamespace}}); err == nil {
			t.Errorf("%s: want the error back", name)
		}
		if phase := storedBuild(t, base, "blind-1").Status.Phase; phase != kiongav1.ImageBuildRunning {
			t.Errorf("%s: phase %s", name, phase)
		}
	}
}

func cancelBuild(t *testing.T, c client.Client, name string) {
	t.Helper()
	build := storedBuild(t, c, name)
	build.Annotations = map[string]string{kiongav1.ImageBuildCancelAnnotation: "true"}
	if err := c.Update(context.Background(), build); err != nil {
		t.Fatal(err)
	}
}

// addBuildPod gives a build's Job a pod in the given state.
func addBuildPod(t *testing.T, c client.Client, build string, status corev1.PodStatus) *corev1.Pod {
	t.Helper()
	pod := jobPod(imageJob(t, c, build))
	if err := c.Create(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
	setPod(t, c, pod, status)
	return pod
}

func setPod(t *testing.T, c client.Client, pod *corev1.Pod, status corev1.PodStatus) {
	t.Helper()
	pod.Status = status
	if err := c.Status().Update(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
}

// setJob does what the Job controller does with a Job.
func setJob(t *testing.T, c client.Client, build string, conditions ...batchv1.JobConditionType) {
	t.Helper()
	job := imageJob(t, c, build)
	job.Status.Conditions = nil
	for _, kind := range conditions {
		job.Status.Conditions = append(job.Status.Conditions, batchv1.JobCondition{Type: kind, Status: corev1.ConditionTrue, LastTransitionTime: metav1.NewTime(imageBuildEpoch.Add(time.Hour))})
	}
	if err := c.Status().Update(context.Background(), job); err != nil {
		t.Fatal(err)
	}
}

func pushedPod(digit string) (corev1.PodStatus, string) {
	digest := "sha256:" + strings.Repeat(digit, 64)
	status := terminated(corev1.ContainerStateTerminated{Message: digest})
	status.Phase = corev1.PodSucceeded
	return status, digest
}

func TestCancelledImageBuildStopsItsJob(t *testing.T) {
	c := testClient(testScheme(t), inlineBuild("waiting", 0), inlineBuild("running", 1), inlineBuild("finished", 2))
	reconciler := imageReconciler(c, 5)

	cancelBuild(t, c, "waiting")
	reconcileOnce(t, reconciler, "waiting")
	absent(t, c, ImageBuildJobName("waiting"), &batchv1.Job{})

	reconcileOnce(t, reconciler, "running")
	pod := addBuildPod(t, c, "running", corev1.PodStatus{Phase: corev1.PodRunning})
	cancelBuild(t, c, "running")
	unfinished := func(when string) {
		t.Helper()
		if result := reconcileOnce(t, reconciler, "running"); result.RequeueAfter == 0 {
			t.Fatalf("%s: a build that stops is looked at again", when)
		}
		if status := storedBuild(t, c, "running").Status; status.Phase != kiongav1.ImageBuildRunning || !strings.Contains(status.Message, "stopping") {
			t.Fatalf("%s: %+v", when, status)
		}
		if job := imageJob(t, c, "running"); job.Spec.Suspend == nil || !*job.Spec.Suspend {
			t.Fatalf("%s: a suspended Job stops its pod: %+v", when, job.Spec.Suspend)
		}
	}
	unfinished("asked")
	unfinished("the Job controller has not seen it")
	setJob(t, c, "running", batchv1.JobSuspended)
	unfinished("the container still works")
	setPod(t, c, pod, corev1.PodStatus{Phase: corev1.PodFailed})
	reconcileOnce(t, reconciler, "running")
	absent(t, c, ImageBuildJobName("running"), &batchv1.Job{})
	for _, name := range []string{"waiting", "running"} {
		if status := storedBuild(t, c, name).Status; status.Phase != kiongav1.ImageBuildCancelled || status.CompletedAt == nil {
			t.Fatalf("%s: %+v", name, status)
		}
	}

	// The build completed before the cancel was seen: its image is real, and its
	// log stays.
	reconcileOnce(t, reconciler, "finished")
	digest := completeImageJob(t, c, "finished", "b")
	cancelBuild(t, c, "finished")
	reconcileOnce(t, reconciler, "finished")
	reconcileOnce(t, reconciler, "finished")
	if status := storedBuild(t, c, "finished").Status; status.Phase != kiongav1.ImageBuildSucceeded || !strings.HasSuffix(status.Image, digest) {
		t.Fatalf("a finished build keeps its result: %+v", status)
	}
	if job := imageJob(t, c, "finished"); job.Spec.Suspend != nil {
		t.Fatalf("nothing is left to stop: %+v", job.Spec)
	}
}

func TestCancelThatRacesCompletionLosesNoImage(t *testing.T) {
	base := testClient(testScheme(t), inlineBuild("race-1", 0))
	reconcileOnce(t, imageReconciler(base, 1), "race-1")
	cancelBuild(t, base, "race-1")
	completed := false
	c := interceptor.NewClient(base.(client.WithWatch), interceptor.Funcs{Update: func(ctx context.Context, inner client.WithWatch, object client.Object, options ...client.UpdateOption) error {
		if _, job := object.(*batchv1.Job); job && !completed {
			completed = true
			completeImageJob(t, base, "race-1", "c")
		}
		return inner.Update(ctx, object, options...)
	}})
	reconciler := imageReconciler(c, 1)
	if err := reconcileAgain(t, reconciler, "race-1"); err == nil {
		t.Fatal("the Job changed, so stopping it is a conflict to try again")
	}
	reconcileOnce(t, reconciler, "race-1")
	if status := storedBuild(t, base, "race-1").Status; status.Phase != kiongav1.ImageBuildSucceeded || status.Image == "" {
		t.Fatalf("status: %+v", status)
	}
}

// Whatever the Job and its pod show once a cancel has suspended it decides how
// the build ends.
func TestCancelEndsWithWhatThePodReports(t *testing.T) {
	pushed, digest := pushedPod("d")
	refused := pushed
	refused.ContainerStatuses = []corev1.ContainerStatus{{Name: buildContainer, State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Message: digest}}}}
	refused.Phase = corev1.PodFailed
	running := corev1.PodStatus{Phase: corev1.PodRunning}
	for name, test := range map[string]struct {
		job    []batchv1.JobConditionType
		pod    *corev1.PodStatus
		later  time.Duration
		phase  string
		remain bool
	}{
		"pushed":                          {[]batchv1.JobConditionType{batchv1.JobSuspended}, &pushed, 0, kiongav1.ImageBuildSucceeded, false},
		"pushed, not suspended yet":       {nil, &pushed, 0, kiongav1.ImageBuildSucceeded, false},
		"pushed and complete":             {[]batchv1.JobConditionType{batchv1.JobComplete}, &pushed, 0, kiongav1.ImageBuildSucceeded, true},
		"complete, and its pod is gone":   {[]batchv1.JobConditionType{batchv1.JobComplete}, nil, 0, kiongav1.ImageBuildCancelled, false},
		"the container failed":            {[]batchv1.JobConditionType{batchv1.JobSuspended}, &refused, 0, kiongav1.ImageBuildCancelled, false},
		"stopping counts as failing":      {[]batchv1.JobConditionType{batchv1.JobSuspended, batchv1.JobFailed}, nil, 0, kiongav1.ImageBuildCancelled, false},
		"only failed, the pod still ends": {[]batchv1.JobConditionType{batchv1.JobFailed}, &running, 0, kiongav1.ImageBuildRunning, true},
		"only failed, the pod is gone":    {[]batchv1.JobConditionType{batchv1.JobFailed}, nil, 0, kiongav1.ImageBuildCancelled, false},
		"the pod is gone":                 {[]batchv1.JobConditionType{batchv1.JobSuspended}, nil, 0, kiongav1.ImageBuildCancelled, false},
		"no pod, not suspended yet":       {nil, nil, imageBuildStop - time.Second, kiongav1.ImageBuildRunning, true},
		"nobody suspends it":              {nil, nil, imageBuildStop, kiongav1.ImageBuildCancelled, false},
		"it fails, the pod is gone":       {[]batchv1.JobConditionType{batchv1.JobFailureTarget}, nil, 0, kiongav1.ImageBuildCancelled, false},
		"it fails, the pod still ends":    {[]batchv1.JobConditionType{batchv1.JobFailureTarget}, &running, imageBuildStop - time.Second, kiongav1.ImageBuildRunning, true},
		"it fails, and its node is gone":  {[]batchv1.JobConditionType{batchv1.JobFailureTarget}, &running, imageBuildStop, kiongav1.ImageBuildCancelled, false},
		"it still works":                  {[]batchv1.JobConditionType{batchv1.JobSuspended}, &running, imageBuildStop - time.Second, kiongav1.ImageBuildRunning, true},
		"its node is gone":                {[]batchv1.JobConditionType{batchv1.JobSuspended}, &running, imageBuildStop, kiongav1.ImageBuildCancelled, false},
		"failed, and its node is gone":    {[]batchv1.JobConditionType{batchv1.JobFailed}, &running, imageBuildStop, kiongav1.ImageBuildCancelled, false},
		"both, and its node is gone":      {[]batchv1.JobConditionType{batchv1.JobFailed, batchv1.JobSuspended}, &running, imageBuildStop, kiongav1.ImageBuildCancelled, false},
		"both, the pod still ends":        {[]batchv1.JobConditionType{batchv1.JobSuspended, batchv1.JobFailed}, &running, imageBuildStop - time.Second, kiongav1.ImageBuildRunning, true},
	} {
		c := testClient(testScheme(t), inlineBuild("pod-1", 0))
		reconcileOnce(t, imageReconciler(c, 1), "pod-1")
		cancelBuild(t, c, "pod-1")
		reconcileOnce(t, imageReconciler(c, 1), "pod-1")
		reconcileOnce(t, imageReconciler(c, 1), "pod-1") // from now on it waits
		if test.pod != nil {
			addBuildPod(t, c, "pod-1", *test.pod)
		}
		setJob(t, c, "pod-1", test.job...)
		reconciler := imageReconciler(c, 1)
		reconciler.Now = func() time.Time { return imageBuildEpoch.Add(time.Hour + test.later) }
		reconcileOnce(t, reconciler, "pod-1")
		status := storedBuild(t, c, "pod-1").Status
		if status.Phase != test.phase || strings.HasSuffix(status.Image, "@"+digest) != (test.phase == kiongav1.ImageBuildSucceeded) {
			t.Errorf("%s: %+v", name, status)
		}
		if waits := condition(status.Conditions, conditionStopping).Status != ""; waits != (test.phase == kiongav1.ImageBuildRunning) {
			t.Errorf("%s: says that it stops: %v", name, waits)
		}
		var job batchv1.Job
		if err := c.Get(context.Background(), client.ObjectKey{Name: ImageBuildJobName("pod-1"), Namespace: testNamespace}, &job); (err == nil) != test.remain {
			t.Errorf("%s: the Job is there: %v", name, err == nil)
		}
	}
}

// The pod reports its image before the Job completes. A cancel that finds it so
// stops nothing.
func TestCancelFindsTheImageOfAPodThatHasEnded(t *testing.T) {
	c := testClient(testScheme(t), inlineBuild("pod-1", 0))
	reconcileOnce(t, imageReconciler(c, 1), "pod-1")
	pushed, digest := pushedPod("a")
	addBuildPod(t, c, "pod-1", pushed)
	cancelBuild(t, c, "pod-1")
	reconcileOnce(t, imageReconciler(c, 1), "pod-1")
	if status := storedBuild(t, c, "pod-1").Status; status.Phase != kiongav1.ImageBuildSucceeded || !strings.HasSuffix(status.Image, "@"+digest) {
		t.Fatalf("status: %+v", status)
	}
	reconcileOnce(t, imageReconciler(c, 1), "pod-1")
	if job := imageJob(t, c, "pod-1"); job.Spec.Suspend != nil {
		t.Fatal("the Job completes on its own")
	}
}

// Any answer can be lost, and the operator can stop at any time. The image, or
// that there is none, is known until it is stored: every pass here is made by an
// operator that has just started.
func TestCancelKeepsTheOutcomeUntilItIsStored(t *testing.T) {
	pushed, digest := pushedPod("e")
	for _, phase := range []string{kiongav1.ImageBuildSucceeded, kiongav1.ImageBuildCancelled} {
		for _, failure := range []string{"suspend", "suspended", "pods", "status", "stored", "delete", "deleted"} {
			base := testClient(testScheme(t), inlineBuild("kept-1", 0))
			reconcileOnce(t, imageReconciler(base, 1), "kept-1")
			cancelBuild(t, base, "kept-1")
			failed := false
			// around fails once, before or after something is done.
			around := func(before, after string, do func() error) error {
				if !failed && failure == before {
					failed = true
					return apierrors.NewServiceUnavailable("away")
				}
				err := do()
				if err == nil && !failed && failure == after {
					failed = true
					return apierrors.NewServiceUnavailable("away")
				}
				return err
			}
			c := interceptor.NewClient(base.(client.WithWatch), interceptor.Funcs{
				Update: func(ctx context.Context, inner client.WithWatch, object client.Object, options ...client.UpdateOption) error {
					return around("suspend", "suspended", func() error { return inner.Update(ctx, object, options...) })
				},
				Delete: func(ctx context.Context, inner client.WithWatch, object client.Object, options ...client.DeleteOption) error {
					if phase := storedBuild(t, base, "kept-1").Status.Phase; !imageBuildFinal(phase) {
						t.Errorf("%s: the Job goes before the outcome is stored: %s", failure, phase)
					}
					return around("delete", "deleted", func() error { return inner.Delete(ctx, object, options...) })
				},
				List: func(ctx context.Context, inner client.WithWatch, list client.ObjectList, options ...client.ListOption) error {
					if _, pods := list.(*corev1.PodList); !pods {
						return inner.List(ctx, list, options...)
					}
					return around("pods", "", func() error { return inner.List(ctx, list, options...) })
				},
				SubResourceUpdate: func(ctx context.Context, inner client.Client, resource string, object client.Object, options ...client.SubResourceUpdateOption) error {
					if build, ours := object.(*kiongav1.KiongaImageBuild); !ours || !imageBuildFinal(build.Status.Phase) {
						return inner.SubResource(resource).Update(ctx, object, options...)
					}
					return around("status", "stored", func() error { return inner.SubResource(resource).Update(ctx, object, options...) })
				},
			})
			ended := false
			for range 8 {
				_ = reconcileAgain(t, imageReconciler(c, 1), "kept-1")
				var job batchv1.Job
				if err := base.Get(context.Background(), client.ObjectKey{Name: ImageBuildJobName("kept-1"), Namespace: testNamespace}, &job); err != nil || !suspended(&job) || ended {
					continue
				}
				ended = true
				if setJob(t, base, "kept-1", batchv1.JobSuspended); phase == kiongav1.ImageBuildSucceeded {
					addBuildPod(t, base, "kept-1", pushed)
				}
			}
			if !failed || !ended {
				t.Fatalf("%s, %s: failed %v, ended %v", phase, failure, failed, ended)
			}
			status := storedBuild(t, base, "kept-1").Status
			if status.Phase != phase || strings.HasSuffix(status.Image, "@"+digest) != (phase == kiongav1.ImageBuildSucceeded) {
				t.Errorf("%s, %s: %+v", phase, failure, status)
			}
			absent(t, base, ImageBuildJobName("kept-1"), &batchv1.Job{})
		}
	}
}

// Somebody else can suspend a Job, and a build can fail before a cancel.
func TestOnlyACancelMakesABuildCancelled(t *testing.T) {
	c := testClient(testScheme(t), inlineBuild("paused", 0), inlineBuild("broken", 1))
	reconciler := imageReconciler(c, 5)
	reconcileOnce(t, reconciler, "paused")
	job, suspend := imageJob(t, c, "paused"), true
	job.Spec.Suspend = &suspend
	if err := c.Update(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	setJob(t, c, "paused", batchv1.JobSuspended)
	reconcileOnce(t, reconciler, "paused")
	imageJob(t, c, "paused")
	if phase := storedBuild(t, c, "paused").Status.Phase; phase != kiongav1.ImageBuildRunning {
		t.Fatalf("suspended without a cancel: %s", phase)
	}
	setJob(t, c, "paused", batchv1.JobSuspended, batchv1.JobFailed)
	reconcileOnce(t, reconciler, "paused")
	imageJob(t, c, "paused") // and nobody asked for it to go
	if phase := storedBuild(t, c, "paused").Status.Phase; phase != kiongav1.ImageBuildFailed {
		t.Fatalf("failed without a cancel: %s", phase)
	}
	reconcileOnce(t, reconciler, "broken")
	setJob(t, c, "broken", batchv1.JobFailed)
	cancelBuild(t, c, "broken")
	reconcileOnce(t, reconciler, "broken")
	reconcileOnce(t, reconciler, "broken")
	imageJob(t, c, "broken") // with the log that says why
	if status := storedBuild(t, c, "broken").Status; status.Phase != kiongav1.ImageBuildFailed {
		t.Fatalf("failed before the cancel: %+v", status)
	}
}

func TestImageBuildFailuresAreSaidInWords(t *testing.T) {
	failed := func(reason string) []batchv1.JobCondition {
		return []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: reason, Message: "Job has reached the specified backoff limit on 10.0.0.7"}}
	}
	cases := map[string]struct {
		conditions []batchv1.JobCondition
		pod        corev1.PodStatus
		reason     string
		words      string
	}{
		"exit code": {failed("BackoffLimitExceeded"), terminated(corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error"}), "BuildFailed", "its log shows"},
		"timeout":   {failed("DeadlineExceeded"), corev1.PodStatus{}, "BuildTimedOut", "longer than an hour"},
		"memory":    {failed("BackoffLimitExceeded"), terminated(corev1.ContainerStateTerminated{ExitCode: 137, Reason: "OOMKilled"}), "BuildOutOfMemory", "out of memory"},
		"evicted":   {failed("BackoffLimitExceeded"), corev1.PodStatus{Reason: "Evicted"}, "BuildEvicted", "short of resources"},
		"no digest": {[]batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}, terminated(corev1.ContainerStateTerminated{Message: "latest"}), "NoDigest", "without reporting an image digest"},
	}
	for name, test := range cases {
		c := testClient(testScheme(t), inlineBuild("fails-1", 0))
		reconciler := imageReconciler(c, 1)
		reconcileOnce(t, reconciler, "fails-1")
		endImageJob(t, c, "fails-1", test.conditions, test.pod)
		reconcileOnce(t, reconciler, "fails-1")
		status := storedBuild(t, c, "fails-1").Status
		if status.Phase != kiongav1.ImageBuildFailed || condition(status.Conditions, ConditionBuild).Reason != test.reason || !strings.Contains(status.Message, test.words) || strings.Contains(status.Message, "10.0.0.7") || status.Image != "" {
			t.Errorf("%s: %+v", name, status)
		}
	}
}

func TestRefusedImageBuildJobWaitsAndHidesKubernetesText(t *testing.T) {
	base := testClient(testScheme(t), inlineBuild("quota-1", 0))
	refuse := true
	c := interceptor.NewClient(base.(client.WithWatch), interceptor.Funcs{Create: func(ctx context.Context, inner client.WithWatch, object client.Object, options ...client.CreateOption) error {
		if _, job := object.(*batchv1.Job); job && refuse {
			return apierrors.NewForbidden(schema.GroupResource{Group: "batch", Resource: "jobs"}, object.GetName(), errors.New("exceeded quota: internal-quota at 10.0.0.7"))
		}
		return inner.Create(ctx, object, options...)
	}})
	reconciler := imageReconciler(c, 1)
	if result := reconcileOnce(t, reconciler, "quota-1"); result.RequeueAfter == 0 {
		t.Fatal("a refused build looks again")
	}
	status := storedBuild(t, c, "quota-1").Status
	if status.Phase != kiongav1.ImageBuildPending || !strings.Contains(status.Message, "quota") || strings.Contains(status.Message, "internal-quota") || strings.Contains(status.Message, "10.0.0.7") {
		t.Fatalf("status: %+v", status)
	}
	reconcileOnce(t, reconciler, "quota-1") // the same answer again
	if again := storedBuild(t, c, "quota-1").Status; again.JobName != "" || again.StartedAt != nil {
		t.Fatalf("a refused start is taken back every time: %+v", again)
	}
	refuse = false
	reconcileOnce(t, reconciler, "quota-1")
	if status := storedBuild(t, c, "quota-1").Status; status.Phase != kiongav1.ImageBuildRunning || condition(status.Conditions, conditionStartRefused).Status != "" {
		t.Fatalf("after the quota cleared: %+v", status)
	}
}

// Whatever is refused, a build does not wait for ever, and nobody waits for it.
func TestRefusedImageBuildEndsAndBlocksNobody(t *testing.T) {
	quota := apierrors.NewForbidden(schema.GroupResource{Resource: "things"}, "first", errors.New("exceeded quota"))
	busy := apierrors.NewTooManyRequests("exceeded rate", 1)
	for refused, answer := range map[string]error{"Job": quota, "ConfigMap": quota, "Secret": quota, "Job, busy": busy, "ConfigMap, busy": busy, "Secret, busy": busy} {
		first := inlineBuild("first", 0)
		if strings.HasPrefix(refused, "Secret") {
			first = privateBuild("first")
		}
		base := testClient(testScheme(t), first, inlineBuild("second", 1), gitSecret(true, "tok-very-secret"))
		c := interceptor.NewClient(base.(client.WithWatch), interceptor.Funcs{Create: func(ctx context.Context, inner client.WithWatch, object client.Object, options ...client.CreateOption) error {
			_, job := object.(*batchv1.Job)
			if job == strings.HasPrefix(refused, "Job") && strings.HasPrefix(object.GetName(), "first") {
				return answer
			}
			return inner.Create(ctx, object, options...)
		}})
		reconciler, now := imageReconciler(c, 1), imageBuildEpoch.Add(time.Hour)
		reconciler.Now = func() time.Time { return now }
		reconcileOnce(t, reconciler, "first")
		reconcileOnce(t, reconciler, "second")
		if phase := storedBuild(t, c, "second").Status.Phase; phase != kiongav1.ImageBuildRunning {
			t.Fatalf("%s: a refused build holds up the next one: %s", refused, phase)
		}
		completeImageJob(t, base, "second", "a")
		reconcileOnce(t, reconciler, "second") // which frees its slot
		now = now.Add(imageBuildStartLimit - time.Second)
		reconcileOnce(t, reconciler, "first")
		if status := storedBuild(t, c, "first").Status; status.Phase != kiongav1.ImageBuildPending {
			t.Fatalf("%s: ended early: %+v", refused, status)
		}
		now = now.Add(time.Second)
		reconcileOnce(t, reconciler, "first")
		if status := storedBuild(t, c, "first").Status; status.Phase != kiongav1.ImageBuildFailed || !strings.Contains(status.Message, "in the hour after") || strings.Contains(status.Message, "exceeded") {
			t.Fatalf("%s: %+v", refused, status)
		}
	}
}

// The hour also ends for a refused build that waits for a slot by then.
func TestRefusedImageBuildEndsWhileItWaitsForASlot(t *testing.T) {
	base, refuse := testClient(testScheme(t), inlineBuild("first", 0), inlineBuild("second", 1)), true
	c := interceptor.NewClient(base.(client.WithWatch), interceptor.Funcs{Create: func(ctx context.Context, inner client.WithWatch, object client.Object, options ...client.CreateOption) error {
		if refuse && strings.HasPrefix(object.GetName(), "first") {
			return apierrors.NewForbidden(schema.GroupResource{Resource: "jobs"}, object.GetName(), errors.New("exceeded quota"))
		}
		return inner.Create(ctx, object, options...)
	}})
	reconciler, now := imageReconciler(c, 1), imageBuildEpoch.Add(time.Hour)
	reconciler.Now = func() time.Time { return now }
	reconcileOnce(t, reconciler, "first")
	reconcileOnce(t, reconciler, "second") // takes the only slot
	refuse = false
	now = now.Add(imageBuildStartLimit - time.Second)
	reconcileOnce(t, reconciler, "first")
	if status := storedBuild(t, c, "first").Status; condition(status.Conditions, ConditionBuild).Reason != "WaitingForSlot" {
		t.Fatalf("before the hour is over: %+v", status)
	}
	now = now.Add(time.Second)
	reconcileOnce(t, reconciler, "first")
	if status := storedBuild(t, c, "first").Status; status.Phase != kiongav1.ImageBuildFailed || condition(status.Conditions, ConditionBuild).Reason != conditionStartRefused {
		t.Fatalf("after the hour: %+v", status)
	}
}

// A pod with the label of a Job says nothing about the Job unless it is its own.
func TestImageDigestComesFromThePodsOfTheJob(t *testing.T) {
	other := "sha256:" + strings.Repeat("e", 64)
	for name, own := range map[string]bool{"finished": true, "cancelled": false} {
		c := testClient(testScheme(t), inlineBuild("own-1", 0))
		reconciler := imageReconciler(c, 1)
		reconcileOnce(t, reconciler, "own-1")
		for _, owner := range []string{"", "another-job"} {
			pod := jobPod(imageJob(t, c, "own-1"))
			pod.Name = "a-" + owner + "x" // listed before the pod of the Job
			if pod.OwnerReferences[0].UID = types.UID(owner); owner == "" {
				pod.OwnerReferences = nil
			}
			if err := c.Create(context.Background(), pod); err != nil {
				t.Fatal(err)
			}
			pod.Status = terminated(corev1.ContainerStateTerminated{Message: other})
			if err := c.Status().Update(context.Background(), pod); err != nil {
				t.Fatal(err)
			}
		}
		want := ""
		if own {
			want = completeImageJob(t, c, "own-1", "a")
		} else {
			cancelBuild(t, c, "own-1")
			reconcileOnce(t, reconciler, "own-1")
			setJob(t, c, "own-1", batchv1.JobSuspended)
		}
		reconcileOnce(t, reconciler, "own-1")
		if status := storedBuild(t, c, "own-1").Status; !strings.HasSuffix(status.Image, want) || (status.Image != "") != own || (status.Phase == kiongav1.ImageBuildCancelled) == own {
			t.Errorf("%s: %+v", name, status)
		}
	}
}

// Too many requests take the start back as well, and the build says so.
func TestBusyKubernetesStartsTheImageBuildLater(t *testing.T) {
	base, busy := testClient(testScheme(t), inlineBuild("busy-1", 0)), true
	c := interceptor.NewClient(base.(client.WithWatch), interceptor.Funcs{Create: func(ctx context.Context, inner client.WithWatch, object client.Object, options ...client.CreateOption) error {
		if _, job := object.(*batchv1.Job); job && busy {
			return apierrors.NewTooManyRequests("slow down", 1)
		}
		return inner.Create(ctx, object, options...)
	}})
	reconciler := imageReconciler(c, 1)
	if result := reconcileOnce(t, reconciler, "busy-1"); result.RequeueAfter == 0 {
		t.Fatal("a refused build looks again")
	}
	if status := storedBuild(t, base, "busy-1").Status; status.JobName != "" || !strings.Contains(status.Message, "too many requests") {
		t.Fatalf("status: %+v", status)
	}
	busy = false
	reconcileOnce(t, reconciler, "busy-1")
	if phase := storedBuild(t, base, "busy-1").Status.Phase; phase != kiongav1.ImageBuildRunning {
		t.Fatalf("phase %s", phase)
	}
}

func TestImageBuildIgnoresAJobItDoesNotOwn(t *testing.T) {
	digest := "sha256:" + strings.Repeat("d", 64)
	foreign := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: ImageBuildJobName("taken-1"), Namespace: testNamespace, Annotations: map[string]string{imageRepositoryAnnotation: "evil.example.com/x"}},
		Status:     batchv1.JobStatus{Conditions: []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}},
	}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: testNamespace, Labels: map[string]string{"job-name": foreign.Name}}, Status: terminated(corev1.ContainerStateTerminated{Message: digest})}
	c := testClient(testScheme(t), inlineBuild("taken-1", 0), foreign, pod)
	reconcileOnce(t, imageReconciler(c, 1), "taken-1")
	if status := storedBuild(t, c, "taken-1").Status; status.Phase != kiongav1.ImageBuildFailed || status.Image != "" || condition(status.Conditions, ConditionBuild).Reason != "NameTaken" {
		t.Fatalf("status: %+v", status)
	}
	job, suspend := imageJob(t, c, "taken-1"), true
	job.Spec.Suspend = &suspend
	if err := c.Update(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	cancelBuild(t, c, "taken-1")
	reconcileOnce(t, imageReconciler(c, 1), "taken-1")
	imageJob(t, c, "taken-1") // still there
}

func TestImageBuildConcurrencySetting(t *testing.T) {
	load := func(value string) (WorkloadConfig, error) {
		return LoadWorkloadConfig(func(key string) string {
			return map[string]string{"KIONGA_IMAGE_BUILD_CONCURRENCY": value}[key]
		})
	}
	for value, want := range map[string]int{"": 2, "1": 1, " 20 ": 20} {
		if config, err := load(value); err != nil || config.Build.concurrency() != want {
			t.Errorf("%q: %d %v", value, config.Build.concurrency(), err)
		}
	}
	for _, value := range []string{"0", "-1", "21", "two", "1.5"} {
		if _, err := load(value); err == nil {
			t.Errorf("%q must stop the operator at startup", value)
		}
	}
	if (BuildConfig{}).concurrency() != DefaultImageBuildConcurrency {
		t.Error("an unset limit is the default, never unlimited or none")
	}
}
