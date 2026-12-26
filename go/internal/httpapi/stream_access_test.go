package httpapi

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/kiongahq/platform/internal/agentteam"
	"github.com/kiongahq/platform/internal/auth"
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
				deltas.publish(id, raw)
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
		reader := auth.Principal{Subject: "carol", Roles: []string{auth.RoleUser}, Services: []string{"pipelines"}, ProjectIDs: []string{stream.project}, Provisioned: true, Credential: "api_token"}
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
