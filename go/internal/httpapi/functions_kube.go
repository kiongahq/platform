package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/kiongahq/platform/internal/integrations"
	"github.com/kiongahq/platform/internal/pipelinespec"
	"github.com/kiongahq/platform/pkg/api"
	kiongav1 "github.com/kiongahq/platform/pkg/kube/v1alpha1"
)

// Functions on Kubernetes are KiongaFunction resources: the operator runs
// them as a Deployment and Service scaled by KEDA, to zero by default.
// Compose keeps faasd through the OpenFaaS API.
//
// Invocation routing. A function scaled to zero has no ready endpoints, so a
// request sent straight to its Service fails with connection refused and
// nothing scales it up. The KEDA HTTP add-on interceptor is the component
// that counts pending requests, which the external scaler turns into the
// scale-from-zero signal, and it holds each request until a replica is ready
// (KEDA_CONDITION_WAIT_TIMEOUT, 20s by default). It routes by Host header to
// the Service named in the HTTPScaledObject. So functions scaled on requests
// are invoked through the interceptor with the function's host; functions
// scaled on CPU always keep a replica and are invoked on their Service.

// functionInvoker runs one synchronous call. OpenFaaS and Kubernetes both
// satisfy it, so pipelines in functions mode run on either runtime.
type functionInvoker interface {
	Invoke(ctx context.Context, name string, payload []byte) ([]byte, error)
}

// functionRuntime returns the invoker for this install, or nil when no
// function runtime is configured.
func (s *Server) functionRuntime(project string) (functionInvoker, error) {
	if kubernetesMode() {
		access, err := s.kube()
		if err != nil {
			return nil, nil
		}
		return kubeFunctions{access: access, project: project}, nil
	}
	client, err := s.openfaas()
	if client == nil {
		return nil, err // not client: a nil pointer in an interface is not nil
	}
	return client, nil
}

func interceptorURL() string {
	if value := strings.TrimSpace(os.Getenv("KIONGA_KEDA_INTERCEPTOR_URL")); value != "" {
		return strings.TrimRight(value, "/")
	}
	return "http://keda-add-ons-http-interceptor-proxy.keda:8080"
}

const defaultFunctionPort = 8080

// functionSpec builds the KiongaFunction spec from a deploy request.
func functionSpec(req api.DeployFunctionRequest) map[string]any {
	replicas := api.ReplicaRange{Min: 0, Max: 5}
	if req.Replicas != nil {
		replicas = *req.Replicas
	}
	scaling := api.WorkloadScaling{}
	if req.Scaling != nil {
		scaling = *req.Scaling
	}
	_ = api.NormalizeScaling(&scaling) // validated by store.ValidateFunctionRequest
	spec := map[string]any{
		"image":    req.Image,
		"port":     int64(defaultFunctionPort),
		"replicas": map[string]any{"min": int64(replicas.Min), "max": int64(replicas.Max)},
		"scaling":  map[string]any{"metric": scaling.Metric, "target": int64(scaling.Target)},
	}
	if len(req.EnvVars) > 0 {
		spec["env"] = envList(req.EnvVars)
	}
	if resources := resourceRequirements(req.CPU, req.Memory); resources != nil {
		spec["resources"] = resources
	}
	visibility := req.Visibility
	if visibility == "" {
		visibility = "internal"
	}
	spec["visibility"] = visibility
	if req.RunAsUser != nil {
		spec["runAsUser"] = *req.RunAsUser
	}
	// The schedule annotation becomes spec.schedules, which the operator runs
	// as CronJobs. The other annotations stay on the function record only:
	// KiongaFunction has no spec.annotations, so the API server would drop
	// them, or refuse the object where unknown fields are an error.
	if schedules := functionSchedules(req.Annotations); len(schedules) > 0 {
		list := make([]any, 0, len(schedules))
		for _, expression := range schedules {
			list = append(list, map[string]any{"cron": expression})
		}
		spec["schedules"] = list
	}
	return spec
}

// Trigger types the console's Deploy function form offers, by the name the
// form uses. The function list reports the ones this install runs.
const (
	functionTriggerHTTP  = "http"
	functionTriggerAsync = "async"
	functionTriggerCron  = "cron"
	functionTriggerKafka = "kafka"
)

