package integrations

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	platformapi "github.com/kiongahq/platform/pkg/api"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic/fake"
)

func TestDispatcherCreatesAgentCRD(t *testing.T) {
	client := fake.NewSimpleDynamicClient(runtime.NewScheme())
	dispatcher := NewDispatcher(client, "team-a")
	resource, _ := json.Marshal(map[string]any{
		"name": "support", "version": "1", "image": "support:1", "graph_module": "agents.support:graph",
		"replicas": 2, "autoscaling": map[string]any{"min_replicas": 2, "max_replicas": 5},
		"resources":   map[string]any{"cpu": "1", "memory": "2Gi", "gpu": 1, "gpu_type": "nvidia.com/gpu"},
		"llm_backend": "self-hosted", "tools": []string{"lookup"}, "canary_weight": 10,
	})
	command, _ := json.Marshal(LifecycleCommand{ID: "agt-1", Kind: "agent", Action: "agent.deployed", Resource: resource, Tenant: "team-a"})
	if err := dispatcher.Dispatch(context.Background(), KafkaRecord{Topic: "kionga.agent.commands", Value: command}); err != nil {
		t.Fatal(err)
	}
	agent, err := client.Resource(schema.GroupVersionResource{Group: "kionga.dev", Version: "v1alpha1", Resource: "kiongaagents"}).Namespace("team-a").Get(context.Background(), platformapi.AgentDNSName("agt-1"), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	maximum, _, _ := unstructured.NestedInt64(agent.Object, "spec", "replicas", "max")
	gpu, _, _ := unstructured.NestedInt64(agent.Object, "spec", "resources", "requests", "nvidia.com/gpu")
	if maximum != 5 || gpu != 1 {
		t.Fatalf("agent autoscaling/resources were not dispatched: %#v", agent.Object["spec"])
	}
}

func TestDispatcherKeepsSameNamedAgentsIndependent(t *testing.T) {
	client := fake.NewSimpleDynamicClient(runtime.NewScheme())
	dispatcher := NewDispatcher(client, "team-a")
	resource, _ := json.Marshal(map[string]any{
		"name": "support", "version": "1", "image": "support:1", "graph_module": "agents.support:graph",
		"autoscaling": map[string]any{"min_replicas": 1, "max_replicas": 1},
	})
	for _, id := range []string{"agt-project-a", "agt-project-b"} {
		command, _ := json.Marshal(LifecycleCommand{ID: id, Kind: "agent", Action: "agent.deployed", Resource: resource, Tenant: "team-a"})
		if err := dispatcher.Dispatch(context.Background(), KafkaRecord{Topic: "kionga.agent.commands", Value: command}); err != nil {
			t.Fatal(err)
		}
	}
	resourceClient := client.Resource(schema.GroupVersionResource{Group: "kionga.dev", Version: "v1alpha1", Resource: "kiongaagents"}).Namespace("team-a")
	first, err := resourceClient.Get(context.Background(), platformapi.AgentDNSName("agt-project-a"), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	second, err := resourceClient.Get(context.Background(), platformapi.AgentDNSName("agt-project-b"), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if first.GetName() == second.GetName() {
		t.Fatalf("same-named control-plane agents collided: %s", first.GetName())
	}
}

func TestDispatcherRejectsGPUTypeCollidingWithNativeResource(t *testing.T) {
	client := fake.NewSimpleDynamicClient(runtime.NewScheme())
	dispatcher := NewDispatcher(client, "team-a")
	resource, _ := json.Marshal(map[string]any{
		"name": "malicious", "version": "1", "image": "agent:1", "graph_module": "agents.bad:graph",
		"autoscaling": map[string]any{"min_replicas": 1, "max_replicas": 1},
		"resources":   map[string]any{"cpu": "500m", "memory": "1Gi", "gpu": 8, "gpu_type": "cpu"},
	})
	command, _ := json.Marshal(LifecycleCommand{ID: "agt-malicious", Kind: "agent", Action: "agent.deployed", Resource: resource, Tenant: "team-a"})
	err := dispatcher.Dispatch(context.Background(), KafkaRecord{Topic: "kionga.agent.commands", Value: command})
	if err == nil || !strings.Contains(err.Error(), "collides with a native Kubernetes resource") {
		t.Fatalf("malformed GPU resource event was not rejected: %v", err)
	}
	resourceClient := client.Resource(schema.GroupVersionResource{Group: "kionga.dev", Version: "v1alpha1", Resource: "kiongaagents"}).Namespace("team-a")
	if _, getErr := resourceClient.Get(context.Background(), platformapi.AgentDNSName("agt-malicious"), metav1.GetOptions{}); getErr == nil {
		t.Fatal("dispatcher must not create a CR from a malformed GPU resource event")
	}
}

func TestDispatcherUpsertsAndDeletesWorkspaceCRD(t *testing.T) {
	client := fake.NewSimpleDynamicClient(runtime.NewScheme())
	dispatcher := NewDispatcher(client, "kionga-workspaces")
	resource, _ := json.Marshal(map[string]any{
		"subject": "oidc|user@example.com", "services": []string{"workbench", "ide"}, "disabled": false,
		"compute": map[string]any{"vcpus": 4, "memory_gb": 8, "gpus": 0, "gpu_type": "", "max_vms": 2},
		"storage": map[string]any{"size_gb": 100},
	})
	command, _ := json.Marshal(LifecycleCommand{ID: "oidc|user@example.com", Kind: "user_access", Action: "access.upserted", Resource: resource, Tenant: "team-a"})
	record := KafkaRecord{Topic: "kionga.workspace.commands", Value: command}
	if err := dispatcher.Dispatch(context.Background(), record); err != nil {
		t.Fatal(err)
	}
	if err := dispatcher.Dispatch(context.Background(), record); err != nil {
		t.Fatalf("workspace upsert must be idempotent: %v", err)
	}
	gvr := schema.GroupVersionResource{Group: "kionga.dev", Version: "v1alpha1", Resource: "kiongaworkspaces"}
	workspace, err := client.Resource(gvr).Namespace("kionga-workspaces").Get(context.Background(), "workspace-oidc-user-example-com", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	memory, _, _ := unstructured.NestedInt64(workspace.Object, "spec", "compute", "memoryGB")
	if memory != 8 {
		t.Fatalf("unexpected workspace compute: %#v", workspace.Object["spec"])
	}
	deleted, _ := json.Marshal(LifecycleCommand{ID: "oidc|user@example.com", Kind: "user_access", Action: "access.deleted", Resource: json.RawMessage(`{"subject":"oidc|user@example.com"}`), Tenant: "team-a"})
	if err := dispatcher.Dispatch(context.Background(), KafkaRecord{Topic: "kionga.workspace.commands", Value: deleted}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Resource(gvr).Namespace("kionga-workspaces").Get(context.Background(), "workspace-oidc-user-example-com", metav1.GetOptions{}); err == nil {
		t.Fatal("workspace should be deleted when access is revoked")
	}
}

func TestDispatcherRemovesTheCopiesOfARemovedConnection(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "kionga.dev", Version: "v1alpha1", Resource: "kiongaconnections"}
	client := fake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{gvr: "KiongaConnectionList"})
	dispatcher := NewDispatcher(client, "team-a")
	send := func(id, name, action string) {
		t.Helper()
		resource, _ := json.Marshal(map[string]any{"name": name, "type": "prefect", "endpoint": "http://prefect:4200/api", "secret_ref": "none"})
		command, _ := json.Marshal(LifecycleCommand{ID: id, Kind: "connection", Action: action, Resource: resource, Tenant: "team-a"})
		if err := dispatcher.Dispatch(context.Background(), KafkaRecord{Topic: "kionga.connection.commands", Value: command}); err != nil {
			t.Fatalf("%s %s: %v", action, name, err)
		}
	}
	send("conn-1", "first", "connection.created")
	send("conn-1", "renamed", "connection.updated")
	send("conn-1", "shared", "connection.updated")
	// Another connection took the last name before the removal arrived.
	send("conn-2", "shared", "connection.created")
	send("conn-1", "shared", "connection.removed")
	send("conn-1", "shared", "connection.removed")
	left, err := client.Resource(gvr).Namespace("team-a").List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(left.Items) != 1 || left.Items[0].GetLabels()["kionga.dev/resource-id"] != "conn-2" {
		t.Fatalf("cluster copies after the removal: %+v", left.Items)
	}
}

// Connection IDs are unique in one tenant only. A removal in a namespace that
// tenants share deletes the copies of its own tenant and leaves the others,
// also one that does not say whose it is.
func TestDispatcherRemovalStaysInItsTenant(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "kionga.dev", Version: "v1alpha1", Resource: "kiongaconnections"}
	client := fake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{gvr: "KiongaConnectionList"})
	dispatcher, resources := NewDispatcher(client, "shared"), client.Resource(gvr).Namespace("shared")
	ctx := context.Background()
	send := func(tenant, name, action string) {
		t.Helper()
		resource, _ := json.Marshal(map[string]any{"name": name, "type": "prefect", "endpoint": "http://prefect:4200/api", "secret_ref": "none"})
		command, _ := json.Marshal(LifecycleCommand{ID: "conn-1", Kind: "connection", Action: action, Resource: resource, Tenant: tenant})
		if err := dispatcher.Dispatch(ctx, KafkaRecord{Topic: "kionga.connection.commands", Value: command}); err != nil {
			t.Fatalf("%s %s: %v", action, name, err)
		}
	}
	send("team-a", "a-first", "connection.created")
	send("team-a", "a-renamed", "connection.updated")
	send("team-b", "b-only", "connection.created")
	unlabelled := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "kionga.dev/v1alpha1", "kind": "KiongaConnection",
		"metadata": map[string]any{"name": "unlabelled", "namespace": "shared", "labels": map[string]any{"kionga.dev/resource-id": "conn-1"}}}}
	if _, err := resources.Create(ctx, unlabelled, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	send("team-a", "a-renamed", "connection.updated")
	send("team-a", "a-renamed", "connection.removed")
	left, err := resources.List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	kept := []string{}
	for _, item := range left.Items {
		kept = append(kept, item.GetLabels()["kionga.dev/tenant"]+"/"+item.GetAnnotations()["kionga.dev/connection-name"])
	}
	slices.Sort(kept)
	if !slices.Equal(kept, []string{"/", "team-b/b-only"}) {
		t.Fatalf("copies after the removal in team-a: %v", kept)
	}
}

