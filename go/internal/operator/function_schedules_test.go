package operator

import (
	"context"
	"slices"
	"strings"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kiongahq/platform/internal/functrigger"
	kiongav1 "github.com/kiongahq/platform/pkg/kube/v1alpha1"
)

const testTriggerImage = "ghcr.io/kiongahq/operator@sha256:0123"

func scheduledFunction(name string, workload kiongav1.WorkloadSpec, crons ...string) *kiongav1.KiongaFunction {
	schedules := make([]kiongav1.FunctionSchedule, 0, len(crons))
	for _, cron := range crons {
		schedules = append(schedules, kiongav1.FunctionSchedule{Cron: cron})
	}
	return &kiongav1.KiongaFunction{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace, Generation: 1},
		Spec: kiongav1.FunctionSpec{WorkloadSpec: workload, Schedules: schedules}}
}

func scheduleReconciler(c client.Client) *WorkloadReconciler {
	config := testConfig()
	config.TriggerImage = testTriggerImage
	return &WorkloadReconciler{Client: c, Kind: FunctionKind, Config: config, Capabilities: Capabilities{KEDAHTTP: true}}
}

func setSchedules(t *testing.T, c client.Client, name string, mutate func(*kiongav1.KiongaFunction)) {
	t.Helper()
	var fn kiongav1.KiongaFunction
	get(t, c, name, &fn)
	mutate(&fn)
	fn.Generation++
	if err := c.Update(context.Background(), &fn); err != nil {
		t.Fatal(err)
	}
}

func scheduleCronJobs(t *testing.T, c client.Client, function string) []string {
	t.Helper()
	var list batchv1.CronJobList
	if err := c.List(context.Background(), &list, client.InNamespace(testNamespace), client.MatchingLabels{FunctionScheduleLabel: function}); err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, item := range list.Items {
		names = append(names, item.Name)
	}
	slices.Sort(names)
	return names
}

