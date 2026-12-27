package integrations

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log"
	"regexp"
	"strconv"
	"strings"
	"time"

	platformapi "github.com/kiongahq/platform/pkg/api"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
)

type LifecycleCommand struct {
	ID       string          `json:"id"`
	Kind     string          `json:"kind"`
	Action   string          `json:"action"`
	Resource json.RawMessage `json:"resource"`
	Tenant   string          `json:"tenant"`
	// Sequence orders the commands of one connection. The database numbers them
	// when they are saved (migration 009). One that was saved before that has no
	// number and is older than every numbered one. OccurredAt orders those.
	Sequence   int64  `json:"sequence"`
	OccurredAt string `json:"occurred_at"`
}

type Dispatcher struct {
	client    dynamic.Interface
	namespace string
}

func NewDispatcher(client dynamic.Interface, namespace string) *Dispatcher {
	return &Dispatcher{client: client, namespace: namespace}
}

func (d *Dispatcher) Dispatch(ctx context.Context, record KafkaRecord) error {
	var command LifecycleCommand
	if err := json.Unmarshal(record.Value, &command); err != nil {
		return err
	}
	var resource map[string]any
	if err := json.Unmarshal(command.Resource, &resource); err != nil {
		return err
	}
	name, _ := resource["name"].(string)
	if name == "" {
		name = command.ID
	}
	var plural, kind string
	var spec map[string]any
	switch command.Kind {
	case "access_request":
		// Older gateways published sign-up and review records on the workspace
		// topic. Drain those offsets on upgrade without provisioning access.
		if record.Topic == "kionga.workspace.commands" {
			switch command.Action {
			case "access.requested", "access.request_approved", "access.request_rejected":
				return nil
			}
		}
		return fmt.Errorf("unexpected access request action %q on %q", command.Action, record.Topic)
	case "pipeline_run", "agent_session", "agent_trace":
		// Not cluster resources. On Kubernetes the gateway runs pipeline nodes
		// as Jobs itself (internal/k8sexec); sessions and traces are records.
		// They share command topics with resources, so acknowledge them here
		// instead of failing the batch and stopping the worker.
		return nil
	case "model":
		if command.Action != "model.promoted" {
			return nil
		}
		plural, kind = "kiongamodelpromotions", "KiongaModelPromotion"
		spec = map[string]any{"modelName": resource["name"], "version": resource["version"], "targetStage": resource["stage"]}
	case "agent":
		plural, kind = "kiongaagents", "KiongaAgent"
		name = platformapi.AgentDNSName(command.ID)
		autoscaling, _ := resource["autoscaling"].(map[string]any)
		minimum, maximum := integer(autoscaling["min_replicas"]), integer(autoscaling["max_replicas"])
		if minimum < 1 {
			minimum = integer(resource["replicas"])
		}
		if maximum < minimum {
			maximum = minimum
		}
		spec = map[string]any{
			"version": resource["version"], "image": resource["image"], "graphModule": resource["graph_module"],
			"replicas": map[string]any{"min": minimum, "max": maximum},
			"scaling":  agentScaling(resource["scaling"]),
			"llm":      map[string]any{"backend": resource["llm_backend"]}, "tools": toolRefs(resource["tools"]),
			"trafficPolicy": map[string]any{"canaryWeight": resource["canary_weight"]},
		}
		if flow, ok := resource["flow_json"].(string); ok && flow != "" {
			spec["flowJSON"] = flow
			spec["projectID"] = resource["project_id"]
			spec["ownerSubject"] = resource["owner_subject"]
		}
		resources, err := agentResourceRequirements(resource["resources"])
		if err != nil {
			return fmt.Errorf("invalid agent resources: %w", err)
		}
		if resources != nil {
			spec["resources"] = resources
		}
	case "tool":
		plural, kind = "kiongatools", "KiongaTool"
		spec = map[string]any{"version": resource["version"], "description": resource["description"], "tags": resource["tags"], "inputSchema": resource["input_schema"]}
	case "connection", "connection_command":
		// The database gives a numbered command the second kind (migration 009),
		// which workers of earlier releases refuse.
		return d.dispatchConnection(ctx, command, resource)
	case "user_access":
		plural, kind = "kiongaworkspaces", "KiongaWorkspace"
		name = "workspace-" + command.ID
		compute, _ := resource["compute"].(map[string]any)
		storage, _ := resource["storage"].(map[string]any)
		spec = map[string]any{
			"subject": resource["subject"], "services": resource["services"], "disabled": resource["disabled"],
			"compute":   map[string]any{"vcpus": integer(compute["vcpus"]), "memoryGB": integer(compute["memory_gb"]), "gpus": integer(compute["gpus"]), "gpuType": compute["gpu_type"], "maxVMs": integer(compute["max_vms"])},
			"storageGB": integer(storage["size_gb"]),
		}
	default:
		return fmt.Errorf("unsupported lifecycle kind %q", command.Kind)
	}
	object := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "kionga.dev/v1alpha1", "kind": kind,
		"metadata": map[string]any{"name": dnsName(name, command.ID), "namespace": d.namespace, "labels": map[string]any{"kionga.dev/tenant": command.Tenant, "kionga.dev/resource-id": command.ID}},
		"spec":     spec,
	}}
	gvr := schema.GroupVersionResource{Group: "kionga.dev", Version: "v1alpha1", Resource: plural}
	resources := d.client.Resource(gvr).Namespace(d.namespace)
	if command.Kind == "user_access" && command.Action == "access.deleted" {
		err := resources.Delete(ctx, object.GetName(), metav1.DeleteOptions{})
		if apierrors.IsNotFound(err) {
			return nil
		}
		return err
	}
	existing, err := resources.Get(ctx, object.GetName(), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = resources.Create(ctx, object, metav1.CreateOptions{})
	} else if err == nil {
		object.SetResourceVersion(existing.GetResourceVersion())
		_, err = resources.Update(ctx, object, metav1.UpdateOptions{})
	}
	return err
}