// Tenants that share a namespace can give their connections the same name, and
// their IDs can be equal too. Neither may replace or delete the other's copy.
func TestDispatcherKeepsSameNamedConnectionsOfTwoTenants(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "kionga.dev", Version: "v1alpha1", Resource: "kiongaconnections"}
	client := fake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{gvr: "KiongaConnectionList"})
	dispatcher, resources := NewDispatcher(client, "shared"), client.Resource(gvr).Namespace("shared")
	ctx := context.Background()
	send := func(tenant, id, name, action string) {
		t.Helper()
		resource, _ := json.Marshal(map[string]any{"name": name, "type": "prefect", "endpoint": "http://" + tenant + ":4200/api", "secret_ref": "none"})
		command, _ := json.Marshal(LifecycleCommand{ID: id, Kind: "connection", Action: action, Resource: resource, Tenant: tenant})
		if err := dispatcher.Dispatch(ctx, KafkaRecord{Topic: "kionga.connection.commands", Value: command}); err != nil {
			t.Fatalf("%s %s: %v", tenant, action, err)
		}
	}
	// copies lists "tenant id name endpoint" of every object.
	copies := func() []string {
		t.Helper()
		list, err := resources.List(ctx, metav1.ListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		found := []string{}
		for _, item := range list.Items {
			endpoint, _, _ := unstructured.NestedString(item.Object, "spec", "endpoint")
			found = append(found, strings.Join([]string{item.GetLabels()["kionga.dev/tenant"], item.GetLabels()["kionga.dev/resource-id"], item.GetAnnotations()["kionga.dev/connection-name"], endpoint}, " "))
		}
		slices.Sort(found)
		return found
	}
	// Earlier releases named a copy after its connection.
	for name, tenant := range map[string]string{"prefect": "team-a", "other": "team-b"} {
		old := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "kionga.dev/v1alpha1", "kind": "KiongaConnection",
			"metadata": map[string]any{"name": name, "namespace": "shared", "labels": map[string]any{"kionga.dev/tenant": tenant, "kionga.dev/resource-id": "conn-1"}}, "spec": map[string]any{"endpoint": "http://old"}}}
		if _, err := resources.Create(ctx, old, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	send("team-a", "conn-1", "prefect", "connection.updated")
	if got, want := copies(), []string{"team-a conn-1 prefect http://team-a:4200/api", "team-b conn-1  http://old"}; !slices.Equal(got, want) {
		t.Fatalf("after an update in team-a: %q, want %q", got, want)
	}
	send("team-b", "conn-1", "prefect", "connection.updated")
	send("team-b", "conn-2", "prefect", "connection.created")
	send("team-a", "conn-1", "renamed", "connection.updated")
	if got, want := copies(), []string{"team-a conn-1 renamed http://team-a:4200/api", "team-b conn-1 prefect http://team-b:4200/api", "team-b conn-2 prefect http://team-b:4200/api"}; !slices.Equal(got, want) {
		t.Fatalf("after all updates: %q, want %q", got, want)
	}
	send("team-b", "conn-1", "prefect", "connection.removed")
	if got, want := copies(), []string{"team-a conn-1 renamed http://team-a:4200/api", "team-b conn-2 prefect http://team-b:4200/api"}; !slices.Equal(got, want) {
		t.Fatalf("after the removal in team-b: %q, want %q", got, want)
	}
}

