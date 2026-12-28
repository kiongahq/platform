package k8sexec

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	kubetesting "k8s.io/client-go/testing"

	"github.com/kiongahq/platform/pkg/api"
)

type recorder struct {
	mu     sync.Mutex
	steps  []api.UpdateRunStepRequest
	events []api.LogEntry
}

func (r *recorder) Step(step api.UpdateRunStepRequest) {
	r.mu.Lock()
	r.steps = append(r.steps, step)
	r.mu.Unlock()
}
func (r *recorder) Event(entry api.LogEntry) {
	r.mu.Lock()
	r.events = append(r.events, entry)
	r.mu.Unlock()
}

// cluster simulates the Job controller: each created Job finishes with the
// outcome scripted for its node (succeeded, failed exit N, oom).
type cluster struct {
	client  *fake.Clientset
	outcome func(node string, attempt string) (bool, int32, string)
	mu      sync.Mutex
	started map[string]time.Time
}

func newCluster(outcome func(node, attempt string) (bool, int32, string)) *cluster {
	c := &cluster{client: fake.NewSimpleClientset(), outcome: outcome, started: map[string]time.Time{}}
	// Like Kubernetes, give every Job a UID.
	made := 0
	c.client.PrependReactor("create", "jobs", func(action kubetesting.Action) (bool, runtime.Object, error) {
		job := action.(kubetesting.CreateAction).GetObject().(*batchv1.Job).DeepCopy()
		c.mu.Lock()
		made++
		job.UID = types.UID(fmt.Sprintf("job-%d", made))
		c.mu.Unlock()
		if err := c.client.Tracker().Create(batchv1.SchemeGroupVersion.WithResource("jobs"), job, job.Namespace); err != nil {
			return true, nil, err
		}
		return true, job, nil
	})
	return c
}

func (c *cluster) finish(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Millisecond):
		}
		jobs, _ := c.client.BatchV1().Jobs("").List(ctx, metav1.ListOptions{})
		for _, job := range jobs.Items {
			if len(job.Status.Conditions) > 0 {
				continue
			}
			c.mu.Lock()
			first, seen := c.started[job.Name]
			if !seen {
				c.started[job.Name] = time.Now()
				first = time.Now()
			}
			c.mu.Unlock()
			if time.Since(first) < 30*time.Millisecond {
				continue
			}
			ok, code, reason := c.outcome(job.Labels["kionga.dev/node"], job.Labels["kionga.dev/attempt"])
			pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: job.Name + "-pod", Namespace: job.Namespace, UID: "pod-of-" + job.UID, Labels: map[string]string{"job-name": job.Name},
				OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(&job, batchv1.SchemeGroupVersion.WithKind("Job"))}},
				Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{Name: "node", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: code, Reason: reason}}}}}}
			_, _ = c.client.CoreV1().Pods(job.Namespace).Create(ctx, pod, metav1.CreateOptions{})
			if reason == "OOMKilled" {
				_, _ = c.client.CoreV1().Events(job.Namespace).Create(ctx, &corev1.Event{ObjectMeta: metav1.ObjectMeta{Name: pod.Name + ".oom", Namespace: job.Namespace, UID: "oom-" + "x"},
					InvolvedObject: corev1.ObjectReference{Kind: "Pod", Name: pod.Name, UID: pod.UID}, Type: corev1.EventTypeWarning, Reason: "OOMKilling", Message: "Memory cgroup out of memory", Count: 1}, metav1.CreateOptions{})
			}
			condition := batchv1.JobCondition{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}
			if !ok {
				condition = batchv1.JobCondition{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded"}
			}
			job.Status.Conditions = []batchv1.JobCondition{condition}
			_, _ = c.client.BatchV1().Jobs(job.Namespace).UpdateStatus(ctx, &job, metav1.UpdateOptions{})
		}
	}
}

func executorFor(c *cluster) *Executor {
	return &Executor{Client: c.client, Namespace: func(project string) string { return "kionga-" + project }, Tenant: "acme", Poll: 5 * time.Millisecond, Sleep: func(time.Duration) {}}
}

