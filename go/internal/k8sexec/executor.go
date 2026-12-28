// Package k8sexec runs pipeline nodes as Kubernetes Jobs.
//
// Each node attempt is one batch/v1 Job in the run's namespace, labelled
// with tenant, project, run, node and attempt. Retries are driven here (the
// Job's backoffLimit is 0) so attempts, backoff and exit codes are reported
// the same way as the Docker executor. The node timeout becomes
// activeDeadlineSeconds. Pods run non-root with all capabilities dropped,
// no privilege escalation and no service-account token.
//
// Pod events (scheduling failures, image pull errors, OOM kills, restarts)
// and the Job's terminal condition are reported as `k8s` log events, and
// workloads are typed k8s-job (with the pod name in context), never as a
// local container.
package k8sexec

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log"
	"regexp"
	"slices"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/kiongahq/platform/internal/execution"
	"github.com/kiongahq/platform/pkg/api"
)

// Reporter receives step transitions and log events.
type Reporter interface {
	Step(api.UpdateRunStepRequest)
	Event(api.LogEntry)
}

type Executor struct {
	Client    kubernetes.Interface
	Namespace func(projectID string) string
	Tenant    string
	// Poll is the status polling interval (default 2s).
	Poll time.Duration
	// DefaultTimeout applies when a node sets none (default 1h).
	DefaultTimeout time.Duration
	Sleep          func(time.Duration)
	Now            func() time.Time
}

func (e *Executor) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now().UTC()
}

func (e *Executor) sleep(ctx context.Context, d time.Duration) error {
	if e.Sleep != nil {
		e.Sleep(d)
		return ctx.Err()
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

var nameUnsafe = regexp.MustCompile(`[^a-z0-9-]+`)

// JobName is a DNS-1123 name unique per run, node and attempt (≤63 chars). The
// readable part is cut and cleaned, so the hash tells two similar nodes apart.
func JobName(runID, node string, attempt int) string {
	base := nameUnsafe.ReplaceAllString(strings.ToLower(fmt.Sprintf("kn-%s-%s", lastPart(runID, 20), node)), "-")
	sum := sha256.Sum256([]byte(runID + "\x00" + node))
	suffix := fmt.Sprintf("-%x-a%d", sum[:5], attempt)
	if len(base)+len(suffix) > 63 {
		base = base[:63-len(suffix)]
	}
	return strings.Trim(base, "-") + suffix
}

func lastPart(value string, n int) string {
	if len(value) <= n {
		return value
	}
	return value[len(value)-n:]
}

func labelValue(value string) string {
	cleaned := regexp.MustCompile(`[^A-Za-z0-9._-]+`).ReplaceAllString(value, "-")
	if len(cleaned) > 63 {
		cleaned = cleaned[:63]
	}
	return strings.Trim(cleaned, "-._")
}

// JobFor builds the Job for one node attempt.
func (e *Executor) JobFor(run api.PipelineRun, job api.PipelineJob, attempt int, env map[string]string) (*batchv1.Job, error) {
	timeout := e.DefaultTimeout
	if timeout == 0 {
		timeout = time.Hour
	}
	if job.TimeoutSeconds > 0 {
		timeout = time.Duration(job.TimeoutSeconds) * time.Second
	}
	cpu := job.Resources.CPU
	if cpu == "" {
		cpu = "500m"
	}
	memory := job.Resources.Memory
	if memory == "" {
		memory = "1Gi"
	}
	requests := corev1.ResourceList{}
	var err error
	if requests[corev1.ResourceCPU], err = resource.ParseQuantity(cpu); err != nil {
		return nil, fmt.Errorf("node %s CPU: %w", job.Name, err)
	}
	if requests[corev1.ResourceMemory], err = resource.ParseQuantity(memory); err != nil {
		return nil, fmt.Errorf("node %s memory: %w", job.Name, err)
	}
	limits := requests.DeepCopy()
	if job.Resources.GPU > 0 {
		limits["nvidia.com/gpu"] = *resource.NewQuantity(int64(job.Resources.GPU), resource.DecimalSI)
	}
	var envVars []corev1.EnvVar
	for _, key := range sortedKeys(env) {
		envVars = append(envVars, corev1.EnvVar{Name: key, Value: env[key]})
	}
	labels := map[string]string{
		"app.kubernetes.io/managed-by": "kionga",
		"kionga.dev/tenant":            labelValue(e.Tenant),
		"kionga.dev/project":           labelValue(run.ProjectID),
		"kionga.dev/run":               labelValue(run.ID),
		"kionga.dev/node":              labelValue(job.Name),
		"kionga.dev/attempt":           fmt.Sprint(attempt),
	}
	deadline := int64(timeout.Seconds())
	backoff := int32(0)
	ttl := int32(3600)
	falseValue, trueValue := false, true
	runAsUser := int64(65532)
	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: JobName(run.ID, job.Name, attempt), Namespace: e.Namespace(run.ProjectID), Labels: labels},
		Spec: batchv1.JobSpec{
			BackoffLimit: &backoff, ActiveDeadlineSeconds: &deadline, TTLSecondsAfterFinished: &ttl,
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{
					RestartPolicy:                corev1.RestartPolicyNever,
					AutomountServiceAccountToken: &falseValue,
					SecurityContext:              &corev1.PodSecurityContext{RunAsNonRoot: &trueValue, RunAsUser: &runAsUser, SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault}},
					Containers: []corev1.Container{{
						Name: "node", Image: job.Image, Command: job.Command, Env: envVars,
						Resources:       corev1.ResourceRequirements{Requests: requests, Limits: limits},
						SecurityContext: &corev1.SecurityContext{AllowPrivilegeEscalation: &falseValue, Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}}},
					}},
				},
			},
		},
	}, nil
}