func TestDispatcherPassesAgentScaling(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "kionga.dev", Version: "v1alpha1", Resource: "kiongaagents"}
	for _, tc := range []struct {
		name    string
		scaling any
		metric  string
		target  int64
	}{
		{"absent defaults to requests", nil, "requests", 100},
		{"cpu", map[string]any{"metric": "cpu", "target": 65}, "cpu", 65},
		{"requests", map[string]any{"metric": "requests", "target": 20}, "requests", 20},
		{"unknown metric falls back", map[string]any{"metric": "memory", "target": 5}, "requests", 5},
		{"cpu target out of range", map[string]any{"metric": "cpu", "target": 400}, "cpu", 80},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := fake.NewSimpleDynamicClient(runtime.NewScheme())
			record := map[string]any{"name": "support", "version": "1", "image": "support:1", "graph_module": "agents.support:graph", "autoscaling": map[string]any{"min_replicas": 1, "max_replicas": 2}}
			if tc.scaling != nil {
				record["scaling"] = tc.scaling
			}
			resource, _ := json.Marshal(record)
			command, _ := json.Marshal(LifecycleCommand{ID: "agt-1", Kind: "agent", Action: "agent.deployed", Resource: resource, Tenant: "t"})
			if err := NewDispatcher(client, "ns").Dispatch(context.Background(), KafkaRecord{Value: command}); err != nil {
				t.Fatal(err)
			}
			agent, err := client.Resource(gvr).Namespace("ns").Get(context.Background(), platformapi.AgentDNSName("agt-1"), metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			metric, _, _ := unstructured.NestedString(agent.Object, "spec", "scaling", "metric")
			target, _, _ := unstructured.NestedInt64(agent.Object, "spec", "scaling", "target")
			if metric != tc.metric || target != tc.target {
				t.Fatalf("scaling = %s/%d", metric, target)
			}
		})
	}
}