func TestJobSpecIsHardenedLabelledAndBounded(t *testing.T) {
	e := executorFor(newCluster(nil))
	run := api.PipelineRun{ID: "run-123456789012345678901234567890", ProjectID: "prj-1"}
	job, err := e.JobFor(run, api.PipelineJob{Name: "train", Kind: "container", Image: "ghcr.io/a/b@sha256:abc", Command: []string{"python", "t.py"}, TimeoutSeconds: 600, Resources: api.JobResources{CPU: "2", Memory: "4Gi", GPU: 1}}, 2, map[string]string{"B": "2", "A": "1"})
	if err != nil {
		t.Fatal(err)
	}
	pod := job.Spec.Template.Spec
	container := pod.Containers[0]
	if len(job.Name) > 63 || !strings.HasSuffix(job.Name, "-a2") || job.Namespace != "kionga-prj-1" {
		t.Fatalf("name/namespace: %s %s", job.Name, job.Namespace)
	}
	if *job.Spec.BackoffLimit != 0 || *job.Spec.ActiveDeadlineSeconds != 600 || pod.RestartPolicy != corev1.RestartPolicyNever {
		t.Fatal("retries/timeout must be driven by Kionga")
	}
	if *pod.AutomountServiceAccountToken || !*pod.SecurityContext.RunAsNonRoot || *container.SecurityContext.AllowPrivilegeEscalation || container.SecurityContext.Capabilities.Drop[0] != "ALL" {
		t.Fatal("pod not hardened")
	}
	if container.Resources.Limits.Cpu().String() != "2" || container.Resources.Limits.Memory().String() != "4Gi" || gpuLimit(container) != "1" {
		t.Fatalf("resources: %+v", container.Resources)
	}
	if job.Labels["kionga.dev/tenant"] != "acme" || job.Labels["kionga.dev/node"] != "train" || job.Labels["kionga.dev/attempt"] != "2" || container.Env[0].Name != "A" {
		t.Fatalf("labels/env: %+v %+v", job.Labels, container.Env)
	}
}