const (
	tenantLabel         = "kionga.dev/tenant"
	resourceIDLabel     = "kionga.dev/resource-id"
	connectionNameNote  = "kionga.dev/connection-name"
	commandSequenceNote = "kionga.dev/command-sequence"
	commandTimeNote     = "kionga.dev/command-time"
	removedNote         = "kionga.dev/removed"
)

// dispatchConnection writes the cluster copy of a connection.
//
// Kafka can deliver a command late, twice or after a newer one: the topic has
// several partitions, and a worker that lost its partition may still be
// writing. So the copy keeps the sequence of the command it shows, and an older
// update changes nothing. A removal is the last command of a connection, since
// IDs are never used again, so it always counts. It leaves an empty copy that is
// marked as removed, and nothing replaces that. Without it, a late command would
// find no copy and bring the connection back.
//
// Every write names the resource version that the decision was made on. If the
// copy changes in between, the write fails and the worker decides again.
func (d *Dispatcher) dispatchConnection(ctx context.Context, command LifecycleCommand, resource map[string]any) error {
	resources := d.client.Resource(schema.GroupVersionResource{Group: "kionga.dev", Version: "v1alpha1", Resource: "kiongaconnections"}).Namespace(d.namespace)
	name, removal := connectionObjectName(command.Tenant, command.ID), command.Action == "connection.removed"
	existing, err := resources.Get(ctx, name, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	found, removed := err == nil, false
	if found {
		if existing.GetLabels()[tenantLabel] != command.Tenant || existing.GetLabels()[resourceIDLabel] != command.ID {
			// Retrying cannot help, and an error would stop the worker for
			// every tenant.
			log.Printf("the object %q belongs to another connection and was kept, so %s of connection %s was not copied to the cluster: rename or delete the object, then save the connection again", name, command.Action, command.ID)
			if removal {
				return deleteConnectionCopies(ctx, resources, command, "")
			}
			return nil
		}
		removed = existing.GetAnnotations()[removedNote] == "true"
		if !removal && (removed || olderCommand(command, existing.GetAnnotations())) {
			log.Printf("ignored a late %s of connection %s: the cluster has a newer state", command.Action, command.ID)
			return nil
		}
	}
	if !removed {
		object := connectionObject(name, d.namespace, command, resource, removal)
		if found {
			object.SetResourceVersion(existing.GetResourceVersion())
			_, err = resources.Update(ctx, object, metav1.UpdateOptions{})
		} else {
			_, err = resources.Create(ctx, object, metav1.CreateOptions{})
		}
		if err != nil {
			return err
		}
	}
	if command.Sequence == 0 && !removal {
		// Nothing says whether another copy is older. A worker of an earlier
		// release may have written it from a newer command, and that command
		// does not come again. The next numbered change deletes the others.
		return nil
	}
	return deleteConnectionCopies(ctx, resources, command, name)
}

// olderCommand reports whether the copy with these notes shows a newer command.
func olderCommand(command LifecycleCommand, notes map[string]string) bool {
	current, _ := strconv.ParseInt(notes[commandSequenceNote], 10, 64)
	if command.Sequence != 0 || current != 0 {
		return command.Sequence < current
	}
	occurred, err := time.Parse(time.RFC3339Nano, command.OccurredAt)
	shown, noteErr := time.Parse(time.RFC3339Nano, notes[commandTimeNote])
	return err == nil && noteErr == nil && occurred.Before(shown)
}

// connectionObject is the cluster copy that a command asks for. The copy of a
// removed connection keeps no address, credential reference or display name.
func connectionObject(name, namespace string, command LifecycleCommand, resource map[string]any, removal bool) *unstructured.Unstructured {
	object := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "kionga.dev/v1alpha1", "kind": "KiongaConnection",
		"spec": map[string]any{"type": resource["type"], "endpoint": resource["endpoint"], "secretRef": map[string]any{"name": resource["secret_ref"]}},
	}}
	notes := map[string]string{commandSequenceNote: strconv.FormatInt(command.Sequence, 10)}
	if command.Sequence == 0 {
		notes[commandTimeNote] = command.OccurredAt
	}
	if removal {
		notes[removedNote] = "true"
		object.Object["spec"] = map[string]any{"type": resource["type"], "secretRef": map[string]any{"name": "none"}}
	} else {
		notes[connectionNameNote] = fmt.Sprint(resource["name"])
	}
	object.SetName(name)
	object.SetNamespace(namespace)
	object.SetLabels(map[string]string{tenantLabel: command.Tenant, resourceIDLabel: command.ID})
	object.SetAnnotations(notes)
	return object
}

