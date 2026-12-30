package httpapi

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/kiongahq/platform/internal/agentteam"
	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/policy"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

const (
	beforeLoss = "visible-before-loss"
	afterLoss  = "restricted-after-loss"
)

// openStream is one live response and a way to add another item to it.
type openStream struct {
	handler http.Handler
	path    string
	project string
	emit    func(text string)
}

func streamKinds(t *testing.T, data *store.Store) map[string]func() openStream {
	t.Helper()
	project := func(name string) string {
		created, err := data.CreateProject(api.CreateProjectRequest{Name: name}, "admin")
		if err != nil {
			t.Fatal(err)
		}
		return created.ID
	}
	put := func(kind, id string, value any) {
		if _, err := store.UpdateDoc(data, kind, id, func(json.RawMessage, bool) (json.RawMessage, error) {
			return json.Marshal(value)
		}, "fixture", "fixture"); err != nil {
			t.Fatal(err)
		}
	}
	return map[string]func() openStream{
		"team run": func() openStream {
			id, p := "atr-"+strings.Repeat("a", 24), project("Team stream")
			put(teamRunKind, id, agentteam.Run{ID: id, ProjectID: p, Status: agentteam.RunRunning})
			return openStream{New(data, nil), "/api/v1/team-runs/" + id + "/events/stream", p, func(text string) {
				appendTeamEvent(data, teamEvent{RunID: id, Type: "worker.message", TS: time.Now(), MessagePreview: text})
			}}
		},
		"designer run": func() openStream {
			id, p := "agr-"+strings.Repeat("b", 24), project("Design stream")
			put(agentDesignKind, "agd-stream", agentDesign{ID: "agd-stream", ProjectID: p, OwnerSubject: "admin"})
			run := designRun{ID: id, DesignID: "agd-stream", ProjectID: p, Status: "running", CreatedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour)}
			return openStream{New(data, nil), "/api/v1/agent-designs/agd-stream/runs/" + id + "/events", p, func(text string) {
				raw, _ := json.Marshal(map[string]any{"seq": len(run.Events) + 1, "type": "message", "text": text})
				run.Events = append(run.Events, raw)
				put(designRunKind, id, run)
				deltas.publish(id, len(run.Events)-1, raw)
			}}
		},
		"logs": func() openStream {
			p := project("Log stream")
			return openStream{New(data, nil), "/api/v1/logs/stream?project_id=" + p, p, func(text string) {
				if err := data.AppendLogs([]api.LogEntry{{ProjectID: p, Source: "runner", Severity: "info", Message: text, Timestamp: time.Now()}}); err != nil {
					t.Error(err)
				}
			}}
		},
		"application logs": func() openStream {
			newKubeHarness(t, appPod("billing-7d9-abcde", "billing", "billing-7d9"))
			p, handler := project("Application stream"), New(data, nil)
			if created := as(auth.Principal{Subject: "admin", Roles: []string{auth.RoleAdmin}}, "POST", "/api/v1/applications", createAppBody(p, ""), handler); created.Code != http.StatusCreated {
				t.Fatal(created.Code, created.Body)
			}
			reader, writer := io.Pipe()
			previous := openPodLog
			openPodLog = func(_ context.Context, _ *kubeAccess, _ string, options *corev1.PodLogOptions) (io.ReadCloser, error) {
				if options.Follow {
					return reader, nil
				}
				return io.NopCloser(strings.NewReader("")), nil
			}
			t.Cleanup(func() { openPodLog = previous; _ = writer.Close() })
			return openStream{handler, "/api/v1/applications/billing/logs?follow=true", p, func(text string) {
				go func() { _, _ = io.WriteString(writer, time.Now().UTC().Format(time.RFC3339Nano)+" "+text+"\n") }()
			}}
		},
	}
}