func TestRunsDAGWithRetriesAndReportsKubernetesFacts(t *testing.T) {
	c := newCluster(func(node, attempt string) (bool, int32, string) {
		switch {
		case node == "flaky" && attempt == "1":
			return false, 3, "Error"
		case node == "oom":
			return false, 137, "OOMKilled"
		}
		return true, 0, "Completed"
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.finish(ctx)
	rec := &recorder{}
	jobs := []api.PipelineJob{
		{Name: "extract", Kind: "container", Image: "img"},
		{Name: "flaky", Kind: "container", Image: "img", DependsOn: []string{"extract"}, Retries: 1},
		{Name: "oom", Kind: "container", Image: "img", DependsOn: []string{"extract"}},
		{Name: "after-oom", Kind: "container", Image: "img", DependsOn: []string{"oom"}},
	}
	failures := executorFor(c).Run(ctx, api.PipelineRun{ID: "run-1", ProjectID: "prj-1"}, jobs, nil, rec, 8)
	if len(failures) != 1 || failures["oom"] == nil || !strings.Contains(failures["oom"].Error(), "OOMKilled") {
		t.Fatalf("failures: %v", failures)
	}
	final := map[string]api.UpdateRunStepRequest{}
	for _, step := range rec.steps {
		final[step.Step] = step
	}
	if final["flaky"].Status != "succeeded" || final["flaky"].Attempt != 2 || final["flaky"].WorkloadKind != "k8s-job" || !strings.HasPrefix(final["flaky"].WorkloadID, "kionga-prj-1/") {
		t.Fatalf("flaky: %+v", final["flaky"])
	}
	if final["oom"].Status != "failed" || final["oom"].ExitCode == nil || *final["oom"].ExitCode != 137 {
		t.Fatalf("oom: %+v", final["oom"])
	}
	if final["after-oom"].Status != "skipped" {
		t.Fatalf("downstream of failure: %+v", final["after-oom"])
	}
	foundOOMEvent := false
	for _, event := range rec.events {
		if event.Source == "k8s" && event.WorkloadKind == "k8s-pod" && strings.Contains(event.Message, "OOMKilling") && event.Severity == "warn" && event.Node == "oom" {
			foundOOMEvent = true
		}
	}
	if !foundOOMEvent {
		t.Fatalf("pod OOM event not reported: %+v", rec.events)
	}
	jobsCreated, _ := c.client.BatchV1().Jobs("kionga-prj-1").List(ctx, metav1.ListOptions{})
	if len(jobsCreated.Items) != 4 { // extract, flaky×2, oom; after-oom is skipped, never created
		t.Fatalf("jobs created: %d", len(jobsCreated.Items))
	}
}

// What succeeded before does not run again, and what depends on it does run.
func TestReusedNodesCreateNoJob(t *testing.T) {
	c := newCluster(func(string, string) (bool, int32, string) { return true, 0, "Completed" })
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go c.finish(ctx)
	rec := &recorder{}
	jobs := []api.PipelineJob{{Name: "extract", Kind: "container", Image: "img"}, {Name: "train", Kind: "container", Image: "img", DependsOn: []string{"extract"}}}
	failures := executorFor(c).Run(ctx, api.PipelineRun{ID: "run-2", ProjectID: "prj-1"}, jobs, map[string]string{"extract": "Reused."}, rec, 1)
	if len(failures) != 0 || rec.steps[0].Step != "extract" || rec.steps[0].Status != "skipped" || rec.steps[0].Message != "Reused." {
		t.Fatalf("%v %+v", failures, rec.steps)
	}
	created, err := c.client.BatchV1().Jobs("").List(ctx, metav1.ListOptions{})
	if err != nil || len(created.Items) != 1 || created.Items[0].Labels["kionga.dev/node"] != "train" {
		t.Fatalf("jobs: %+v %v", created.Items, err)
	}
}

// A Kubernetes that does not answer says nothing about the Job: the step goes on with
// the one it has, and never does the work twice. What the error says stays in the log.
func TestAnUnansweredRequestStartsNoSecondJob(t *testing.T) {
	jobs := batchv1.SchemeGroupVersion.WithResource("jobs")
	noAnswer := errors.New("dial tcp 10.0.0.7:6443: connect: connection refused")
	missing := apierrors.NewNotFound(jobs.GroupResource(), "x")
	forbidden := apierrors.NewForbidden(jobs.GroupResource(), "x", errors.New("system:serviceaccount:secret-name"))
	quota := apierrors.NewForbidden(jobs.GroupResource(), "x", errors.New("exceeded quota: secret-name"))
	always := func(int) bool { return true }
	first := func(n int) func(int) bool { return func(call int) bool { return call <= n } }
	for name, test := range map[string]struct {
		verb    string
		err     error
		fails   func(call int) bool
		creates bool // Kubernetes made the Job, and only its answer is lost
		status  string
		message string
		asked   int // requests that create a Job
		left    int // Jobs afterwards
	}{
		"status, for a while":   {"get", noAnswer, first(3), false, "succeeded", "completed", 1, 1},
		"status, for good":      {"get", noAnswer, always, false, "failed", "no longer answers about Job", 1, 1},
		"a Job that is gone":    {"get", missing, always, false, "failed", "no longer exists", 1, 1},
		"creation, for a while": {"create", noAnswer, first(2), false, "succeeded", "completed", 3, 1},
		"creation, only lost":   {"create", noAnswer, first(1), true, "succeeded", "completed", 2, 1},
		"creation, for good":    {"create", noAnswer, always, true, "failed", "did not answer about Job kionga-prj-1/kn-run-1-charge-", 5, 0},
		"creation, forbidden":   {"create", forbidden, always, false, "failed", "refused the Job (Forbidden). Check the gateway log.", 1, 0},
		"creation, no quota":    {"create", quota, always, false, "failed", "the quota of its namespace is used up", 1, 0},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCluster(func(string, string) (bool, int32, string) { return true, 0, "Completed" })
			calls, asked := 0, 0 // of the one node, one after another
			c.client.PrependReactor(test.verb, "jobs", func(action kubetesting.Action) (bool, runtime.Object, error) {
				calls++
				if !test.fails(calls) {
					return false, nil, nil
				}
				if create, ok := action.(kubetesting.CreateAction); ok && test.creates {
					_ = c.client.Tracker().Create(jobs, create.GetObject(), action.GetNamespace())
				}
				return true, nil, test.err
			})
			c.client.PrependReactor("create", "jobs", func(kubetesting.Action) (bool, runtime.Object, error) {
				asked++
				return false, nil, nil
			})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			go c.finish(ctx)
			e, clock := executorFor(c), time.Now()
			if test.status == "failed" { // time passes between two polls
				e.Now = func() time.Time { clock = clock.Add(time.Minute); return clock }
			}
			rec := &recorder{}
			failures := e.Run(ctx, api.PipelineRun{ID: "run-1", ProjectID: "prj-1"}, []api.PipelineJob{{Name: "charge", Kind: "container", Image: "img", Retries: 2, TimeoutSeconds: 300}}, nil, rec, 1)
			last := rec.steps[len(rec.steps)-1]
			left, err := c.client.BatchV1().Jobs("").List(ctx, metav1.ListOptions{})
			if err != nil || last.Status != test.status || last.Attempt != 1 || !strings.Contains(last.Message, test.message) || (len(failures) == 0) != (test.status == "succeeded") {
				t.Errorf("%v %v %+v", err, failures, last)
			}
			if asked != test.asked || len(left.Items) != test.left {
				t.Errorf("%d requests for a Job, %d Jobs left; want %d and %d", asked, len(left.Items), test.asked, test.left)
			}
			// The Job may have done its work before it was removed.
			if test.asked == createTries && !strings.Contains(last.Message, "nobody can tell whether it finished. Check what it did before you run this step again") {
				t.Errorf("the step says %q", last.Message)
			}
			for _, step := range rec.steps {
				if strings.Contains(step.Message, "10.0.0.7") || strings.Contains(step.Message, "secret-name") {
					t.Errorf("the step says %q", step.Message)
				}
			}
			if name == "status, for a while" && !strings.Contains(rec.steps[1].Message, "Kubernetes does not answer. Asking again about Job kionga-prj-1/") {
				t.Errorf("steps: %+v", rec.steps)
			}
		})
	}
}