// connectionObjectName names the cluster copy of a connection. Tenants can share
// a namespace and give their connections the same name, and IDs are unique in
// one tenant only. So the name comes from both the tenant and the ID, and it
// stays when the connection is renamed. Earlier releases named the copy after
// the connection, with letters, digits and hyphens only (dnsName). The dot keeps
// these names apart, so nobody can take one by naming a connection like it.
func connectionObjectName(tenant, id string) string {
	return fmt.Sprintf("connection.%x", sha256.Sum256([]byte(tenant+"\x00"+id)))[:len("connection.")+32]
}

// RemoveLateCopies deletes what a worker of an earlier release wrote after this
// one handled a newer command. Such a worker names a copy after the connection
// and reads commands without a number only, which are older than every numbered
// one. So a copy with another name is older than the numbered copy of the same
// connection. It is older than the mark of a removal too, with a number or
// without: a removal is the last command, so nothing else would delete it.
func (d *Dispatcher) RemoveLateCopies(ctx context.Context) error {
	resources := d.client.Resource(schema.GroupVersionResource{Group: "kionga.dev", Version: "v1alpha1", Resource: "kiongaconnections"}).Namespace(d.namespace)
	copies, err := resources.List(ctx, metav1.ListOptions{LabelSelector: tenantLabel + "," + resourceIDLabel})
	if err != nil {
		return err
	}
	calculated := func(item unstructured.Unstructured) string {
		return connectionObjectName(item.GetLabels()[tenantLabel], item.GetLabels()[resourceIDLabel])
	}
	newest := map[string]bool{}
	for _, item := range copies.Items {
		sequence, _ := strconv.ParseInt(item.GetAnnotations()[commandSequenceNote], 10, 64)
		last := sequence > 0 || item.GetAnnotations()[removedNote] == "true"
		if last && item.GetName() == calculated(item) {
			newest[item.GetName()] = true
		}
	}
	for _, item := range copies.Items {
		if item.GetName() == calculated(item) || !newest[calculated(item)] {
			continue
		}
		log.Printf("deleting the copy %q of connection %s: a worker of an earlier release wrote it after a newer change", item.GetName(), item.GetLabels()[resourceIDLabel])
		if err := deleteCopy(ctx, resources, item); err != nil {
			return err
		}
	}
	return nil
}