// Sign-in middleware runs once per request, so each open stream has to notice
// on its own that the reader lost access. The reader must get nothing written
// after the loss, and the stream must end.
func TestOpenStreamsEndWhenAccessIsLost(t *testing.T) {
	previous := streamAccessCheck
	streamAccessCheck = 100 * time.Millisecond
	t.Cleanup(func() { streamAccessCheck = previous })
	grant := func(data *store.Store, project string, change func(*api.UpsertUserAccessRequest)) {
		request := api.UpsertUserAccessRequest{Role: auth.RoleUser, Services: []string{"agents", "pipelines", "applications"}, ProjectIDs: []string{project}}
		if change != nil {
			change(&request)
		}
		if _, err := data.UpsertUserAccess("carol", request, "admin"); err != nil {
			t.Fatal(err)
		}
	}
	losses := map[string]func(*store.Store, string){
		"suspended": func(d *store.Store, p string) {
			grant(d, p, func(r *api.UpsertUserAccessRequest) { r.Disabled = true })
		},
		"project removed": func(d *store.Store, p string) {
			grant(d, p, func(r *api.UpsertUserAccessRequest) { r.ProjectIDs = nil })
		},
		"service removed": func(d *store.Store, p string) {
			grant(d, p, func(r *api.UpsertUserAccessRequest) { r.Services = []string{"features"} })
		},
		"profile removed": func(d *store.Store, _ string) {
			if err := d.DeleteUserAccess("carol", "admin"); err != nil {
				t.Fatal(err)
			}
		},
	}
	for _, kind := range []string{"team run", "designer run", "logs", "application logs"} {
		for name, lose := range losses {
			t.Run(kind+"/"+name, func(t *testing.T) {
				data := store.New()
				stream := streamKinds(t, data)[kind]()
				grant(data, stream.project, nil)
				reader := auth.Principal{Subject: "carol", Roles: []string{auth.RoleUser}, Services: []string{"agents", "pipelines", "applications"}, ProjectIDs: []string{stream.project}, Provisioned: true}
				readUntilLoss(t, stream, reader, "", func() { lose(data, stream.project) })
			})
		}
	}
	t.Run("API token revoked", func(t *testing.T) {
		data := store.New()
		stream := streamKinds(t, data)["logs"]()
		grant(data, stream.project, nil)
		token, err := data.CreateAPIToken("carol", api.CreateAPITokenRequest{Name: "stream", Services: []string{"pipelines"}, ProjectIDs: []string{stream.project}, ExpiresInDays: 1})
		if err != nil {
			t.Fatal(err)
		}
		reader := auth.Principal{Subject: "carol", Roles: []string{auth.RoleUser}, Services: []string{"pipelines"}, ProjectIDs: []string{stream.project}, Provisioned: true, Credential: "api_token", TokenID: token.Token.ID}
		readUntilLoss(t, stream, reader, token.Secret, func() {
			if err := data.RevokeAPIToken("carol", token.Token.ID); err != nil {
				t.Fatal(err)
			}
		})
	})
}

func readUntilLoss(t *testing.T, stream openStream, reader auth.Principal, secret string, lose func()) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stream.handler.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), reader)))
	}))
	defer server.Close()
	stream.emit(beforeLoss)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	request, _ := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+stream.path, nil)
	request.Header.Set("Accept", "text/event-stream")
	if secret != "" {
		request.Header.Set("Authorization", "Bearer "+secret)
	}
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatal("open:", response.StatusCode)
	}
	lines := bufio.NewReader(response.Body)
	for {
		line, err := lines.ReadString('\n')
		if err != nil {
			t.Fatal("the stream closed before access was lost: ", err)
		}
		if strings.Contains(line, beforeLoss) {
			break
		}
	}
	lose()
	// Designer tokens and application logs are pushed between checks, so allow
	// one interval. The other streams check before every write.
	time.Sleep(streamAccessCheck + 300*time.Millisecond)
	stream.emit(afterLoss)
	rest, err := io.ReadAll(lines)
	if strings.Contains(string(rest), afterLoss) {
		t.Fatalf("sent after access was lost: %s", rest)
	}
	if err != nil {
		t.Fatal("the stream stayed open after access was lost: ", err)
	}
}

// The digest covers all visible projects, so only losing the account ends it.
func TestActivityDigestEndsWhenAccountIsSuspended(t *testing.T) {
	data := store.New()
	profile := api.UpsertUserAccessRequest{Role: auth.RoleViewer, Services: []string{"pipelines"}, ProjectIDs: []string{"prj-demo"}}
	if _, err := data.UpsertUserAccess("carol", profile, "admin"); err != nil {
		t.Fatal(err)
	}
	reader := auth.Principal{Subject: "carol", Roles: []string{auth.RoleViewer}, Services: profile.Services, ProjectIDs: profile.ProjectIDs, Provisioned: true}
	handler := New(data, nil)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), reader)))
	}))
	defer server.Close()
	client := server.Client()
	client.Timeout = 8 * time.Second
	response, err := client.Get(server.URL + "/api/v1/events")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	lines := bufio.NewReader(response.Body)
	if first, err := lines.ReadString('\n'); err != nil || !strings.HasPrefix(first, "data: ") {
		t.Fatal(first, err)
	}
	profile.Disabled = true
	if _, err := data.UpsertUserAccess("carol", profile, "admin"); err != nil {
		t.Fatal(err)
	}
	rest, err := io.ReadAll(lines)
	if err != nil || strings.Contains(string(rest), "data: ") {
		t.Fatalf("digest after suspension: %q %v", rest, err)
	}
}

// allowEverywhere attaches a policy that allows actions on every resource. It
// must not reach past the reader's current projects.
func allowEverywhere(t *testing.T, f *iamFixture, actions ...string) {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"name": "Wide reader", "statements": []map[string]any{{"effect": "allow", "actions": actions, "resources": []string{"*"}}}})
	created := createPolicy(t, f, string(raw))
	attach, _ := json.Marshal(map[string]string{"policy_id": created.ID, "principal_type": "user", "principal_id": f.userName})
	expectStatus(t, f.admin("POST", "/api/v1/admin/iam/attachments", string(attach)), 201, "attach")
}