// Two long names that begin alike are two Jobs, and a Job of somebody else is
// neither adopted nor removed.
func TestEveryAttemptHasItsOwnJob(t *testing.T) {
	long := strings.Repeat("prepare-the-features-", 4)
	names := map[string]bool{}
	for _, attempt := range []struct {
		run, node string
		number    int
	}{{"run-1", long + "a", 1}, {"run-1", long + "b", 1}, {"run-1", long + "a", 2}, {"run-1", "Load_x", 1}, {"run-1", "load-x", 1}, {"tenant-one-run-12345678901234567890", "a", 1}, {"tenant-two-run-12345678901234567890", "a", 1}} {
		name := JobName(attempt.run, attempt.node, attempt.number)
		if names[name] || len(name) > 63 {
			t.Errorf("%+v is %s", attempt, name)
		}
		names[name] = true
	}
	c := newCluster(func(string, string) (bool, int32, string) { return true, 0, "Completed" })
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go c.finish(ctx)
	run := api.PipelineRun{ID: "run-1", ProjectID: "prj-1"}
	both := []api.PipelineJob{{Name: long + "a", Kind: "container", Image: "img"}, {Name: long + "b", Kind: "container", Image: "img"}}
	if failures := executorFor(c).Run(ctx, run, both, nil, &recorder{}, 2); len(failures) != 0 {
		t.Fatal(failures)
	}
	left, _ := c.client.BatchV1().Jobs("").List(ctx, metav1.ListOptions{})
	if len(left.Items) != 2 {
		t.Errorf("%d Jobs for two nodes", len(left.Items))
	}
	other := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: JobName("run-1", "charge", 1), Namespace: "kionga-prj-1", Labels: map[string]string{"kionga.dev/run": "run-0"}}}
	if _, err := c.client.BatchV1().Jobs(other.Namespace).Create(ctx, other, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	failures := executorFor(c).Run(ctx, run, []api.PipelineJob{{Name: "charge", Kind: "container", Image: "img"}}, nil, &recorder{}, 1)
	if err := failures["charge"]; err == nil || !strings.Contains(err.Error(), "already has another Job named kionga-prj-1/"+other.Name) {
		t.Errorf("a Job of somebody else: %v", err)
	}
	if _, err := c.client.BatchV1().Jobs(other.Namespace).Get(ctx, other.Name, metav1.GetOptions{}); err != nil {
		t.Errorf("the Job of somebody else: %v", err)
	}
}