func sortedKeys(values map[string]string) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && keys[j] < keys[j-1]; j-- {
			keys[j], keys[j-1] = keys[j-1], keys[j]
		}
	}
	return keys
}

// Run executes a run's container nodes with ready-set scheduling. A node in
// reused succeeded in the run that this one continues: it creates no Job, and
// its step says what reused has for it.
func (e *Executor) Run(ctx context.Context, run api.PipelineRun, jobs []api.PipelineJob, reused map[string]string, reporter Reporter, maxParallel int) map[string]error {
	start := func(ctx context.Context, job api.PipelineJob, dependencies map[string]any) (any, error) {
		if message, ok := reused[job.Name]; ok {
			reporter.Step(api.UpdateRunStepRequest{Step: job.Name, Status: "skipped", Message: message})
			return nil, nil
		}
		return e.runNode(ctx, run, job, dependencies, reporter)
	}
	_, failures := execution.Run(ctx, jobs, run.Parameters, start, func(step, status, message string) {
		reporter.Step(api.UpdateRunStepRequest{Step: step, Status: status, Message: message})
	}, maxParallel)
	return failures
}

func (e *Executor) runNode(ctx context.Context, run api.PipelineRun, job api.PipelineJob, dependencies map[string]any, reporter Reporter) (any, error) {
	if job.Kind != "container" {
		return nil, fmt.Errorf("node %s: the Kubernetes executor runs container nodes only", job.Name)
	}
	env := map[string]string{"KIONGA_RUN_ID": run.ID, "KIONGA_PROJECT_ID": run.ProjectID, "KIONGA_STEP_NAME": job.Name}
	for key, value := range job.Environment {
		env[key] = value
	}
	attempts := job.Retries + 1
	attempt := 1
	var lastErr error
	for ; ; attempt++ {
		if ctx.Err() != nil {
			return nil, e.cancelled(ctx, job, attempt, "", reporter)
		}
		spec, err := e.JobFor(run, job, attempt, env)
		if err != nil {
			reporter.Step(api.UpdateRunStepRequest{Step: job.Name, Status: "failed", Message: err.Error(), Attempt: attempt})
			return nil, err
		}
		workload := spec.Namespace + "/" + spec.Name
		if err := e.create(ctx, spec); err != nil {
			// Make sure that a Job that did get created does not keep running.
			if !e.deleteJob(spec) {
				workload = ""
			}
			if ctx.Err() != nil {
				return nil, e.cancelled(ctx, job, attempt, workload, reporter)
			}
			reporter.Step(api.UpdateRunStepRequest{Step: job.Name, Status: "failed", Message: err.Error(), Attempt: attempt, WorkloadKind: "k8s-job", WorkloadID: spec.Name})
			return nil, err
		}
		reporter.Step(api.UpdateRunStepRequest{Step: job.Name, Status: "running", Message: "Job " + workload + " created", Attempt: attempt, WorkloadKind: "k8s-job", WorkloadID: workload})
		outcome, err := e.wait(ctx, run, job, spec, attempt, reporter)
		if err == nil {
			reporter.Step(api.UpdateRunStepRequest{Step: job.Name, Status: "succeeded", Message: outcome, Attempt: attempt, WorkloadKind: "k8s-job", WorkloadID: workload, ExitCode: intPtr(0)})
			return nil, nil
		}
		if ctx.Err() != nil {
			if !e.deleteJob(spec) {
				workload = ""
			}
			return nil, e.cancelled(ctx, job, attempt, workload, reporter)
		}
		lastErr = err
		// Only a Job that failed may run again. One that nobody can ask about
		// may have done its work.
		if attempt >= attempts || errors.Is(err, errOutcomeUnknown) {
			break
		}
		if job.RetryBackoffSeconds > 0 {
			if e.sleep(ctx, time.Duration(job.RetryBackoffSeconds)*time.Second) != nil {
				return nil, e.cancelled(ctx, job, attempt, "", reporter)
			}
		}
	}
	reporter.Step(api.UpdateRunStepRequest{Step: job.Name, Status: "failed", Message: lastErr.Error(), Attempt: attempt, WorkloadKind: "k8s-job", WorkloadID: e.Namespace(run.ProjectID) + "/" + JobName(run.ID, job.Name, attempt), ExitCode: exitCode(lastErr)})
	return nil, lastErr
}