func TestUnfilteredLogStreamFollowsProjectChanges(t *testing.T) {
	f := newIAMFixture(t)
	allowEverywhere(t, f, policy.LogsRead)
	f.provision(f.userName, "user", []string{f.p1, f.p2}, "pipelines")
	reader := auth.Principal{Subject: f.userName, Roles: []string{auth.RoleUser}, Services: []string{"pipelines"}, ProjectIDs: []string{f.p1, f.p2}, Provisioned: true}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.server.streamLogs(w, r.WithContext(auth.WithPrincipal(r.Context(), reader)))
	}))
	defer server.Close()
	write := func(project, text string) {
		if err := f.repo.AppendLogs([]api.LogEntry{{ProjectID: project, PipelineID: "daily", Source: "runner", Severity: "info", Message: text, Timestamp: time.Now()}}); err != nil {
			t.Fatal(err)
		}
	}
	write(f.p1, beforeLoss)
	client := server.Client()
	client.Timeout = 8 * time.Second
	response, err := client.Get(server.URL + "/api/v1/logs/stream")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	lines := bufio.NewReader(response.Body)
	next := func(want string) {
		t.Helper()
		for {
			line, err := lines.ReadString('\n')
			if err != nil {
				t.Fatalf("waiting for %q: %v", want, err)
			}
			if strings.Contains(line, afterLoss) {
				t.Fatal("a removed project's log was sent")
			}
			if strings.Contains(line, want) {
				return
			}
		}
	}
	next(beforeLoss)
	f.provision(f.userName, "user", []string{f.p2}, "pipelines")
	write(f.p1, afterLoss)
	// The reader still has the other project, so the stream carries on.
	write(f.p2, "still-visible")
	next("still-visible")
	// Losing the last project leaves an open stream with nothing in it.
	f.provision(f.userName, "user", nil, "pipelines")
	write(f.p1, afterLoss)
	time.Sleep(1200 * time.Millisecond)
	f.provision(f.userName, "user", []string{f.p2}, "pipelines")
	write(f.p2, "visible-again")
	next("visible-again")
}

// PostgreSQL refuses text with a NUL byte, so the filter for a person without
// projects must be ordinary text that no project can have.
func TestLogFilterWithoutProjectsMatchesNothing(t *testing.T) {
	f := newIAMFixture(t)
	f.provision(f.userName, "user", nil, "pipelines")
	reader := auth.Principal{Subject: f.userName, Roles: []string{auth.RoleUser}, Services: []string{"pipelines"}, Provisioned: true}
	request := newTestRequest("GET", "/api/v1/logs", nil)
	filter, status, _ := f.server.logFilterFor(request.WithContext(auth.WithPrincipal(request.Context(), reader)))
	if status != 0 || len(filter.ProjectIDs) != 1 || strings.ContainsRune(filter.ProjectIDs[0], 0) {
		t.Fatalf("%d %q", status, filter.ProjectIDs)
	}
	if _, err := f.repo.Project(filter.ProjectIDs[0]); err == nil {
		t.Fatal("the filter names a real project")
	}
	forEachTeamStore(t, func(t *testing.T, repository store.Repository) {
		logs := repository.(store.LogStore)
		if err := logs.AppendLogs([]api.LogEntry{{ProjectID: "prj-demo", Source: "runner", Severity: "info", Message: "hidden", Timestamp: time.Now()}}); err != nil {
			t.Fatal(err)
		}
		if entries, err := logs.QueryLogs(filter); err != nil || len(entries) != 0 {
			t.Fatalf("%v %v", entries, err)
		}
	})
}

// Text drops trailing zeros, so the earlier of these two sorts last as text.
func TestLatestTimeComparesTimesNotText(t *testing.T) {
	early := time.Date(2026, 12, 27, 1, 2, 3, 617_120_000, time.UTC)
	late := early.Add(9 * time.Microsecond)
	same := func(at time.Time) time.Time { return at }
	for _, times := range [][]time.Time{{early, late}, {late, early}} {
		if got := latestTime(times, same); got != late.Format(time.RFC3339Nano) {
			t.Errorf("%v: %s", times, got)
		}
	}
	if got := latestTime(nil, same); got != "" {
		t.Error(got)
	}
}