// What Kubernetes says about a Job can name its accounts and admission rules.
// A name does not say whose Job it is. What cannot be told apart is left alone.
func TestOnlyTheJobOfThisAttemptIsWatchedAndRemoved(t *testing.T) {
	jobs := batchv1.SchemeGroupVersion.WithResource("jobs")
	run, charge := api.PipelineRun{ID: "run-1", ProjectID: "prj-1"}, []api.PipelineJob{{Name: "charge", Kind: "container", Image: "img", Retries: 2}}
	other := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: JobName("run-1", "charge", 1), Namespace: "kionga-prj-1", UID: "other", Labels: map[string]string{"kionga.dev/run": "run-0"}}}
	stays := func(t *testing.T, c *cluster) {
		t.Helper()
		for _, action := range c.client.Actions() {
			if action.GetVerb() == "delete" {
				t.Errorf("a Job of somebody else was to be deleted: %+v", action)
			}
		}
	}

	for name, stop := range map[string]bool{"no answer about it": false, "cancelled meanwhile": true} {
		t.Run(name, func(t *testing.T) {
			c := newCluster(nil)
			if err := c.client.Tracker().Add(other.DeepCopy()); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			asked := 0
			c.client.PrependReactor("get", "jobs", func(kubetesting.Action) (bool, runtime.Object, error) {
				if asked++; asked > createTries || stop && asked > 1 {
					return false, nil, nil
				}
				if stop {
					cancel()
				}
				return true, nil, errors.New("connection refused")
			})
			rec := &recorder{}
			failures := executorFor(c).Run(ctx, run, charge, nil, rec, 1)
			stays(t, c)
			last := rec.steps[len(rec.steps)-1]
			if !stop && (last.Status != "failed" || failures["charge"] == nil || !strings.Contains(last.Message, "nobody can tell whether it finished")) {
				t.Errorf("%v %+v", failures, last)
			}
			if stop && (last.Status != "skipped" || strings.Contains(last.Message, "was deleted")) {
				t.Errorf("%+v", last)
			}
		})
	}

	t.Run("it takes the name", func(t *testing.T) {
		c := newCluster(nil)
		c.client.PrependReactor("get", "jobs", func(action kubetesting.Action) (bool, runtime.Object, error) {
			object, err := c.client.Tracker().Get(jobs, action.GetNamespace(), action.(kubetesting.GetAction).GetName())
			if err != nil {
				return true, nil, err
			}
			// Even with the same labels, and done, it is another Job.
			replaced := object.(*batchv1.Job).DeepCopy()
			replaced.UID, replaced.Status.Conditions = "other", []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}
			return true, replaced, nil
		})
		rec := &recorder{}
		executorFor(c).Run(t.Context(), run, charge, nil, rec, 1)
		stays(t, c)
		if last := rec.steps[len(rec.steps)-1]; last.Status != "failed" || last.Attempt != 1 || !strings.Contains(last.Message, "another Job has taken the name kionga-prj-1/"+other.Name) {
			t.Errorf("%+v", last)
		}
	})
}