// Pipeline runs execute as Jobs driven by the gateway, and agent sessions and
// traces are records. Their events share command topics with real resources;
// the dispatcher must acknowledge them without creating anything, or the
// worker stops on the first one.
func TestDispatcherAcknowledgesNonResourceCommands(t *testing.T) {
	client := fake.NewSimpleDynamicClient(runtime.NewScheme())
	dispatcher := NewDispatcher(client, "team-a")
	for _, command := range []LifecycleCommand{
		{ID: "run-1", Kind: "pipeline_run", Action: "pipeline.submitted", Resource: json.RawMessage(`{"name":"train","project_id":"prj-1"}`), Tenant: "team-a"},
		{ID: "trc-1", Kind: "agent_trace", Action: "agent.trace_recorded", Resource: json.RawMessage(`{"id":"trc-1"}`), Tenant: "team-a"},
		{ID: "ses-1", Kind: "agent_session", Action: "agent.session_updated", Resource: json.RawMessage(`{"id":"ses-1"}`), Tenant: "team-a"},
	} {
		raw, _ := json.Marshal(command)
		if err := dispatcher.Dispatch(context.Background(), KafkaRecord{Topic: "kionga.pipeline.commands", Value: raw}); err != nil {
			t.Fatalf("%s: %v", command.Kind, err)
		}
	}
	if actions := client.Actions(); len(actions) != 0 {
		t.Fatalf("non-resource commands must not touch the cluster: %v", actions)
	}
}

func TestWorkspaceBatchDrainsLegacyAccessRequests(t *testing.T) {
	client := fake.NewSimpleDynamicClient(runtime.NewScheme())
	dispatcher := NewDispatcher(client, "team-a")
	events := []string{}
	consumer := &workerConsumer{events: &events}
	worker := NewLifecycleWorker(consumer, dispatcher)
	worker.attempts = 1
	var records []KafkaRecord
	for i, action := range []string{"access.requested", "access.request_approved", "access.request_rejected"} {
		value, err := json.Marshal(LifecycleCommand{ID: "request-1", Kind: "access_request", Action: action, Resource: json.RawMessage(`{"subject":"test-user"}`)})
		if err != nil {
			t.Fatal(err)
		}
		records = append(records, KafkaRecord{Topic: "kionga.workspace.commands", Offset: int64(i), Value: value})
	}
	if err := worker.ProcessBatch(context.Background(), records); err != nil {
		t.Fatal(err)
	}
	if consumer.commitCalls != 1 || len(client.Actions()) != 0 {
		t.Fatalf("commits=%d, cluster actions=%v", consumer.commitCalls, client.Actions())
	}
	for _, bad := range []KafkaRecord{
		{Topic: "kionga.agent.commands", Value: records[0].Value},
		{Topic: records[0].Topic, Value: []byte(`{"kind":"access_request","action":"access.upserted","resource":{}}`)},
		{Topic: records[0].Topic, Value: []byte(`{"kind":"unknown","resource":{}}`)},
	} {
		if err := worker.ProcessBatch(context.Background(), []KafkaRecord{bad}); err == nil || consumer.commitCalls != 1 {
			t.Fatal("unexpected command was not rejected before commit")
		}
	}
}
