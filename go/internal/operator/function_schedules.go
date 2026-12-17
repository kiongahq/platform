package operator

import (
	"context"
	"fmt"
	"strings"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/kiongahq/platform/internal/functrigger"
	"github.com/kiongahq/platform/internal/pipelinespec"
	kiongav1 "github.com/kiongahq/platform/pkg/kube/v1alpha1"
)

// Function schedules. Each entry of spec.schedules becomes a CronJob named
// <function>-cron-<index> that the function owns, so deleting the function
// deletes its schedules, and removing an entry deletes its CronJob. The Job
// runs the operator image's invoke-function subcommand, which POSTs an empty
// body to the function the same way the gateway invokes it: through the KEDA
// HTTP interceptor with the route host when the function scales on requests
// (so a function at zero replicas wakes), on its Service when it scales on
// CPU.
//
// Semantics, chosen to match the pipeline scheduler and the OpenFaaS
// cron-connector Compose relies on:
//   - UTC: spec.timeZone is always Etc/UTC, never the controller manager's
//     local time.
//   - No overlap: concurrencyPolicy Forbid skips a slot while the previous
//     invocation of the same schedule still runs.
//   - At most one attempt: backoffLimit 0, so a function that is not
//     idempotent is never called twice for one slot. A failed call leaves a
//     failed Job, and the next slot runs as usual.
//   - Bounded catch-up: a slot missed by more than startingDeadlineSeconds
//     (operator or control plane down) is skipped, never replayed.
const (
	// FunctionScheduleLabel carries the function name on its schedule
	// CronJobs, their Jobs and pods.
	FunctionScheduleLabel = "kionga.dev/function-schedule"
	// ScheduleComponent is the kionga.dev/component of schedule pods; the
	// chart's network policy lets them reach the interceptor and functions.
	ScheduleComponent = "function-schedule"
	// ConditionScheduled reports whether every schedule has its CronJob.
	ConditionScheduled = "Scheduled"

	ScheduleTimeZone                = "Etc/UTC"
	scheduleStartingDeadline        = int64(300)
	scheduleHistoryLimit            = int32(3)
	scheduleInvokeTimeout           = "2m"
	scheduleActiveDeadlineSeconds   = int64(180)
	scheduleRunAsUser               = int64(65532) // distroless nonroot
	scheduleContainerName           = "invoke"
	maxScheduleCronJobNameLength    = 52 // the CronJob controller appends -<11 digits>
	reasonTriggerImageNotConfigured = "TriggerImageNotConfigured"
)

// ScheduleCronJobName is the CronJob for spec.schedules[index].
func ScheduleCronJobName(function string, index int) string {
	return fmt.Sprintf("%s-cron-%d", function, index)
}