// An earlier Job of the same name can leave a pod and events behind.
func TestNothingIsSaidAboutAnotherJobOfTheSameName(t *testing.T) {
	c := newCluster(func(string, string) (bool, int32, string) { return false, 3, "Error" })
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	name, namespace := JobName("run-1", "charge", 1), "kionga-prj-1"
	before := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, UID: "before"}}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "a-before", Namespace: namespace, UID: "pod-before", Labels: map[string]string{"job-name": name},
		OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(before, batchv1.SchemeGroupVersion.WithKind("Job"))}},
		Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{Name: "node", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 9, Reason: "Error"}}}}}}
	if err := c.client.Tracker().Add(pod); err != nil {
		t.Fatal(err)
	}
	c.client.PrependReactor("list", "events", func(action kubetesting.Action) (bool, runtime.Object, error) {
		about := strings.TrimPrefix(action.(kubetesting.ListAction).GetListRestrictions().Fields.String(), "involvedObject.name=")
		var found corev1.EventList
		for _, uid := range []types.UID{"job-1", "before", "pod-of-job-1", "pod-before"} {
			found.Items = append(found.Items, corev1.Event{ObjectMeta: metav1.ObjectMeta{UID: "event-" + uid}, Type: corev1.EventTypeNormal, Reason: string(uid),
				InvolvedObject: corev1.ObjectReference{Name: about, UID: uid}})
		}
		return true, &found, nil
	})
	go c.finish(ctx)
	rec := &recorder{}
	executorFor(c).Run(ctx, api.PipelineRun{ID: "run-1", ProjectID: "prj-1"}, []api.PipelineJob{{Name: "charge", Kind: "container", Image: "img"}}, nil, rec, 1)
	last := rec.steps[len(rec.steps)-1]
	if last.Status != "failed" || last.ExitCode == nil || *last.ExitCode != 3 || !strings.Contains(last.Message, "code 3") {
		t.Errorf("the failure: %+v", last)
	}
	said := []string{}
	for _, event := range rec.events {
		said = append(said, event.Message)
	}
	if want := []string{"job-1", "pod-of-job-1"}; !slices.Equal(said, want) {
		t.Errorf("the events: %q, want %q", said, want)
	}
}

// A cancelled step says that its Job was deleted only when that is so.
func TestCancelDoesNotClaimToDeleteAJobThatIsGone(t *testing.T) {
	for name, gone := range map[string]bool{"deleted": false, "gone already": true} {
		t.Run(name, func(t *testing.T) {
			c := newCluster(nil)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			c.client.PrependReactor("get", "jobs", func(kubetesting.Action) (bool, runtime.Object, error) {
				cancel()
				return false, nil, nil
			})
			if gone {
				c.client.PrependReactor("delete", "jobs", func(action kubetesting.Action) (bool, runtime.Object, error) {
					return true, nil, apierrors.NewNotFound(batchv1.Resource("jobs"), action.(kubetesting.DeleteAction).GetName())
				})
			}
			rec := &recorder{}
			executorFor(c).Run(ctx, api.PipelineRun{ID: "run-1", ProjectID: "prj-1"}, []api.PipelineJob{{Name: "charge", Kind: "container", Image: "img"}}, nil, rec, 1)
			last := rec.steps[len(rec.steps)-1]
			if last.Status != "skipped" || strings.Contains(last.Message, "was deleted") == gone || (last.WorkloadID == "") != gone {
				t.Errorf("%+v", last)
			}
		})
	}
}

func TestJobEventsKeepTheirDetailsInTheLog(t *testing.T) {
	c := newCluster(func(string, string) (bool, int32, string) { return true, 0, "Completed" })
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c.client.PrependReactor("list", "events", func(action kubetesting.Action) (bool, runtime.Object, error) {
		of := action.(kubetesting.ListAction).GetListRestrictions().Fields.String()
		kind, uid := "Job", types.UID("job-1")
		if strings.HasSuffix(of, "-pod") {
			kind, uid = "Pod", "pod-of-job-1"
		}
		event := func(id, level, reason, message string) corev1.Event {
			return corev1.Event{ObjectMeta: metav1.ObjectMeta{UID: types.UID(kind + id)}, InvolvedObject: corev1.ObjectReference{Kind: kind, UID: uid}, Type: level, Reason: reason, Message: message}
		}
		return true, &corev1.EventList{Items: []corev1.Event{
			event("1", corev1.EventTypeWarning, "FailedCreate", "serviceaccount secret-name not found"),
			event("2", corev1.EventTypeWarning, "FailedCreate", "exceeded quota: secret-name"),
			event("3", corev1.EventTypeNormal, "Suspended", "secret-name"),
		}}, nil
	})
	go c.finish(ctx)
	rec := &recorder{}
	executorFor(c).Run(ctx, api.PipelineRun{ID: "run-1", ProjectID: "prj-1"}, []api.PipelineJob{{Name: "charge", Kind: "container", Image: "img"}}, nil, rec, 1)
	said := map[string][]string{}
	for _, event := range rec.events {
		said[event.WorkloadKind] = append(said[event.WorkloadKind], event.Message)
	}
	if want := []string{"FailedCreate. Check the gateway log.", "FailedCreate: the quota of the namespace is used up.", "Suspended"}; !slices.Equal(said["k8s-job"], want) {
		t.Errorf("the Job: %q", said["k8s-job"])
	}
	if len(said["k8s-pod"]) != 3 || said["k8s-pod"][0] != "FailedCreate: serviceaccount secret-name not found" {
		t.Errorf("the pod: %q", said["k8s-pod"])
	}
}