// A policy alone does not give access to a service, so losing the service must
// clear its counts. Without pipelines, runs cover only what the dashboard shows.
func TestDigestFollowsServices(t *testing.T) {
	f := newIAMFixture(t)
	allowEverywhere(t, f, policy.PipelineRead, policy.AgentRead, policy.ModelRead)
	if _, err := f.repo.RegisterModel(api.RegisterModelRequest{ProjectID: f.p1, Name: "churn", Version: "1", ArtifactURI: "models:/m-abc"}, "root"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.repo.DeployAgent(api.DeployAgentRequest{ProjectID: f.p1, Name: "support", Version: "1", Image: "support:1", GraphModule: "support:graph", Autoscaling: api.AgentAutoscaling{MinReplicas: 1, MaxReplicas: 2}, Resources: api.AgentResources{CPU: "500m", Memory: "1Gi"}}, "root"); err != nil {
		t.Fatal(err)
	}
	// The fixture has one run. An older one that changes last is off the dashboard.
	for range dashboardRuns {
		if _, err := f.repo.SubmitPipeline(api.SubmitPipelineRequest{ProjectID: f.p1, Name: "train"}, "admin"); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(time.Millisecond) // some clocks tick in microseconds, and the times must differ
	oldest, err := f.repo.UpdateRunStep(f.run1, api.UpdateRunStepRequest{Step: "prepare", Status: "running"}, "system")
	if err != nil {
		t.Fatal(err)
	}
	changed := oldest.UpdatedAt.Format(time.RFC3339Nano)
	for _, test := range []struct {
		services             []string
		agents, models, runs int
	}{
		{[]string{"overview", "pipelines", "agents", "models"}, 1, 1, dashboardRuns + 1},
		{[]string{"overview", "agents"}, 1, 0, dashboardRuns},
		{[]string{"overview", "models"}, 0, 1, dashboardRuns},
		{[]string{"overview"}, 0, 0, dashboardRuns},
	} {
		reader := auth.Principal{Subject: f.userName, Roles: []string{auth.RoleUser}, Services: test.services, ProjectIDs: []string{f.p1}, Provisioned: true}
		request := newTestRequest("GET", "/api/v1/events", nil)
		digest := f.server.digestFor(f.server.authorizerFor(request.WithContext(auth.WithPrincipal(request.Context(), reader))))
		if digest["agents"] != test.agents || digest["models"] != test.models || digest["runs"] != test.runs || digest["active_runs"] != dashboardRuns+1 || (digest["latest_run"] == changed) != (test.runs > dashboardRuns) {
			t.Errorf("%v: %v", test.services, digest)
		}
	}
}

func TestOpenDigestFollowsProjectChanges(t *testing.T) {
	previous := digestInterval
	digestInterval = 50 * time.Millisecond
	t.Cleanup(func() { digestInterval = previous })
	f := newIAMFixture(t)
	allowEverywhere(t, f, policy.PipelineRead)
	f.provision(f.userName, "user", []string{f.p1, f.p2}, "overview", "pipelines")
	reader := auth.Principal{Subject: f.userName, Roles: []string{auth.RoleUser}, Services: []string{"overview", "pipelines"}, ProjectIDs: []string{f.p1, f.p2}, Provisioned: true}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.server.events(w, r.WithContext(auth.WithPrincipal(r.Context(), reader)))
	}))
	defer server.Close()
	client := server.Client()
	client.Timeout = 5 * time.Second
	response, err := client.Get(server.URL + "/api/v1/events")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	lines := bufio.NewReader(response.Body)
	runs := func() float64 {
		t.Helper()
		for {
			line, err := lines.ReadString('\n')
			if err != nil {
				t.Fatal("the digest closed: ", err)
			}
			if raw, ok := strings.CutPrefix(line, "data: "); ok {
				var digest map[string]any
				if err := json.Unmarshal([]byte(raw), &digest); err != nil {
					t.Fatal(err)
				}
				return digest["runs"].(float64)
			}
		}
	}
	// The fixture also has a seeded project's run, which must never count.
	if got := runs(); got != 2 {
		t.Fatalf("two assigned projects: %v runs, want 2", got)
	}
	f.provision(f.userName, "user", []string{f.p2}, "overview", "pipelines")
	runs() // May have been built before the change.
	runs()
	if got := runs(); got != 1 {
		t.Fatalf("after removing a project: %v runs, want 1", got)
	}
}

// stallingWriter runs stall after the first item is written, and
// blocks for as long as stall does, as a slow reader would.
type stallingWriter struct {
	*httptest.ResponseRecorder
	stall func()
}

func (w *stallingWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseRecorder.Write(p)
	if w.stall != nil && strings.Contains(string(p), beforeLoss) {
		stall := w.stall
		w.stall = nil
		stall()
	}
	return n, err
}

func (w *stallingWriter) WriteString(text string) (int, error) { return w.Write([]byte(text)) }

func TestStoredEventsAreCheckedInsideABatch(t *testing.T) {
	previous := streamAccessCheck
	streamAccessCheck = 50 * time.Millisecond
	t.Cleanup(func() { streamAccessCheck = previous })
	for _, kind := range []string{"team run", "designer run"} {
		t.Run(kind, func(t *testing.T) {
			data := store.New()
			stream := streamKinds(t, data)[kind]()
			profile := api.UpsertUserAccessRequest{Role: auth.RoleUser, Services: []string{"agents"}, ProjectIDs: []string{stream.project}}
			grant := func() {
				if _, err := data.UpsertUserAccess("carol", profile, "admin"); err != nil {
					t.Error(err)
				}
			}
			grant()
			// Both items are stored first, so one batch holds them.
			stream.emit(beforeLoss)
			stream.emit(afterLoss)
			writer := &stallingWriter{httptest.NewRecorder(), func() {
				profile.Disabled = true
				grant()
				time.Sleep(2 * streamAccessCheck)
			}}
			reader := auth.Principal{Subject: "carol", Roles: []string{auth.RoleUser}, Services: profile.Services, ProjectIDs: profile.ProjectIDs, Provisioned: true}
			request := newTestRequest("GET", stream.path, nil)
			request.Header.Set("Accept", "text/event-stream")
			stream.handler.ServeHTTP(writer, request.WithContext(auth.WithPrincipal(request.Context(), reader)))
			body := writer.Body.String()
			if !strings.Contains(body, beforeLoss) || strings.Contains(body, afterLoss) || !strings.Contains(body, `"status":"missing"`) {
				t.Fatalf("%d %s", writer.Code, body)
			}
		})
	}
}