// reconcileSchedules makes the function's schedule CronJobs match
// spec.schedules and records the outcome in the Scheduled condition. It
// returns only errors worth retrying; spec problems go in the condition.
func (r *WorkloadReconciler) reconcileSchedules(ctx context.Context, object client.Object, spec *kiongav1.WorkloadSpec, status *kiongav1.WorkloadStatus) error {
	name, namespace := object.GetName(), object.GetNamespace()
	schedules := r.Kind.Schedules(object)
	desired := map[string]string{}
	var problems []string
	reason := "Scheduled"
	switch {
	case len(schedules) == 0:
	case len(schedules) > kiongav1.MaxFunctionSchedules:
		reason = "InvalidSchedule"
		problems = append(problems, fmt.Sprintf("at most %d schedules are allowed", kiongav1.MaxFunctionSchedules))
	case len(ScheduleCronJobName(name, len(schedules)-1)) > maxScheduleCronJobNameLength || len(validation.IsDNS1035Label(name)) > 0:
		reason = "InvalidName"
		problems = append(problems, fmt.Sprintf("name %q is too long or not a DNS label, so its schedules cannot be named", name))
	case r.Config.TriggerImage == "":
		reason = reasonTriggerImageNotConfigured
		problems = append(problems, "the operator has no KIONGA_FUNCTION_TRIGGER_IMAGE, so schedules do not run")
	default:
		for index, schedule := range schedules {
			expression := strings.Join(strings.Fields(schedule.Cron), " ")
			if _, _, err := pipelinespec.ParseCron(expression, "UTC"); err != nil {
				reason = "InvalidSchedule"
				problems = append(problems, fmt.Sprintf("schedules[%d]: %v", index, err))
				continue
			}
			desired[ScheduleCronJobName(name, index)] = expression
		}
	}

	var existing batchv1.CronJobList
	if err := r.List(ctx, &existing, client.InNamespace(namespace), client.MatchingLabels{FunctionScheduleLabel: name}); err != nil {
		return err
	}
	for i := range existing.Items {
		cronJob := &existing.Items[i]
		if _, keep := desired[cronJob.Name]; keep || !metav1.IsControlledBy(cronJob, object) {
			continue
		}
		// Background propagation removes the CronJob's Jobs and pods too.
		if err := r.Delete(ctx, cronJob, client.PropagationPolicy(metav1.DeletePropagationBackground)); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}

	replicas := r.Kind.DefaultReplicas
	if spec.Replicas != nil {
		replicas = *spec.Replicas
	}
	port := spec.Port
	if port == 0 {
		port = defaultWorkloadPort
	}
	plan := PlanScaling(spec.Scaling, replicas, r.Kind.DefaultMetric, r.Capabilities.KEDAHTTP)
	url, host := workloadEndpoint(plan, scalingTarget{Deployment: name, Service: name, ServicePort: port}, namespace, r.Config)
	for index := range schedules {
		cronJobName := ScheduleCronJobName(name, index)
		expression, ok := desired[cronJobName]
		if !ok {
			continue
		}
		cronJob := &batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Name: cronJobName, Namespace: namespace}}
		if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, cronJob, func() error {
			r.scheduleCronJob(cronJob, name, expression, url, host)
			return controllerutil.SetControllerReference(object, cronJob, r.Scheme())
		}); err != nil {
			if apierrors.IsInvalid(err) {
				// The API server's cron parser refused what ours accepted.
				reason = "InvalidSchedule"
				problems = append(problems, fmt.Sprintf("schedules[%d]: %v", index, err))
				continue
			}
			return err
		}
	}

	if len(schedules) == 0 {
		apimeta.RemoveStatusCondition(&status.Conditions, ConditionScheduled)
		return nil
	}
	condition := metav1.Condition{Type: ConditionScheduled, Status: metav1.ConditionTrue, Reason: reason, ObservedGeneration: object.GetGeneration()}
	if len(problems) > 0 {
		condition.Status, condition.Message = metav1.ConditionFalse, strings.Join(problems, "; ")
	} else {
		expressions := make([]string, 0, len(schedules))
		for index := range schedules {
			expressions = append(expressions, desired[ScheduleCronJobName(name, index)])
		}
		condition.Message = fmt.Sprintf("invoked on %s (UTC)", strings.Join(expressions, "; "))
	}
	apimeta.SetStatusCondition(&status.Conditions, condition)
	return nil
}

// scheduleCronJob writes the desired CronJob. Every field is set on each
// reconcile, so a hand edit is put back.
func (r *WorkloadReconciler) scheduleCronJob(cronJob *batchv1.CronJob, function, expression, url, host string) {
	labels := map[string]string{
		"app.kubernetes.io/name": function, "app.kubernetes.io/component": ScheduleComponent,
		"app.kubernetes.io/managed-by": "kionga-operator", "kionga.dev/component": ScheduleComponent,
		FunctionScheduleLabel: function,
	}
	timeZone, deadline := ScheduleTimeZone, scheduleStartingDeadline
	history, suspend := scheduleHistoryLimit, false
	backoff, active := int32(0), scheduleActiveDeadlineSeconds
	automount, nonRoot, allow, readOnly, user := false, true, false, true, scheduleRunAsUser
	args := []string{functrigger.Command, "--function", function, "--url", url, "--schedule", expression, "--timeout", scheduleInvokeTimeout}
	if host != "" {
		args = append(args, "--host", host)
	}
	cronJob.Labels = labels
	cronJob.Spec = batchv1.CronJobSpec{
		Schedule: expression, TimeZone: &timeZone, StartingDeadlineSeconds: &deadline,
		ConcurrencyPolicy: batchv1.ForbidConcurrent, Suspend: &suspend,
		SuccessfulJobsHistoryLimit: &history, FailedJobsHistoryLimit: &history,
		JobTemplate: batchv1.JobTemplateSpec{
			ObjectMeta: metav1.ObjectMeta{Labels: labels},
			Spec: batchv1.JobSpec{
				BackoffLimit: &backoff, ActiveDeadlineSeconds: &active,
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: labels},
					Spec: corev1.PodSpec{
						RestartPolicy:                corev1.RestartPolicyNever,
						AutomountServiceAccountToken: &automount,
						ImagePullSecrets:             r.Config.ImagePullSecrets,
						SecurityContext: &corev1.PodSecurityContext{
							RunAsNonRoot: &nonRoot, RunAsUser: &user,
							SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
						},
						Containers: []corev1.Container{{
							Name: scheduleContainerName, Image: r.Config.TriggerImage, Args: args,
							Resources: corev1.ResourceRequirements{
								Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("10m"), corev1.ResourceMemory: resource.MustParse("16Mi")},
								Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m"), corev1.ResourceMemory: resource.MustParse("64Mi")},
							},
							SecurityContext: &corev1.SecurityContext{
								AllowPrivilegeEscalation: &allow, ReadOnlyRootFilesystem: &readOnly, RunAsNonRoot: &nonRoot,
								Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
							},
						}},
					},
				},
			},
		},
	}
}