// functionTriggers lists the triggers this install can run. On Kubernetes
// the operator runs schedules as CronJobs and nothing consumes topics. On
// Compose the annotations go to faasd unchanged, and its cron-connector and
// kafka-connector act on them when they are installed.
func functionTriggers() []string {
	if kubernetesMode() {
		return []string{functionTriggerHTTP, functionTriggerAsync, functionTriggerCron}
	}
	return []string{functionTriggerHTTP, functionTriggerAsync, functionTriggerCron, functionTriggerKafka}
}

// cronFunctionTopic is the OpenFaaS topic a scheduled function subscribes to.
const cronFunctionTopic = "cron-function"

// functionSchedules splits the schedule annotation into normalized
// five-field expressions.
func functionSchedules(annotations map[string]string) []string {
	var schedules []string
	for _, expression := range strings.Split(annotations["schedule"], ";") {
		if expression = strings.Join(strings.Fields(expression), " "); expression != "" {
			schedules = append(schedules, expression)
		}
	}
	return schedules
}

// validateKubernetesFunctionTriggers refuses triggers that nothing on
// Kubernetes would act on, so a deploy never stores an inert trigger.
func validateKubernetesFunctionTriggers(annotations map[string]string) error {
	for _, topic := range strings.Split(annotations["topic"], ",") {
		if topic = strings.TrimSpace(topic); topic != "" && topic != cronFunctionTopic {
			return fmt.Errorf("topic triggers (%s) are not available on Kubernetes installs: nothing consumes topics there; use a schedule, or invoke the function from your consumer", topic)
		}
	}
	schedules := functionSchedules(annotations)
	if strings.TrimSpace(annotations["topic"]) != "" && len(schedules) == 0 {
		return fmt.Errorf("topic %s needs a schedule: nothing consumes topics on Kubernetes", cronFunctionTopic)
	}
	if len(schedules) > kiongav1.MaxFunctionSchedules {
		return fmt.Errorf("at most %d schedules are allowed on Kubernetes", kiongav1.MaxFunctionSchedules)
	}
	for _, expression := range schedules {
		if _, _, err := pipelinespec.ParseCron(expression, "UTC"); err != nil {
			return fmt.Errorf("schedule: %v", err)
		}
	}
	return nil
}

func functionObject(req api.DeployFunctionRequest, namespace string) *unstructured.Unstructured {
	return newWorkloadObject("KiongaFunction", req.Name, namespace, map[string]any{"kionga.dev/project": req.ProjectID, "kionga.dev/function": req.Name}, functionSpec(req))
}

// mapFunctionStatus: failed, ready, scaled-to-zero, or pending.
func mapFunctionStatus(object *unstructured.Unstructured) (string, int, string) {
	if object == nil {
		return "missing", 0, "the KiongaFunction resource does not exist"
	}
	state, message := mapApplicationStatus(object)
	status := readWorkloadStatus(object)
	// A schedule the operator could not set up does not stop the function
	// from serving calls, but the person who set it must see it.
	if scheduled, ok := status.condition("Scheduled"); ok && strings.EqualFold(scheduled.Status, "False") && scheduled.Message != "" {
		note := "schedule not running: " + scheduled.Message
		if message == "" {
			message = note
		} else {
			message += "; " + note
		}
	}
	return state, status.ReadyReplicas, message
}

type kubeFunctions struct {
	access  *kubeAccess
	project string
}

// target resolves where to send a call for a function resource.
func (k kubeFunctions) target(object *unstructured.Unstructured) (endpoint, host string) {
	name, namespace := object.GetName(), object.GetNamespace()
	status := readWorkloadStatus(object)
	metric, _, _ := unstructured.NestedString(object.Object, "spec", "scaling", "metric")
	port, found, _ := unstructured.NestedFieldNoCopy(object.Object, "spec", "port")
	servicePort := int64(defaultFunctionPort)
	if found && asInt64(port) > 0 {
		servicePort = asInt64(port)
	}
	if metric == "cpu" {
		return fmt.Sprintf("http://%s.%s.svc:%d", name, namespace, servicePort), ""
	}
	host = status.Host
	if host == "" {
		host = name + "." + namespace + ".svc.cluster.local"
	}
	return interceptorURL(), host
}

