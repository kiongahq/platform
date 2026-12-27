package integrations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	platformapi "github.com/kiongahq/platform/pkg/api"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"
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

// connectionsInUse leaves out the marks of removed connections. A mark keeps
// nothing of the connection but its type.
func connectionsInUse(t *testing.T, items []unstructured.Unstructured) []unstructured.Unstructured {
	t.Helper()
	return slices.DeleteFunc(slices.Clone(items), func(item unstructured.Unstructured) bool {
		notes := item.GetAnnotations()
		if notes["kionga.dev/removed"] != "true" {
			return false
		}
		spec, _, _ := unstructured.NestedMap(item.Object, "spec")
		if _, named := notes["kionga.dev/connection-name"]; named || !reflect.DeepEqual(spec, map[string]any{"type": "prefect", "secretRef": map[string]any{"name": "none"}}) {
			t.Errorf("the mark of a removed connection keeps %v, %v", notes, spec)
		}
		return true
	})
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
	inUse := connectionsInUse(t, left.Items)
	if len(inUse) != 1 || inUse[0].GetLabels()["kionga.dev/resource-id"] != "conn-2" || len(left.Items) != 2 {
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
	for _, item := range connectionsInUse(t, left.Items) {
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
	sequence := int64(0)
	send := func(tenant, id, name, action string) {
		t.Helper()
		sequence++
		resource, _ := json.Marshal(map[string]any{"name": name, "type": "prefect", "endpoint": "http://" + tenant + ":4200/api", "secret_ref": "none"})
		command, _ := json.Marshal(LifecycleCommand{ID: id, Kind: "connection", Action: action, Resource: resource, Tenant: tenant, Sequence: sequence})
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
		for _, item := range connectionsInUse(t, list.Items) {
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

// connectionCluster is a cluster for connection copies. send dispatches one
// command, and state describes the copy that the worker writes.
type connectionCluster struct {
	client     *fake.FakeDynamicClient
	resources  dynamic.ResourceInterface
	dispatcher *Dispatcher
}

var connectionCopies = schema.GroupVersionResource{Group: "kionga.dev", Version: "v1alpha1", Resource: "kiongaconnections"}

func newConnectionCluster() connectionCluster {
	gvr := connectionCopies
	client := fake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{gvr: "KiongaConnectionList"})
	return connectionCluster{client, client.Resource(gvr).Namespace("shared"), NewDispatcher(client, "shared")}
}

func connectionCommand(sequence int64, action, address string) KafkaRecord {
	return timedConnectionCommand(sequence, "", action, address)
}

func timedConnectionCommand(sequence int64, occurred, action, address string) KafkaRecord {
	resource, _ := json.Marshal(map[string]any{"name": "engine", "type": "prefect", "endpoint": address, "secret_ref": "env:ENGINE_KEY"})
	value, _ := json.Marshal(LifecycleCommand{ID: "conn-1", Kind: "connection", Action: action, Resource: resource, Tenant: "team-a", Sequence: sequence, OccurredAt: occurred})
	return KafkaRecord{Topic: "kionga.connection.commands", Value: value}
}

func (c connectionCluster) send(t *testing.T, sequence int64, action, address string) {
	t.Helper()
	if err := c.dispatcher.Dispatch(context.Background(), connectionCommand(sequence, action, address)); err != nil {
		t.Fatalf("%s %d: %v", action, sequence, err)
	}
}

func (c connectionCluster) state(t *testing.T) string {
	t.Helper()
	item, err := c.resources.Get(context.Background(), connectionObjectName("team-a", "conn-1"), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return "none"
	}
	if err != nil {
		t.Fatal(err)
	}
	if len(connectionsInUse(t, []unstructured.Unstructured{*item})) == 0 {
		return "removed"
	}
	endpoint, _, _ := unstructured.NestedString(item.Object, "spec", "endpoint")
	return endpoint
}

// seed stores an object that the worker did not write.
func (c connectionCluster) seed(t *testing.T, name string, labels map[string]any) {
	t.Helper()
	object := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "kionga.dev/v1alpha1", "kind": "KiongaConnection",
		"metadata": map[string]any{"name": name, "namespace": "shared", "labels": labels}, "spec": map[string]any{"endpoint": "http://seeded"}}}
	if _, err := c.resources.Create(context.Background(), object, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
}

// Kafka keeps no order over several partitions. Whatever order the commands
// of a connection arrive in, the cluster ends with the newest state.
func TestDispatcherIgnoresLateConnectionCommands(t *testing.T) {
	type command struct {
		sequence        int64
		action, address string
	}
	created, moved, repaired := command{11, "connection.created", "http://first"}, command{12, "connection.updated", "http://broken"}, command{15, "connection.updated", "http://repaired"}
	removed := command{20, "connection.removed", "http://repaired"}
	for name, tc := range map[string]struct {
		commands []command
		want     string
	}{
		"in order":                               {[]command{created, moved, repaired}, "http://repaired"},
		"an old update after a repair":           {[]command{created, repaired, moved}, "http://repaired"},
		"the creation last":                      {[]command{moved, repaired, created}, "http://repaired"},
		"a repeated command":                     {[]command{created, moved, moved, repaired, repaired}, "http://repaired"},
		"an update after the removal":            {[]command{created, moved, removed, repaired}, "removed"},
		"the removal first":                      {[]command{removed, created, moved, repaired}, "removed"},
		"a repeated removal":                     {[]command{created, removed, removed, created}, "removed"},
		"commands of an earlier release":         {[]command{{0, "connection.created", "http://first"}, {0, "connection.updated", "http://second"}}, "http://second"},
		"an earlier release after a newer one":   {[]command{repaired, {0, "connection.updated", "http://first"}}, "http://repaired"},
		"an earlier release's removal, then old": {[]command{{0, "connection.removed", "http://first"}, {0, "connection.updated", "http://first"}}, "removed"},
	} {
		t.Run(name, func(t *testing.T) {
			cluster := newConnectionCluster()
			for _, c := range tc.commands {
				cluster.send(t, c.sequence, c.action, c.address)
			}
			if got := cluster.state(t); got != tc.want {
				t.Fatalf("the cluster has %q, want %q", got, tc.want)
			}
		})
	}
}

// Commands that were saved before the database numbered them are ordered by the
// time of the change. A numbered one is newer than all of them.
func TestDispatcherOrdersCommandsWithoutANumberByTime(t *testing.T) {
	const early, late = "2026-12-01T09:00:00.1Z", "2026-12-01T09:00:00.12Z" // not in the order of the text
	first := timedConnectionCommand(0, early, "connection.created", "http://broken")
	second := timedConnectionCommand(0, late, "connection.updated", "http://repaired")
	numbered := timedConnectionCommand(12, early, "connection.updated", "http://numbered")
	for name, tc := range map[string]struct {
		commands []KafkaRecord
		want     string
	}{
		"in order":                    {[]KafkaRecord{first, second}, "http://repaired"},
		"in reverse":                  {[]KafkaRecord{second, first}, "http://repaired"},
		"repeated":                    {[]KafkaRecord{second, second, first}, "http://repaired"},
		"before a numbered one":       {[]KafkaRecord{first, second, numbered}, "http://numbered"},
		"after a numbered one":        {[]KafkaRecord{numbered, second}, "http://numbered"},
		"without a time":              {[]KafkaRecord{second, connectionCommand(0, "connection.updated", "http://last")}, "http://last"},
		"with a time that is no time": {[]KafkaRecord{second, timedConnectionCommand(0, "yesterday", "connection.updated", "http://last")}, "http://last"},
	} {
		t.Run(name, func(t *testing.T) {
			cluster := newConnectionCluster()
			for _, command := range tc.commands {
				if err := cluster.dispatcher.Dispatch(t.Context(), command); err != nil {
					t.Fatal(err)
				}
			}
			if got := cluster.state(t); got != tc.want {
				t.Fatalf("the cluster has %q, want %q", got, tc.want)
			}
		})
	}
}

// Earlier releases let people choose the name of a copy. Another tenant that
// names a connection like the copy of this one must not be in its way, because a
// removal that finds no place for its mark can be undone by a late command.
func TestDispatcherNameCannotBeTakenByAnotherConnection(t *testing.T) {
	cluster := newConnectionCluster()
	name := connectionObjectName("team-a", "conn-1")
	taken := dnsName(name, "conn-9")
	cluster.seed(t, taken, map[string]any{"kionga.dev/tenant": "team-b", "kionga.dev/resource-id": "conn-9"})
	cluster.send(t, 20, "connection.removed", "http://old")
	if err := cluster.resources.Delete(t.Context(), taken, metav1.DeleteOptions{}); err != nil { // team-b's own update replaces it
		t.Fatal(err)
	}
	cluster.send(t, 12, "connection.updated", "http://old")
	if got := cluster.state(t); got != "removed" {
		t.Fatalf("the cluster has %q, want removed", got)
	}
	if problems := validation.IsDNS1123Subdomain(name); len(problems) != 0 {
		t.Fatalf("a cluster refuses the name %q: %v", name, problems)
	}
}

// A command that read the copy before another one was written is judged again on
// what the cluster has then: it must not win over a newer one by being retried,
// and it must not be lost to an older one.
func TestDispatcherJudgesAConflictingConnectionCommandAgain(t *testing.T) {
	for name, tc := range map[string]struct {
		seeded  bool // the copy exists before the late command
		verb    string
		newer   int64
		action  string
		refused error
		want    string
	}{
		"update meets a repair":     {true, "update", 15, "connection.updated", apierrors.NewConflict(schema.GroupResource{}, "copy", errors.New("changed")), "http://newer"},
		"update meets a removal":    {true, "update", 20, "connection.removed", apierrors.NewConflict(schema.GroupResource{}, "copy", errors.New("changed")), "removed"},
		"creation meets a repair":   {false, "create", 15, "connection.updated", apierrors.NewAlreadyExists(schema.GroupResource{}, "copy"), "http://newer"},
		"creation meets a removal":  {false, "create", 20, "connection.removed", apierrors.NewAlreadyExists(schema.GroupResource{}, "copy"), "removed"},
		"update meets an old one":   {true, "update", 12, "connection.updated", apierrors.NewConflict(schema.GroupResource{}, "copy", errors.New("changed")), "http://late"},
		"creation meets an old one": {false, "create", 12, "connection.updated", apierrors.NewAlreadyExists(schema.GroupResource{}, "copy"), "http://late"},
	} {
		t.Run(name, func(t *testing.T) {
			// Another worker writes the newer state between the read and the
			// write of this one. The fake client is locked while it asks the
			// reactor, so that state is made in a second cluster and stored here.
			other, cluster := newConnectionCluster(), newConnectionCluster()
			if tc.seeded {
				other.send(t, 11, "connection.created", "http://first")
			}
			stored := func(version string) *unstructured.Unstructured {
				item, err := other.resources.Get(t.Context(), connectionObjectName("team-a", "conn-1"), metav1.GetOptions{})
				if err != nil {
					t.Fatal(err)
				}
				item.SetResourceVersion(version)
				return item
			}
			tracker := cluster.client.Tracker()
			if tc.seeded {
				if err := tracker.Create(connectionCopies, stored("1"), "shared"); err != nil {
					t.Fatal(err)
				}
			}
			other.send(t, tc.newer, tc.action, "http://newer")
			newer, met := stored("2"), false
			cluster.client.PrependReactor(tc.verb, "kiongaconnections", func(action clienttesting.Action) (bool, runtime.Object, error) {
				if met {
					return false, nil, nil
				}
				met = true
				if !tc.seeded {
					return true, nil, errors.Join(tracker.Create(connectionCopies, newer, "shared"), tc.refused)
				}
				// A cluster refuses the write only if it names what was read.
				written := action.(clienttesting.UpdateAction).GetObject().(*unstructured.Unstructured)
				if version := written.GetResourceVersion(); version != "1" {
					t.Errorf("the write names version %q of the copy, want 1", version)
				}
				return true, nil, errors.Join(tracker.Update(connectionCopies, newer, "shared"), tc.refused)
			})
			worker := NewLifecycleWorker(&workerConsumer{events: &[]string{}}, cluster.dispatcher)
			worker.backoff = 0
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			if err := worker.ProcessBatch(ctx, []KafkaRecord{connectionCommand(13, "connection.updated", "http://late")}); err != nil {
				t.Fatal(err)
			}
			if got := cluster.state(t); !met || got != tc.want {
				t.Fatalf("conflict met: %v, the cluster has %q, want %q", met, got, tc.want)
			}
		})
	}
}

// During an upgrade a worker of the earlier release can finish an update after a
// new worker handled the removal. It names the copy after the connection, and no
// command follows that would delete it.
func TestDispatcherRemovesWhatAnEarlierWorkerWroteLate(t *testing.T) {
	ctx, cluster := context.Background(), newConnectionCluster()
	earlier := func(name, tenant, id string) {
		t.Helper()
		object := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "kionga.dev/v1alpha1", "kind": "KiongaConnection",
			"metadata": map[string]any{"name": name, "namespace": "shared", "labels": map[string]any{"kionga.dev/tenant": tenant, "kionga.dev/resource-id": id}},
			"spec":     map[string]any{"type": "prefect", "endpoint": "http://old:4200/api", "secretRef": map[string]any{"name": "env:OLD_KEY"}}}}
		if _, err := cluster.resources.Create(ctx, object, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	names := func() []string {
		t.Helper()
		list, err := cluster.resources.List(ctx, metav1.ListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		found := []string{}
		for _, item := range list.Items {
			found = append(found, item.GetName())
		}
		slices.Sort(found)
		return found
	}
	// conn-1 is removed. conn-2 has a copy without a number, so nothing says
	// which of its copies is older. conn-3 has only the earlier copy.
	var removal, unnumbered LifecycleCommand
	for value, command := range map[*LifecycleCommand]KafkaRecord{&removal: connectionCommand(12, "connection.removed", "http://engine:4200/api"), &unnumbered: connectionCommand(0, "connection.updated", "http://engine:4200/api")} {
		if err := json.Unmarshal(command.Value, value); err != nil {
			t.Fatal(err)
		}
	}
	removal.Kind, unnumbered.ID = "connection_command", "conn-2"
	for _, command := range []LifecycleCommand{removal, unnumbered} {
		value, _ := json.Marshal(command)
		if err := cluster.dispatcher.Dispatch(ctx, KafkaRecord{Topic: "kionga.connection.commands", Value: value}); err != nil {
			t.Fatal(err)
		}
	}
	mark, second := connectionObjectName("team-a", "conn-1"), connectionObjectName("team-a", "conn-2")
	earlier("engine", "team-a", "conn-1")
	earlier("second", "team-a", "conn-2")
	earlier("third", "team-a", "conn-3")
	earlier("other-tenant", "team-b", "conn-1")
	for range 2 {
		if err := cluster.dispatcher.RemoveLateCopies(ctx); err != nil {
			t.Fatal(err)
		}
		want := []string{mark, second, "other-tenant", "second", "third"}
		slices.Sort(want)
		if got := names(); !slices.Equal(got, want) {
			t.Fatalf("copies %q, want %q", got, want)
		}
	}
	// The same after an update: the numbered copy is the newer one.
	cluster.send(t, 13, "connection.updated", "http://engine:4200/api") // late, for a removed connection
	if object, err := cluster.resources.Get(ctx, mark, metav1.GetOptions{}); err != nil || object.GetAnnotations()["kionga.dev/removed"] != "true" {
		t.Fatalf("the mark of the removal: %v, %v", object, err)
	}
	unnumbered.Sequence, unnumbered.Kind = 14, "connection_command"
	value, _ := json.Marshal(unnumbered)
	if err := cluster.dispatcher.Dispatch(ctx, KafkaRecord{Topic: "kionga.connection.commands", Value: value}); err != nil {
		t.Fatal(err)
	}
	earlier("second", "team-a", "conn-2")
	if err := cluster.dispatcher.RemoveLateCopies(ctx); err != nil {
		t.Fatal(err)
	}
	if got := names(); slices.Contains(got, "second") || !slices.Contains(got, second) {
		t.Fatalf("copies %q after a numbered update", got)
	}
}

// Two updates from before the upgrade can arrive out of order. When a worker of
// the earlier release took the newer one, only its copy shows the current
// address, and nothing says so.
func TestDispatcherKeepsACopyThatMayBeNewer(t *testing.T) {
	ctx, cluster := context.Background(), newConnectionCluster()
	labels := map[string]any{"kionga.dev/tenant": "team-a", "kionga.dev/resource-id": "conn-1"}
	left := func() string {
		t.Helper()
		list, err := cluster.resources.List(ctx, metav1.ListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		found := []string{}
		for _, item := range list.Items {
			endpoint, _, _ := unstructured.NestedString(item.Object, "spec", "endpoint")
			found = append(found, item.GetName()+" "+endpoint)
		}
		slices.Sort(found)
		return strings.Join(found, ", ")
	}
	clean := func() {
		t.Helper()
		if err := cluster.dispatcher.RemoveLateCopies(ctx); err != nil {
			t.Fatal(err)
		}
	}
	name := connectionObjectName("team-a", "conn-1")
	cluster.seed(t, "engine", labels)
	for range 2 { // Kafka may deliver it twice
		cluster.send(t, 0, "connection.updated", "http://older")
		clean()
		if got, want := left(), name+" http://older, engine http://seeded"; got != want {
			t.Fatalf("after an update without a number: %s, want %s", got, want)
		}
	}
	cluster.send(t, 12, "connection.updated", "http://newest")
	if got, want := left(), name+" http://newest"; got != want {
		t.Fatalf("after a numbered update: %s, want %s", got, want)
	}
	// A removal is the last command, so it needs no number to be the newest.
	cluster = newConnectionCluster()
	cluster.seed(t, "engine", labels)
	cluster.send(t, 0, "connection.removed", "http://older")
	if got := left(); got != name+" " {
		t.Fatalf("after a removal without a number: %s", got)
	}
	cluster.seed(t, "engine", labels)
	clean()
	if got := left(); got != name+" " {
		t.Fatalf("a late copy after a removal without a number: %s", got)
	}
}

// Nothing but its labels says whose an object is, also at the name that the
// worker calculated. Only somebody who writes to the cluster can put one there.
func TestDispatcherKeepsForeignObjectsAtACalculatedName(t *testing.T) {
	name := connectionObjectName("team-a", "conn-1")
	for title, labels := range map[string]map[string]any{
		"another tenant":     {"kionga.dev/tenant": "team-b", "kionga.dev/resource-id": "conn-1"},
		"another connection": {"kionga.dev/tenant": "team-a", "kionga.dev/resource-id": "conn-9"},
		"no tenant":          {"kionga.dev/resource-id": "conn-1"},
		"no labels":          {},
	} {
		t.Run(title, func(t *testing.T) {
			cluster := newConnectionCluster()
			cluster.seed(t, name, labels)
			cluster.seed(t, "engine", map[string]any{"kionga.dev/tenant": "team-a", "kionga.dev/resource-id": "conn-1"})
			names := func() string {
				list, err := cluster.resources.List(context.Background(), metav1.ListOptions{})
				if err != nil {
					t.Fatal(err)
				}
				found := []string{}
				for _, item := range list.Items {
					found = append(found, fmt.Sprint(item.GetName(), item.GetLabels()))
				}
				slices.Sort(found)
				return strings.Join(found, "\n")
			}
			before := names()
			cluster.send(t, 12, "connection.updated", "http://new")
			// The earlier copy stays too: nothing has replaced it.
			if got := names(); got != before || cluster.state(t) != "http://seeded" {
				t.Fatalf("after an update:\n%s\nendpoint %s, want\n%s", got, cluster.state(t), before)
			}
			cluster.send(t, 20, "connection.removed", "http://new")
			if got := names(); strings.Contains(got, "engine") || cluster.state(t) != "http://seeded" {
				t.Fatalf("after the removal:\n%s\nendpoint %s", got, cluster.state(t))
			}
		})
	}
}

// The copy of an earlier release goes only after the new one is there.
func TestDispatcherKeepsTheEarlierCopyUntilItIsReplaced(t *testing.T) {
	cluster := newConnectionCluster()
	cluster.seed(t, "engine", map[string]any{"kionga.dev/tenant": "team-a", "kionga.dev/resource-id": "conn-1"})
	failing := true
	cluster.client.PrependReactor("create", "kiongaconnections", func(clienttesting.Action) (bool, runtime.Object, error) {
		return failing, nil, errors.New("the cluster refuses")
	})
	command := connectionCommand(12, "connection.updated", "http://new")
	if err := cluster.dispatcher.Dispatch(context.Background(), command); err == nil {
		t.Fatal("a failed creation was not reported")
	}
	if _, err := cluster.resources.Get(context.Background(), "engine", metav1.GetOptions{}); err != nil {
		t.Fatalf("the earlier copy after a failed creation: %v", err)
	}
	failing = false
	if err := cluster.dispatcher.Dispatch(context.Background(), command); err != nil {
		t.Fatal(err)
	}
	if _, err := cluster.resources.Get(context.Background(), "engine", metav1.GetOptions{}); !apierrors.IsNotFound(err) || cluster.state(t) != "http://new" {
		t.Fatalf("the earlier copy after the creation: %v, new copy %s", err, cluster.state(t))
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