// A pause inside a batch must not skip or repeat what comes after it.
func TestStoredEventsContinueAfterACheckInsideABatch(t *testing.T) {
	previous := streamAccessCheck
	streamAccessCheck = time.Nanosecond // Every event after the first is due a check.
	t.Cleanup(func() { streamAccessCheck = previous })
	for _, kind := range []string{"team run", "designer run"} {
		t.Run(kind, func(t *testing.T) {
			stream := streamKinds(t, store.New())[kind]()
			names := []string{"event-a", "event-b", "event-c", "event-d"}
			for _, name := range names {
				stream.emit(name)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			defer cancel()
			request := newTestRequest("GET", stream.path, nil).WithContext(auth.WithPrincipal(ctx, auth.Principal{Subject: "admin", Roles: []string{auth.RoleAdmin}}))
			request.Header.Set("Accept", "text/event-stream")
			recorder := httptest.NewRecorder()
			stream.handler.ServeHTTP(recorder, request)
			last := -1
			for _, name := range names {
				if count := strings.Count(recorder.Body.String(), name); count != 1 {
					t.Errorf("%s was sent %d times", name, count)
				}
				at := strings.Index(recorder.Body.String(), name)
				if at < last {
					t.Errorf("%s is out of order", name)
				}
				last = at
			}
		})
	}
}

func TestWorkspaceStreamEndsWhenItsCredentialIsRevoked(t *testing.T) {
	previous := streamAccessCheck
	streamAccessCheck = 100 * time.Millisecond
	t.Cleanup(func() { streamAccessCheck = previous })
	const token = "a-long-independent-workspace-api-token"
	for _, change := range []string{"disabled", "rotated"} {
		t.Run(change, func(t *testing.T) {
			data := store.New()
			stream := streamKinds(t, data)["logs"]()
			if _, err := data.UpsertUserAccess("carol", api.UpsertUserAccessRequest{Role: auth.RoleUser, Services: []string{"pipelines", "workbench"}, ProjectIDs: []string{stream.project}}, "admin"); err != nil {
				t.Fatal(err)
			}
			meta := func(name string) map[string]any {
				return map[string]any{"name": name, "namespace": "workspaces", "annotations": map[string]any{"kionga.dev/subject": "carol"}}
			}
			workspace := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "kionga.dev/v1alpha1", "kind": "KiongaWorkspace", "metadata": meta("carol-ws"), "spec": map[string]any{"subject": "carol", "projectID": stream.project, "services": []any{"workbench"}}}}
			secret := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Secret", "metadata": meta("carol-ws-auth"), "data": map[string]any{"api-token": base64.StdEncoding.EncodeToString([]byte(token))}}}
			client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{workspaceResource: "KiongaWorkspaceList", secretResource: "SecretList"}, workspace, secret)
			inner := stream.handler
			// The profile resolver runs between the two layers in the gateway.
			identity := WorkspaceIdentity(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				p, _ := auth.PrincipalFrom(r.Context())
				p.Services, p.ProjectIDs, p.Provisioned = []string{"pipelines", "workbench"}, []string{stream.project}, true
				inner.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), p)))
			}), client, "workspaces", "", "")
			stream.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				r.Header.Set("X-Kionga-Workspace-Name", "carol-ws")
				r.Header.Set("X-Kionga-Workspace-Token", token)
				identity.ServeHTTP(w, r)
			})
			readUntilLoss(t, stream, auth.Principal{}, "", func() {
				resource, item := workspaceResource, workspace
				if change == "disabled" {
					_ = unstructured.SetNestedField(workspace.Object, true, "spec", "disabled")
				} else {
					resource, item = secretResource, secret
					_ = unstructured.SetNestedField(secret.Object, base64.StdEncoding.EncodeToString([]byte("another-long-workspace-api-token-value")), "data", "api-token")
				}
				if _, err := client.Resource(resource).Namespace("workspaces").Update(t.Context(), item, metav1.UpdateOptions{}); err != nil {
					t.Fatal(err)
				}
			})
		})
	}
}