func (k kubeFunctions) Invoke(ctx context.Context, name string, payload []byte) ([]byte, error) {
	object, err := k.access.dynamic.Resource(functionsGVR).Namespace(k.access.namespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, functionCallerError(fmt.Sprintf("function %s is not deployed", name))
	}
	if err != nil {
		return nil, functionCallerError("could not read the deployed function")
	}
	if k.project == "" || object.GetLabels()["kionga.dev/project"] != k.project {
		return nil, functionCallerError(fmt.Sprintf("function %s is not deployed", name))
	}
	if status := readWorkloadStatus(object); !status.previousBuildDeployed() {
		if reason := status.failureReason("Ready"); reason != "" {
			return nil, functionCallerError(fmt.Sprintf("function %s failed: %s", name, reason))
		}
	}
	endpoint, host := k.target(object)
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+"/", bytes.NewReader(payload)) // #nosec G704 -- endpoint is the configured interceptor or an in-cluster Service name derived from a validated DNS label
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	if host != "" {
		request.Host = host
	}
	response, err := integrations.DeadlineClient(ctx, functionHTTPClient).Do(request) // #nosec G704 -- see above
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(response.Body, 4<<20))
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, &integrations.ProviderStatusError{Code: response.StatusCode, Body: strings.TrimSpace(string(raw))}
	}
	return raw, nil
}

// functionHTTPClient allows for a cold start: the interceptor holds the
// request while KEDA scales from zero. A pipeline step's own deadline
// replaces this limit.
var functionHTTPClient = &http.Client{Timeout: 2 * time.Minute}

func (s *Server) deployKubernetesFunction(w http.ResponseWriter, r *http.Request, req api.DeployFunctionRequest, isNew bool) {
	access, err := s.kube()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "kubernetes_unavailable", errKubernetesUnavailable.Error())
		return
	}
	if req.Visibility == "" {
		req.Visibility = "internal" // recorded as applied, not left empty
	}
	if len(req.Name) > api.MaxWorkloadNameLength {
		writeError(w, http.StatusBadRequest, "invalid_request", fmt.Sprintf("function names on Kubernetes are at most %d characters", api.MaxWorkloadNameLength))
		return
	}
	if err := validateKubernetesFunctionTriggers(req.Annotations); err != nil {
		writeError(w, http.StatusUnprocessableEntity, "unsupported_trigger", err.Error())
		return
	}
	// A function with a host follows the application host rules: a DNS
	// label that starts with a letter, no platform host name, not the
	// console host.
	if req.Visibility != "internal" {
		if err := api.ValidateApplicationName(req.Name); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request", "name: "+err.Error()+" (functions with visibility "+req.Visibility+" get a host)")
			return
		}
		if host := installHost(); host != "" && host == req.Name+"."+applicationsBaseDomain() {
			writeError(w, http.StatusBadRequest, "invalid_request", "name: the function host would collide with the console host")
			return
		}
	}
	// One name is one workload (see errNameTaken).
	if err := s.applicationNameTaken(r.Context(), access, req.Name); err != nil {
		writeNameTaken(w, err, req.Name)
		return
	}
	if !s.beginDeployment(w, req) {
		return
	}
	object, err := applyWorkload(r.Context(), access.dynamic, functionsGVR, functionObject(req, access.namespace))
	if errors.Is(err, errNameTaken) || apierrors.IsAlreadyExists(err) || apierrors.IsConflict(err) {
		writeNameTaken(w, errNameTaken, req.Name)
		return
	}
	if err != nil {
		writeError(w, http.StatusBadGateway, "deploy_failed", "Kubernetes rejected the function")
		return
	}
	item, err := s.store.UpsertFunction(req, principal(r).Subject, actor(r))
	if err != nil {
		writeMutation(w, item, err, http.StatusAccepted)
		return
	}
	if isNew {
		if err := s.applicationNameTaken(r.Context(), access, req.Name); err != nil {
			// An application of this name was created while this function
			// was deployed: take the function back (see errNameTaken).
			cleanup := context.WithoutCancel(r.Context())
			if cleanupErr := deleteWorkload(cleanup, access.dynamic, functionsGVR, access.namespace, req.Name); cleanupErr != nil {
				log.Printf("remove KiongaFunction %q after a name race: %v", req.Name, cleanupErr)
			}
			if cleanupErr := s.store.DeleteFunction(req.Name, actor(r)); cleanupErr != nil {
				log.Printf("remove function record %q after a name race: %v", req.Name, cleanupErr)
			}
			writeNameTaken(w, err, req.Name)
			return
		}
	}
	item.Status, item.Replicas, item.Message = mapFunctionStatus(object)
	if item.Status == "ready" || item.Status == "scaled-to-zero" {
		// A fresh apply has not been reconciled yet; never report a stale ready.
		item.Status = "pending"
	}
	writeJSON(w, http.StatusAccepted, item)
}