func argValue(args []string, flag string) string {
	for i, arg := range args {
		if arg == flag && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func TestFunctionScheduleBecomesAnOwnedCronJob(t *testing.T) {
	fn := scheduledFunction("nightly", kiongav1.WorkloadSpec{Image: "nightly:1"}, "0  3 * * *")
	c := testClient(testScheme(t, HTTPScaledObjectGVK), fn)
	reconcileOnce(t, scheduleReconciler(c), "nightly")

	var cronJob batchv1.CronJob
	get(t, c, "nightly-cron-0", &cronJob)
	var stored kiongav1.KiongaFunction
	get(t, c, "nightly", &stored)
	if !metav1.IsControlledBy(&cronJob, &stored) {
		t.Fatalf("the function must own its CronJob so deleting it deletes the schedule: %#v", cronJob.OwnerReferences)
	}
	spec := cronJob.Spec
	if spec.Schedule != "0 3 * * *" || spec.TimeZone == nil || *spec.TimeZone != ScheduleTimeZone {
		t.Fatalf("schedule %q in %v: want the normalized expression in UTC", spec.Schedule, spec.TimeZone)
	}
	if spec.ConcurrencyPolicy != batchv1.ForbidConcurrent || *spec.StartingDeadlineSeconds != 300 ||
		*spec.SuccessfulJobsHistoryLimit != 3 || *spec.FailedJobsHistoryLimit != 3 || *spec.Suspend {
		t.Fatalf("cronjob policy: %#v", spec)
	}
	job := spec.JobTemplate.Spec
	if *job.BackoffLimit != 0 || job.ActiveDeadlineSeconds == nil {
		t.Fatalf("a slot is called at most once and bounded in time: %#v", job)
	}
	pod := job.Template.Spec
	if *pod.AutomountServiceAccountToken || !*pod.SecurityContext.RunAsNonRoot || pod.SecurityContext.RunAsUser == nil {
		t.Fatalf("pod security: %#v", pod)
	}
	if job.Template.Labels["kionga.dev/component"] != ScheduleComponent || job.Template.Labels["kionga.dev/workload"] != "" {
		t.Fatalf("schedule pods carry the schedule component, never the function's pod selector: %v", job.Template.Labels)
	}
	container := pod.Containers[0]
	if container.Image != testTriggerImage || container.Args[0] != functrigger.Command {
		t.Fatalf("container: %#v", container)
	}
	if argValue(container.Args, "--url") != stored.Status.InternalURL || argValue(container.Args, "--host") != "nightly-route.team-a.svc.cluster.local" {
		t.Fatalf("the schedule must call the function where the gateway does (%s): %v", stored.Status.InternalURL, container.Args)
	}
	scheduled := condition(stored.Status.Conditions, ConditionScheduled)
	if scheduled.Status != metav1.ConditionTrue || !strings.Contains(scheduled.Message, "0 3 * * * (UTC)") {
		t.Fatalf("Scheduled condition: %#v", scheduled)
	}
}

func TestFunctionScheduleUpdatesAndCleansUp(t *testing.T) {
	fn := scheduledFunction("nightly", kiongav1.WorkloadSpec{Image: "nightly:1"}, "0 3 * * *", "30 * * * *")
	c := testClient(testScheme(t, HTTPScaledObjectGVK), fn)
	reconciler := scheduleReconciler(c)
	reconcileOnce(t, reconciler, "nightly")
	if got := scheduleCronJobs(t, c, "nightly"); !slices.Equal(got, []string{"nightly-cron-0", "nightly-cron-1"}) {
		t.Fatalf("cronjobs: %v", got)
	}
	// A CronJob the operator did not create is never touched.
	foreign := &batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Name: "nightly-cron-7", Namespace: testNamespace, Labels: map[string]string{FunctionScheduleLabel: "nightly"}},
		Spec: batchv1.CronJobSpec{Schedule: "* * * * *"}}
	if err := c.Create(context.Background(), foreign); err != nil {
		t.Fatal(err)
	}

	// Change the expression and switch to CPU scaling: the call goes to the Service.
	one := int32(1)
	setSchedules(t, c, "nightly", func(fn *kiongav1.KiongaFunction) {
		fn.Spec.Schedules = []kiongav1.FunctionSchedule{{Cron: "*/5 * * * *"}}
		fn.Spec.Scaling = kiongav1.ScalingSpec{Metric: kiongav1.ScalingMetricCPU}
		fn.Spec.Replicas = &kiongav1.WorkloadReplicaSpec{Min: one, Max: 2}
	})
	reconcileOnce(t, reconciler, "nightly")
	if got := scheduleCronJobs(t, c, "nightly"); !slices.Equal(got, []string{"nightly-cron-0", "nightly-cron-7"}) {
		t.Fatalf("a removed schedule must lose its CronJob, a foreign one stays: %v", got)
	}
	var cronJob batchv1.CronJob
	get(t, c, "nightly-cron-0", &cronJob)
	args := cronJob.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Args
	if cronJob.Spec.Schedule != "*/5 * * * *" || argValue(args, "--url") != "http://nightly.team-a.svc.cluster.local:8080" || argValue(args, "--host") != "" {
		t.Fatalf("updated cronjob: %s %v", cronJob.Spec.Schedule, args)
	}

	// Removing every schedule removes the CronJobs and the condition.
	setSchedules(t, c, "nightly", func(fn *kiongav1.KiongaFunction) { fn.Spec.Schedules = nil })
	reconcileOnce(t, reconciler, "nightly")
	if got := scheduleCronJobs(t, c, "nightly"); !slices.Equal(got, []string{"nightly-cron-7"}) {
		t.Fatalf("cronjobs after removing every schedule: %v", got)
	}
	var stored kiongav1.KiongaFunction
	get(t, c, "nightly", &stored)
	if condition(stored.Status.Conditions, ConditionScheduled).Type != "" {
		t.Fatalf("no schedules, no Scheduled condition: %#v", stored.Status.Conditions)
	}
}