// A reader who loses access while the pods are still being found gets nothing.
func TestApplicationLogsCheckAccessBeforeTheFirstLine(t *testing.T) {
	data := store.New()
	stream := streamKinds(t, data)["application logs"]()
	access := api.UpsertUserAccessRequest{Role: auth.RoleUser, Services: []string{"applications"}, ProjectIDs: []string{stream.project}}
	grant := func() {
		if _, err := data.UpsertUserAccess("carol", access, "admin"); err != nil {
			t.Error(err)
		}
	}
	grant()
	follow := openPodLog
	openPodLog = func(ctx context.Context, k *kubeAccess, pod string, options *corev1.PodLogOptions) (io.ReadCloser, error) {
		if !options.Follow {
			access.Disabled = true
			grant()
		}
		return follow(ctx, k, pod, options)
	}
	stream.emit(afterLoss)
	reader := auth.Principal{Subject: "carol", Roles: []string{auth.RoleUser}, Services: access.Services, ProjectIDs: access.ProjectIDs, Provisioned: true}
	response := as(reader, "GET", stream.path+"&max_seconds=4", "", stream.handler)
	if body := response.Body.String(); strings.Contains(body, afterLoss) || !strings.Contains(body, "access to this application ended") {
		t.Fatalf("%d %s", response.Code, body)
	}
}

func TestLivePrincipalKeepsTokenScope(t *testing.T) {
	data := store.New()
	s := &Server{store: data}
	token := func(subject string) auth.Principal {
		created, err := data.CreateAPIToken(subject, api.CreateAPITokenRequest{Name: "scoped", Services: []string{"agents"}, ExpiresInDays: 1})
		if err != nil {
			t.Fatal(err)
		}
		return auth.Principal{Subject: subject, Roles: []string{auth.RoleUser}, Services: []string{"agents"}, Provisioned: true, Credential: "api_token", TokenID: created.Token.ID}
	}
	live := func(p auth.Principal) (auth.Principal, bool) {
		r := newTestRequest("GET", "/api/v1/team-runs", nil)
		return s.livePrincipal(r.WithContext(auth.WithPrincipal(r.Context(), p)), "GET", "/api/v1/team-runs")
	}
	if _, err := data.UpsertUserAccess("carol", api.UpsertUserAccessRequest{Role: auth.RoleEngineer, Services: []string{"agents", "langflow", "pipelines"}}, "admin"); err != nil {
		t.Fatal(err)
	}
	p, ok := live(token("carol"))
	if !ok || strings.Join(p.Services, ",") != "agents" || strings.Join(p.Roles, ",") != auth.RoleUser {
		t.Fatalf("the owner's profile widened a token: %v %+v", ok, p)
	}
	// An identity-provider administrator has no stored profile.
	if _, ok := live(token("provider-admin")); !ok {
		t.Fatal("a valid token without a stored owner profile was refused")
	}
	// Two live tokens: revoking one leaves the other working.
	first, second := token("carol"), token("carol")
	if err := data.RevokeAPIToken("carol", first.TokenID); err != nil {
		t.Fatal(err)
	}
	if _, ok := live(first); ok {
		t.Fatal("a revoked token is still accepted")
	}
	if _, ok := live(second); !ok {
		t.Fatal("revoking one token stopped another")
	}
	// The visible prefix is short, so two tokens can share one.
	s.store = samePrefix{data}
	if _, ok := live(first); ok {
		t.Fatal("a revoked token was mistaken for one with the same prefix")
	}
	if _, ok := live(second); !ok {
		t.Fatal("a valid token was mistaken for a revoked one with the same prefix")
	}
}

type samePrefix struct{ store.Repository }

func (r samePrefix) APITokensFor(subject string) ([]api.APIToken, error) {
	tokens, err := r.Repository.APITokensFor(subject)
	for i := range tokens {
		tokens[i].Prefix = "nxs_same"
	}
	return tokens, err
}

// Checking access between chunks of a reply must not lose any of its text.
func TestDesignerStreamKeepsTextAcrossAccessChecks(t *testing.T) {
	previous := streamAccessCheck
	streamAccessCheck = time.Nanosecond // Every chunk is due a check.
	t.Cleanup(func() { streamAccessCheck = previous })
	data := store.New()
	stream := streamKinds(t, data)["designer run"]()
	profile := api.UpsertUserAccessRequest{Role: auth.RoleUser, Services: []string{"agents"}, ProjectIDs: []string{stream.project}}
	grant := func() {
		if _, err := data.UpsertUserAccess("carol", profile, "admin"); err != nil {
			t.Fatal(err)
		}
	}
	grant()
	reader := auth.Principal{Subject: "carol", Roles: []string{auth.RoleUser}, Services: profile.Services, ProjectIDs: profile.ProjectIDs, Provisioned: true}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stream.handler.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), reader)))
	}))
	defer server.Close()
	stream.emit(beforeLoss)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	request, _ := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+stream.path, nil)
	request.Header.Set("Accept", "text/event-stream")
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	lines := bufio.NewReader(response.Body)
	next := func(want string) {
		t.Helper()
		for {
			line, err := lines.ReadString('\n')
			if err != nil {
				t.Fatalf("waiting for %s: %v", want, err)
			}
			if strings.Contains(line, "chunk-") && !strings.Contains(line, want) {
				t.Fatalf("got %s, want %s", line, want)
			}
			if strings.Contains(line, want) {
				return
			}
		}
	}
	next(beforeLoss)
	chunks := []string{"chunk-1", "chunk-2", "chunk-3", "chunk-4", "chunk-5"}
	for _, chunk := range chunks {
		deltas.publish("agr-"+strings.Repeat("b", 24), 0, []byte(`{"text":"`+chunk+`"}`))
	}
	for _, chunk := range chunks {
		next(chunk)
	}
	// The next chunk after access is lost is held back at once.
	profile.Disabled = true
	grant()
	deltas.publish("agr-"+strings.Repeat("b", 24), 0, []byte(`{"text":"chunk-lost"}`))
	if rest, err := io.ReadAll(lines); err != nil || strings.Contains(string(rest), "chunk-") {
		t.Fatalf("after losing access: %s %v", rest, err)
	}
}