// createTries is how often a Job is sent to a Kubernetes that does not answer.
const createTries = 5

// create returns nil once the Job of this attempt exists. It may exist although
// the answer got lost, so asking again is safe. When the answer stays away, the Job
// may even have done its work. The error is meant for the run's readers. The UID
// of the Job goes into spec, since a name alone does not say whose Job it is.
func (e *Executor) create(ctx context.Context, spec *batchv1.Job) error {
	for try := 1; ; try++ {
		made, err := e.Client.BatchV1().Jobs(spec.Namespace).Create(ctx, spec, metav1.CreateOptions{})
		exists := apierrors.IsAlreadyExists(err)
		if exists {
			if made, err = e.Client.BatchV1().Jobs(spec.Namespace).Get(ctx, spec.Name, metav1.GetOptions{}); err == nil && !sameAttempt(made, spec) {
				return fmt.Errorf("Kubernetes already has another Job named %s/%s. Remove it, then retry the run", spec.Namespace, spec.Name)
			}
		}
		if err == nil {
			spec.UID = made.UID
			return nil
		}
		log.Printf("create Job %s/%s: %v", spec.Namespace, spec.Name, err)
		if !unanswered(err) && !exists {
			return errors.New(refusal(err))
		}
		if try == createTries || e.sleep(ctx, e.poll()) != nil {
			return fmt.Errorf("Kubernetes did not answer about Job %s/%s, so %w", spec.Namespace, spec.Name, errOutcomeUnknown)
		}
	}
}

// sameAttempt reports whether found carries every label that wanted has: the
// tenant, project, run, node and attempt.
func sameAttempt(found, wanted *batchv1.Job) bool {
	for name, value := range wanted.Labels {
		if found.Labels[name] != value {
			return false
		}
	}
	return true
}

// unanswered reports whether Kubernetes neither took nor refused a request.
func unanswered(err error) bool {
	switch apierrors.ReasonForError(err) {
	case metav1.StatusReasonUnknown, metav1.StatusReasonInternalError, metav1.StatusReasonServerTimeout, metav1.StatusReasonTimeout,
		metav1.StatusReasonTooManyRequests, metav1.StatusReasonServiceUnavailable:
		return true
	}
	return false
}

// refusal says why there is no Job. The error itself can name hosts and
// accounts of the cluster, so it stays in the log.
func refusal(err error) string {
	if quotaUsedUp(err.Error()) {
		return "Kubernetes refused the Job: the quota of its namespace is used up."
	}
	return fmt.Sprintf("Kubernetes refused the Job (%s). Check the gateway log.", apierrors.ReasonForError(err))
}

func quotaUsedUp(message string) bool { return strings.Contains(message, "exceeded quota") }