func (s *Server) listKubernetesFunctions(w http.ResponseWriter, r *http.Request, persisted []api.Function) {
	access, err := s.kube()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "kubernetes_unavailable", errKubernetesUnavailable.Error())
		return
	}
	list, err := access.dynamic.Resource(functionsGVR).Namespace(access.namespace).List(r.Context(), metav1.ListOptions{})
	if err != nil {
		writeError(w, http.StatusBadGateway, "kubernetes_unavailable", "reading function status failed")
		return
	}
	live := map[string]*unstructured.Unstructured{}
	for i := range list.Items {
		live[list.Items[i].GetName()] = &list.Items[i]
	}
	for i := range persisted {
		object := live[persisted[i].Name]
		if object != nil && object.GetLabels()["kionga.dev/project"] != persisted[i].ProjectID {
			object = nil
		}
		persisted[i].Status, persisted[i].Replicas, persisted[i].Message = mapFunctionStatus(object)
	}
	writeJSON(w, http.StatusOK, map[string]any{"configured": true, "runtime": "kubernetes", "triggers": functionTriggers(), "items": persisted, "total": len(persisted)})
}

func (s *Server) deleteKubernetesFunction(w http.ResponseWriter, r *http.Request, name, project string) bool {
	access, err := s.kube()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "kubernetes_unavailable", errKubernetesUnavailable.Error())
		return false
	}
	resources := access.dynamic.Resource(functionsGVR).Namespace(access.namespace)
	object, err := resources.Get(r.Context(), name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return true // the record is all that remains
	}
	if err != nil {
		writeError(w, http.StatusBadGateway, "delete_failed", "could not verify the deployed function")
		return false
	}
	if project == "" || object.GetLabels()["kionga.dev/project"] != project {
		writeNameTaken(w, errNameTaken, name)
		return false
	}
	// Delete only the revision whose ownership we verified.
	uid, version := object.GetUID(), object.GetResourceVersion()
	opts := metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid, ResourceVersion: &version}}
	err = resources.Delete(r.Context(), name, opts)
	if apierrors.IsConflict(err) {
		writeNameTaken(w, errNameTaken, name)
		return false
	}
	if err != nil && !apierrors.IsNotFound(err) {
		writeError(w, http.StatusBadGateway, "delete_failed", "could not delete the deployed function")
		return false
	}
	return true
}

// invokeKubernetesFunctionAsync accepts the call and runs it in the
// background. There is no queue on Kubernetes: a call accepted here is lost
// if this gateway replica stops before it completes. The outcome is logged
// with the call id.
func (s *Server) invokeKubernetesFunctionAsync(w http.ResponseWriter, invoker functionInvoker, name string, payload []byte) {
	id := make([]byte, 8)
	_, _ = rand.Read(id)
	callID := "call-" + hex.EncodeToString(id)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		started := time.Now()
		raw, err := invoker.Invoke(ctx, name, payload)
		if err != nil {
			log.Printf("async function call %s to %s failed after %s: %v", callID, url.PathEscape(name), time.Since(started).Round(time.Millisecond), err)
			return
		}
		log.Printf("async function call %s to %s completed in %s (%d bytes)", callID, url.PathEscape(name), time.Since(started).Round(time.Millisecond), len(raw))
	}()
	writeJSON(w, http.StatusAccepted, map[string]any{"accepted": true, "call_id": callID})
}