// An application's name can be used again. A stream shows one application.
func TestApplicationLogsEndWhenTheNameIsReused(t *testing.T) {
	previous := streamAccessCheck
	streamAccessCheck = 50 * time.Millisecond
	t.Cleanup(func() { streamAccessCheck = previous })
	data := store.New()
	stream := streamKinds(t, data)["application logs"]()
	admin := auth.Principal{Subject: "admin", Roles: []string{auth.RoleAdmin}}
	readUntilLoss(t, stream, admin, "", func() {
		if err := data.DeleteDocument(store.ApplicationKind, "billing", "application.deleted", "admin"); err != nil {
			t.Fatal(err)
		}
		if created := as(admin, "POST", "/api/v1/applications", createAppBody(stream.project, ""), stream.handler); created.Code != http.StatusCreated {
			t.Fatal(created.Code, created.Body)
		}
	})
}

// Batches that pause for a check must still end on time and on shutdown.
func TestPausedBatchesStillEnd(t *testing.T) {
	previousCheck, previousLife := streamAccessCheck, streamLifetime
	streamAccessCheck, streamLifetime = time.Nanosecond, 50*time.Millisecond
	t.Cleanup(func() { streamAccessCheck, streamLifetime = previousCheck, previousLife })
	for _, kind := range []string{"team run", "designer run"} {
		t.Run(kind, func(t *testing.T) {
			stream := streamKinds(t, store.New())[kind]()
			stream.emit(beforeLoss)
			for range 20 {
				stream.emit("later")
			}
			// Every write takes as long as the stream may live.
			writer := &slowWriter{ResponseRecorder: httptest.NewRecorder(), delay: 60 * time.Millisecond}
			request := newTestRequest("GET", stream.path, nil)
			request.Header.Set("Accept", "text/event-stream")
			stream.handler.ServeHTTP(writer, request.WithContext(auth.WithPrincipal(request.Context(), auth.Principal{Subject: "admin", Roles: []string{auth.RoleAdmin}})))
			if writer.writes > 2 {
				t.Fatalf("%d writes after the stream's lifetime", writer.writes)
			}
		})
	}
}

// The same batches end when the client leaves or the gateway shuts down.
func TestPausedBatchesStopOnCancelAndShutdown(t *testing.T) {
	previous := streamAccessCheck
	streamAccessCheck = time.Nanosecond
	t.Cleanup(func() { streamAccessCheck = previous })
	for name, kind := range map[string]string{"team run client leaves": "team run", "designer run client leaves": "designer run", "team run shutdown": "team run"} {
		t.Run(name, func(t *testing.T) {
			data := store.New()
			stream := streamKinds(t, data)[kind]()
			for range 20 {
				stream.emit("later")
			}
			drain := make(chan struct{})
			request := newTestRequest("GET", stream.path, nil)
			request.Header.Set("Accept", "text/event-stream")
			ctx, cancel := context.WithCancel(auth.WithPrincipal(request.Context(), auth.Principal{Subject: "admin", Roles: []string{auth.RoleAdmin}}))
			defer cancel()
			writer := &slowWriter{ResponseRecorder: httptest.NewRecorder()}
			writer.onWrite = func() {
				if writer.writes != 1 {
					return
				}
				if strings.HasSuffix(name, "shutdown") {
					close(drain)
				} else {
					cancel()
				}
			}
			NewWithTeamDrain(data, nil, drain).ServeHTTP(writer, request.WithContext(ctx))
			if writer.writes != 1 {
				t.Fatalf("%d writes, want only the one before the end", writer.writes)
			}
		})
	}
}

// slowWriter records deadlines and can delay or fail each step of a write.
type slowWriter struct {
	*httptest.ResponseRecorder
	delay     time.Duration
	onWrite   func()
	writes    int
	deadlines []time.Time
	fail      string // set, write, flush or clear
}

func (w *slowWriter) WriteString(text string) (int, error) {
	if text == "" {
		return 0, nil // Only sends the headers.
	}
	w.writes++
	time.Sleep(w.delay)
	if w.onWrite != nil {
		w.onWrite()
	}
	if w.fail == "write" {
		return 0, io.ErrClosedPipe
	}
	return w.ResponseRecorder.WriteString(text)
}

func (w *slowWriter) FlushError() error {
	if w.fail == "flush" {
		return io.ErrClosedPipe
	}
	return nil
}

func (w *slowWriter) SetWriteDeadline(at time.Time) error {
	w.deadlines = append(w.deadlines, at)
	if (w.fail == "clear" && at.IsZero()) || (w.fail == "set" && !at.IsZero()) {
		return io.ErrClosedPipe
	}
	return nil
}