// cancelled reports a node stopped by run cancellation as skipped (the run
// itself is already cancelled) and returns the context error.
func (e *Executor) cancelled(ctx context.Context, job api.PipelineJob, attempt int, workload string, reporter Reporter) error {
	request := api.UpdateRunStepRequest{Step: job.Name, Status: "skipped", Message: execution.CancelledMessage, Attempt: attempt}
	if workload != "" {
		request.Message, request.WorkloadKind, request.WorkloadID = "stopped: the run was cancelled and Job "+workload+" was deleted", "k8s-job", workload
	}
	reporter.Step(request)
	return ctx.Err()
}

// deleteJob removes a Job and, with background propagation, its pods. A
// delete without a propagation policy orphans the pods, which keeps GPUs
// and CPUs busy after cancellation. It uses its own context because the
// run's context is already cancelled. It removes only the Job of this attempt:
// one with the UID that create found or, when create got no answer, one with
// this attempt's labels. It reports whether it deleted one.
func (e *Executor) deleteJob(spec *batchv1.Job) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	jobs, uid := e.Client.BatchV1().Jobs(spec.Namespace), spec.UID
	if uid == "" {
		found, err := jobs.Get(ctx, spec.Name, metav1.GetOptions{})
		if err != nil {
			log.Printf("look for Job %s/%s to delete it: %v", spec.Namespace, spec.Name, err)
			return false
		}
		if !sameAttempt(found, spec) {
			return false
		}
		uid = found.UID
	}
	background := metav1.DeletePropagationBackground
	err := jobs.Delete(ctx, spec.Name, metav1.DeleteOptions{PropagationPolicy: &background, Preconditions: &metav1.Preconditions{UID: &uid}})
	if err != nil && !apierrors.IsNotFound(err) {
		log.Printf("delete Job %s/%s: %v", spec.Namespace, spec.Name, err)
	}
	return err == nil
}

func intPtr(value int) *int { return &value }

func (e *Executor) poll() time.Duration {
	if e.Poll == 0 {
		return 2 * time.Second
	}
	return e.Poll
}

// errOutcomeUnknown is a Job that may have succeeded, may have failed and may still run.
var errOutcomeUnknown = errors.New("nobody can tell whether it finished. Check what it did before you run this step again")

// nodeError carries the container exit code when Kubernetes reported one.
type nodeError struct {
	message string
	code    *int
}

func (n *nodeError) Error() string { return n.message }

func exitCode(err error) *int {
	if failure, ok := err.(*nodeError); ok {
		return failure.code
	}
	return nil
}

// wait polls the Job until it finishes, reporting new pod events. When Kubernetes
// does not answer it goes on asking about the same Job, until that must have ended.
func (e *Executor) wait(ctx context.Context, run api.PipelineRun, job api.PipelineJob, created *batchv1.Job, attempt int, reporter Reporter) (string, error) {
	workload := created.Namespace + "/" + created.Name
	seenEvents := map[string]bool{}
	var silentSince time.Time
	for {
		current, err := e.Client.BatchV1().Jobs(created.Namespace).Get(ctx, created.Name, metav1.GetOptions{})
		if err != nil {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			if apierrors.IsNotFound(err) {
				return "", fmt.Errorf("Job %s no longer exists, so %w", workload, errOutcomeUnknown)
			}
			if silentSince.IsZero() {
				silentSince = e.now()
				log.Printf("read Job %s: %v", workload, err)
				reporter.Step(api.UpdateRunStepRequest{Step: job.Name, Status: "running", Message: "Kubernetes does not answer. Asking again about Job " + workload, Attempt: attempt, WorkloadKind: "k8s-job", WorkloadID: workload})
			}
			if e.now().Sub(silentSince) > time.Duration(*created.Spec.ActiveDeadlineSeconds)*time.Second+time.Minute {
				return "", fmt.Errorf("Kubernetes no longer answers about Job %s, so %w", workload, errOutcomeUnknown)
			}
			if err := e.sleep(ctx, e.poll()); err != nil {
				return "", err
			}
			continue
		}
		if current.UID != created.UID {
			return "", fmt.Errorf("another Job has taken the name %s, so %w", workload, errOutcomeUnknown)
		}
		silentSince = time.Time{}
		pods := e.podsOf(ctx, created)
		e.reportEvents(ctx, run, job, attempt, created, pods, seenEvents, reporter)
		for _, condition := range current.Status.Conditions {
			if condition.Status != corev1.ConditionTrue {
				continue
			}
			switch condition.Type {
			case batchv1.JobComplete:
				return "Job " + created.Name + " completed", nil
			case batchv1.JobFailed:
				message, code := failureDetail(pods, condition)
				return "", &nodeError{message: message, code: code}
			}
		}
		if err := e.sleep(ctx, e.poll()); err != nil {
			return "", err
		}
	}
}