func TestFunctionNodesAreRejected(t *testing.T) {
	rec := &recorder{}
	failures := executorFor(newCluster(nil)).Run(context.Background(), api.PipelineRun{ID: "r", ProjectID: "p"}, []api.PipelineJob{{Name: "f", Kind: "function", Function: "x"}}, nil, rec, 1)
	if failures["f"] == nil || !strings.Contains(failures["f"].Error(), "container nodes only") {
		t.Fatalf("failures: %v", failures)
	}
}

func gpuLimit(container corev1.Container) string {
	quantity := container.Resources.Limits["nvidia.com/gpu"]
	return quantity.String()
}

// Regression for #34: cancelling a run during node 1 deletes its Job with
// background propagation (so its pods stop) and never creates node 2's Job.
func TestCancelDeletesActiveJobAndStartsNoFurtherNode(t *testing.T) {
	c := newCluster(nil) // the Job controller never finishes a Job
	e := executorFor(c)
	e.Sleep = nil // poll on real time so cancellation interrupts the wait
	rec := &recorder{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	jobs := []api.PipelineJob{
		{Name: "train", Kind: "container", Image: "img", Resources: api.JobResources{GPU: 1}},
		{Name: "evaluate", Kind: "container", Image: "img", DependsOn: []string{"train"}},
	}
	done := make(chan map[string]error)
	go func() { done <- e.Run(ctx, api.PipelineRun{ID: "run-1", ProjectID: "prj-1"}, jobs, nil, rec, 8) }()
	first := JobName("run-1", "train", 1)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := c.client.BatchV1().Jobs("kionga-prj-1").Get(context.Background(), first, metav1.GetOptions{}); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("node 1 Job was never created")
		}
		time.Sleep(2 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("executor did not stop after cancellation")
	}
	remaining, _ := c.client.BatchV1().Jobs("").List(context.Background(), metav1.ListOptions{})
	if len(remaining.Items) != 0 {
		t.Fatalf("Jobs still present after cancel: %d", len(remaining.Items))
	}
	deleted := false
	for _, action := range c.client.Actions() {
		if action.GetVerb() == "create" && action.GetResource().Resource == "jobs" {
			if created := action.(interface{ GetObject() runtime.Object }).GetObject().(*batchv1.Job); created.Name != first {
				t.Fatalf("Job %s was created after cancellation", created.Name)
			}
		}
		if action.GetVerb() == "delete" && action.GetResource().Resource == "jobs" {
			options := action.(interface{ GetDeleteOptions() metav1.DeleteOptions }).GetDeleteOptions()
			if options.PropagationPolicy == nil || *options.PropagationPolicy != metav1.DeletePropagationBackground {
				t.Fatalf("Job deleted without background propagation: %+v", options)
			}
			if options.Preconditions == nil || options.Preconditions.UID == nil || *options.Preconditions.UID != "job-1" {
				t.Fatalf("Job deleted by its name only: %+v", options)
			}
			deleted = true
		}
	}
	if !deleted {
		t.Fatal("the active Job was not deleted")
	}
	final := map[string]api.UpdateRunStepRequest{}
	rec.mu.Lock()
	for _, step := range rec.steps {
		final[step.Step] = step
	}
	rec.mu.Unlock()
	if final["train"].Status != "skipped" || !strings.Contains(final["train"].Message, "cancelled") || final["evaluate"].Status != "skipped" {
		t.Fatalf("steps after cancel: train %+v evaluate %+v", final["train"], final["evaluate"])
	}
}