func TestFunctionScheduleRemovedWhileTheWorkloadIsInvalid(t *testing.T) {
	fn := scheduledFunction("nightly", kiongav1.WorkloadSpec{Image: "nightly:1"}, "0 3 * * *")
	c := testClient(testScheme(t, HTTPScaledObjectGVK), fn)
	reconciler := scheduleReconciler(c)
	reconcileOnce(t, reconciler, "nightly")
	// A missing Secret makes the workload invalid; the schedule edit still applies.
	setSchedules(t, c, "nightly", func(fn *kiongav1.KiongaFunction) {
		fn.Spec.SecretRefs = []kiongav1.SecretReference{{Name: "missing"}}
		fn.Spec.Schedules = nil
	})
	reconcileOnce(t, reconciler, "nightly")
	absent(t, c, "nightly-cron-0", &batchv1.CronJob{})
	var stored kiongav1.KiongaFunction
	get(t, c, "nightly", &stored)
	if condition(stored.Status.Conditions, ConditionReady).Reason != "SecretNotFound" {
		t.Fatalf("status: %#v", stored.Status)
	}
}

func TestFunctionScheduleRefusals(t *testing.T) {
	cases := map[string]struct {
		fn     *kiongav1.KiongaFunction
		image  string
		reason string
		want   []string
	}{
		"no trigger image": {scheduledFunction("nightly", kiongav1.WorkloadSpec{Image: "nightly:1"}, "0 3 * * *"), "", reasonTriggerImageNotConfigured, []string{}},
		"invalid cron":     {scheduledFunction("nightly", kiongav1.WorkloadSpec{Image: "nightly:1"}, "0 3 * * *", "61 * * * *"), testTriggerImage, "InvalidSchedule", []string{"nightly-cron-0"}},
		"descriptor":       {scheduledFunction("nightly", kiongav1.WorkloadSpec{Image: "nightly:1"}, "@hourly"), testTriggerImage, "InvalidSchedule", []string{}},
		"name too long":    {scheduledFunction(strings.Repeat("a", 46), kiongav1.WorkloadSpec{Image: "nightly:1"}, "0 3 * * *"), testTriggerImage, "InvalidName", []string{}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := testClient(testScheme(t, HTTPScaledObjectGVK), tc.fn)
			reconciler := scheduleReconciler(c)
			reconciler.Config.TriggerImage = tc.image
			reconcileOnce(t, reconciler, tc.fn.Name)
			if got := scheduleCronJobs(t, c, tc.fn.Name); !slices.Equal(got, tc.want) {
				t.Fatalf("cronjobs %v, want %v", got, tc.want)
			}
			var stored kiongav1.KiongaFunction
			get(t, c, tc.fn.Name, &stored)
			scheduled := condition(stored.Status.Conditions, ConditionScheduled)
			if scheduled.Status != metav1.ConditionFalse || scheduled.Reason != tc.reason || scheduled.Message == "" {
				t.Fatalf("Scheduled condition: %#v", scheduled)
			}
		})
	}
}

func TestApplicationsHaveNoSchedules(t *testing.T) {
	if ApplicationKind.Schedules != nil {
		t.Fatal("KiongaApplication has no spec.schedules")
	}
	app := application("billing", kiongav1.WorkloadSpec{Image: "billing:1"})
	c := testClient(testScheme(t, HTTPScaledObjectGVK), app)
	config := testConfig()
	config.TriggerImage = testTriggerImage
	reconcileOnce(t, &WorkloadReconciler{Client: c, Kind: ApplicationKind, Config: config, Capabilities: Capabilities{KEDAHTTP: true}}, "billing")
	if got := scheduleCronJobs(t, c, "billing"); len(got) != 0 {
		t.Fatalf("cronjobs: %v", got)
	}
}

func TestLoadWorkloadConfigReadsTheTriggerImage(t *testing.T) {
	config, err := LoadWorkloadConfig(func(key string) string {
		if key == "KIONGA_FUNCTION_TRIGGER_IMAGE" {
			return " " + testTriggerImage + " "
		}
		return ""
	})
	if err != nil || config.TriggerImage != testTriggerImage {
		t.Fatalf("%q %v", config.TriggerImage, err)
	}
}