// podsOf returns the pods of exactly this Job. A pod of an earlier Job of the same
// name can still be there and has the same label.
func (e *Executor) podsOf(ctx context.Context, job *batchv1.Job) []corev1.Pod {
	found, err := e.Client.CoreV1().Pods(job.Namespace).List(ctx, metav1.ListOptions{LabelSelector: "job-name=" + job.Name})
	if err != nil {
		return nil // what there is to say about them can wait for the next time
	}
	return slices.DeleteFunc(found.Items, func(pod corev1.Pod) bool { return !metav1.IsControlledBy(&pod, job) })
}

// failureDetail explains a failed Job from its pod's container state.
func failureDetail(pods []corev1.Pod, condition batchv1.JobCondition) (string, *int) {
	message := fmt.Sprintf("Job failed: %s %s", condition.Reason, condition.Message)
	if condition.Reason == "DeadlineExceeded" {
		message = "Job exceeded its timeout (activeDeadlineSeconds) and was stopped"
	}
	for _, pod := range pods {
		for _, status := range pod.Status.ContainerStatuses {
			if terminated := status.State.Terminated; terminated != nil {
				code := int(terminated.ExitCode)
				detail := fmt.Sprintf("container %s exited with code %d (%s)", status.Name, terminated.ExitCode, terminated.Reason)
				if terminated.Reason == "OOMKilled" {
					detail = fmt.Sprintf("container %s was killed for exceeding its memory limit (OOMKilled, exit %d)", status.Name, terminated.ExitCode)
				}
				return detail, &code
			}
			if waiting := status.State.Waiting; waiting != nil && waiting.Reason != "" {
				return fmt.Sprintf("container %s never started: %s %s", status.Name, waiting.Reason, waiting.Message), nil
			}
		}
	}
	return strings.TrimSpace(message), nil
}

func (e *Executor) reportEvents(ctx context.Context, run api.PipelineRun, job api.PipelineJob, attempt int, created *batchv1.Job, pods []corev1.Pod, seen map[string]bool, reporter Reporter) {
	objects := []metav1.ObjectMeta{created.ObjectMeta}
	for _, pod := range pods {
		objects = append(objects, pod.ObjectMeta)
	}
	for _, object := range objects {
		name := object.Name
		events, err := e.Client.CoreV1().Events(created.Namespace).List(ctx, metav1.ListOptions{FieldSelector: "involvedObject.name=" + name})
		if err != nil {
			continue
		}
		for _, event := range events.Items {
			key := string(event.UID) + fmt.Sprint(event.Count)
			// Events outlive what they are about, so the name alone is not enough.
			if seen[key] || event.InvolvedObject.UID != object.UID {
				continue
			}
			seen[key] = true
			severity := "info"
			if event.Type == corev1.EventTypeWarning {
				severity = "warn"
			}
			at := event.LastTimestamp.Time
			if at.IsZero() {
				at = e.now()
			}
			kind, message := "k8s-pod", event.Reason+": "+event.Message
			if event.InvolvedObject.Kind != "Pod" {
				kind, message = "k8s-job", jobEvent(created.Namespace+"/"+name, event)
			}
			reporter.Event(api.LogEntry{Timestamp: at.UTC(), ProjectID: run.ProjectID, PipelineID: run.DefinitionID, RunID: run.ID, Node: job.Name, Attempt: attempt,
				WorkloadKind: kind, WorkloadID: created.Namespace + "/" + name, Source: "k8s", Severity: severity,
				Message: message, Context: map[string]any{"object": event.InvolvedObject.Kind + "/" + name, "count": event.Count}})
		}
	}
}

// jobEvent says what happened to a Job. Kubernetes' own words about it can quote
// admission rules and service accounts, so they stay in the log.
func jobEvent(workload string, event corev1.Event) string {
	if event.Type != corev1.EventTypeWarning {
		return event.Reason
	}
	log.Printf("Job %s: %s: %s", workload, event.Reason, event.Message)
	if quotaUsedUp(event.Message) {
		return event.Reason + ": the quota of the namespace is used up."
	}
	return event.Reason + ". Check the gateway log."
}