// deleteCopy deletes a copy as it was read. One that has changed since is an error.
func deleteCopy(ctx context.Context, resources dynamic.ResourceInterface, item unstructured.Unstructured) error {
	uid, version := item.GetUID(), item.GetResourceVersion()
	err := resources.Delete(ctx, item.GetName(), metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid, ResourceVersion: &version}})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// deleteConnectionCopies deletes the copies of the command's connection, except
// the one named keep. Earlier releases named a copy after the connection, so a
// renamed connection has several, and another connection may use such a name by
// now. The labels tell which copies are this connection's. Every copy has both
// labels from the start, so one without a tenant label was changed by hand.
// Nothing says whose it is: it is left alone and logged.
func deleteConnectionCopies(ctx context.Context, resources dynamic.ResourceInterface, command LifecycleCommand, keep string) error {
	copies, err := resources.List(ctx, metav1.ListOptions{LabelSelector: labels.Set{resourceIDLabel: command.ID}.String()})
	if err != nil {
		return err
	}
	for _, item := range copies.Items {
		tenant, labelled := item.GetLabels()[tenantLabel]
		if !labelled {
			log.Printf("the copy %q of connection %s has no tenant label and was kept: delete it by hand if it is not in use", item.GetName(), command.ID)
		}
		if !labelled || tenant != command.Tenant || item.GetName() == keep {
			continue
		}
		if err := deleteCopy(ctx, resources, item); err != nil {
			return err
		}
	}
	return nil
}

func toolRefs(value any) []any {
	values, _ := value.([]any)
	result := make([]any, 0, len(values))
	for _, item := range values {
		result = append(result, map[string]any{"name": item, "version": "latest"})
	}
	return result
}

func agentResourceRequirements(value any) (map[string]any, error) {
	resources, _ := value.(map[string]any)
	quantities := map[string]any{}
	if cpu, _ := resources["cpu"].(string); cpu != "" {
		quantities["cpu"] = cpu
	}
	if memory, _ := resources["memory"].(string); memory != "" {
		quantities["memory"] = memory
	}
	if gpu := integer(resources["gpu"]); gpu > 0 {
		gpuType, _ := resources["gpu_type"].(string)
		gpuType = strings.TrimSpace(gpuType)
		if gpuType == "" {
			gpuType = "nvidia.com/gpu"
		}
		// Lifecycle events are an external trust boundary. Even if an event
		// bypassed API/store normalization, a forged GPU key must never replace
		// native CPU or memory quantities in the Kubernetes resource map.
		switch gpuType {
		case "cpu", "memory", "ephemeral-storage", "storage":
			return nil, fmt.Errorf("gpu_type %q collides with a native Kubernetes resource", gpuType)
		}
		quantities[gpuType] = gpu
	}
	if len(quantities) == 0 {
		return nil, nil
	}
	requests, limits := map[string]any{}, map[string]any{}
	for name, quantity := range quantities {
		requests[name], limits[name] = quantity, quantity
	}
	return map[string]any{"requests": requests, "limits": limits}, nil
}

func integer(value any) int64 {
	switch number := value.(type) {
	case float64:
		return int64(number)
	case int64:
		return number
	case int:
		return int64(number)
	default:
		return 0
	}
}

func dnsName(name, fallback string) string {
	if name == "" {
		name = fallback
	}
	raw := strings.ToLower(name)
	value := strings.Trim(regexp.MustCompile(`[^a-z0-9]+`).ReplaceAllString(raw, "-"), "-")
	if value == "" {
		value = "resource"
	}
	if len(value) <= 63 {
		return value
	}
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(raw)))[:8]
	return strings.Trim(value[:54], "-") + "-" + digest
}

// agentScaling maps the agent record's scaling to spec.scaling. Records
// written before scaling existed, or with an unknown metric, get the
// default: requests at the KEDA HTTP add-on's default target.
func agentScaling(value any) map[string]any {
	scaling, _ := value.(map[string]any)
	metric, _ := scaling["metric"].(string)
	target := integer(scaling["target"])
	switch metric {
	case "cpu":
		if target < 1 || target > 100 {
			target = platformapi.DefaultCPUTarget
		}
	default:
		metric = "requests"
		if target < 1 || target > 10000 {
			target = platformapi.DefaultRequestsTarget
		}
	}
	return map[string]any{"metric": metric, "target": target}
}