func TestStreamSenderAlwaysClearsItsDeadline(t *testing.T) {
	for _, fail := range []string{"", "set", "write", "flush", "clear"} {
		writer := &slowWriter{ResponseRecorder: httptest.NewRecorder(), fail: fail}
		if sent := streamSender(writer)("data"); sent != (fail == "") {
			t.Errorf("failing %q: sent %v", fail, sent)
		}
		if len(writer.deadlines) != 2 || writer.deadlines[0].IsZero() || !writer.deadlines[1].IsZero() {
			t.Errorf("failing %q: deadlines %v", fail, writer.deadlines)
		}
	}
}

// The stream shows the application the caller was allowed to open, even if the
// name was reused before the first line.
func TestApplicationLogsStayWithTheAuthorizedApplication(t *testing.T) {
	data := store.New()
	stream := streamKinds(t, data)["application logs"]()
	opened, err := store.GetApplication(data, "billing")
	if err != nil {
		t.Fatal(err)
	}
	opened.CreatedAt = opened.CreatedAt.Add(-time.Hour) // The stored one replaced it.
	stream.emit(afterLoss)
	access, err := kubeAccessFactory()
	if err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	(&Server{store: data}).streamApplicationLogs(recorder, newTestRequest("GET", stream.path+"&max_seconds=2", nil), access, opened, "", 10)
	if body := recorder.Body.String(); strings.Contains(body, afterLoss) || !strings.Contains(body, "access to this application ended") {
		t.Fatalf("%d %s", recorder.Code, body)
	}
}

// The client must get the headers at once, even when a run has nothing to say.
func TestQuietRunStreamsOpenAtOnce(t *testing.T) {
	for _, kind := range []string{"team run", "designer run"} {
		t.Run(kind, func(t *testing.T) {
			stream := streamKinds(t, store.New())[kind]()
			stream.emit(beforeLoss)
			admin := auth.Principal{Subject: "admin", Roles: []string{auth.RoleAdmin}}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				stream.handler.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), admin)))
			}))
			defer server.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			request, _ := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+stream.path, nil)
			request.Header.Set("Accept", "text/event-stream")
			request.Header.Set("Last-Event-ID", "1") // The client has everything so far.
			response, err := server.Client().Do(request)
			if err != nil {
				t.Fatal(err)
			}
			_ = response.Body.Close()
			if response.StatusCode != http.StatusOK {
				t.Fatal(response.Status)
			}
		})
	}
}

// failingOnce cannot read access records for one call after it is armed.
type failingOnce struct {
	store.Repository
	armed atomic.Bool
}

func (r *failingOnce) AccessFor(subject string) (api.UserAccess, error) {
	if r.armed.CompareAndSwap(true, false) {
		return api.UserAccess{}, errors.New("store unavailable")
	}
	return r.Repository.AccessFor(subject)
}

// A check that fails while text arrives ends the stream. Carrying on after a
// brief failure would drop that text without a sign.
func TestDesignerStreamEndsWhenACheckFails(t *testing.T) {
	previous := streamAccessCheck
	streamAccessCheck = time.Nanosecond
	t.Cleanup(func() { streamAccessCheck = previous })
	data := store.New()
	stream := streamKinds(t, data)["designer run"]()
	profile := api.UpsertUserAccessRequest{Role: auth.RoleUser, Services: []string{"agents"}, ProjectIDs: []string{stream.project}}
	if _, err := data.UpsertUserAccess("carol", profile, "admin"); err != nil {
		t.Fatal(err)
	}
	stream.emit(beforeLoss)
	repository := &failingOnce{Repository: data}
	run := "agr-" + strings.Repeat("b", 24)
	request := newTestRequest("GET", stream.path, nil)
	request.Header.Set("Accept", "text/event-stream")
	ctx, cancel := context.WithTimeout(auth.WithPrincipal(request.Context(), auth.Principal{Subject: "carol", Roles: []string{auth.RoleUser}, Services: profile.Services, ProjectIDs: profile.ProjectIDs, Provisioned: true}), 3*time.Second)
	defer cancel()
	writer := &slowWriter{ResponseRecorder: httptest.NewRecorder()}
	writer.onWrite = func() {
		switch writer.writes {
		case 1: // The stored event. The first piece of text is sent.
			deltas.publish(run, 0, []byte(`{"text":"chunk-1"}`))
		case 2: // The check for the second one fails.
			repository.armed.Store(true)
			deltas.publish(run, 0, []byte(`{"text":"chunk-2"}`))
			deltas.publish(run, 0, []byte(`{"text":"chunk-3"}`))
		}
	}
	New(repository, nil).ServeHTTP(writer, request.WithContext(ctx))
	if body := writer.Body.String(); ctx.Err() != nil || !strings.Contains(body, "chunk-1") || strings.Contains(body, "chunk-3") || !strings.HasSuffix(body, "\"missing\"}\n\n") {
		t.Fatalf("%v: %s", ctx.Err(), body)
	}
}
