//go:build !windows

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/fstest"
	"time"

	"github.com/kiongahq/platform/internal/agentteam"
	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/httpapi"
	"github.com/kiongahq/platform/internal/store"
)

func TestGatewayRestartChild(t *testing.T) {
	if os.Getenv("KIONGA_RESTART_CHILD") != "1" {
		t.Skip("child only")
	}
	serveGatewayProcess(fstest.MapFS{"frontend-dist/index.html": {Data: []byte("fixture")}}, func(s *http.Server) error {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return err
		}
		defer l.Close()
		if s.Addr == ":8080" {
			if err := os.WriteFile("address", []byte(l.Addr().String()), 0600); err != nil {
				return err
			}
		}
		return s.Serve(l)
	})
}

func seedRestart(t *testing.T, path string) {
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	handler := httpapi.New(db, nil)
	post := func(route, body string, want int) string {
		t.Helper()
		req := httptest.NewRequest("POST", "/api/v1/"+route, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req.WithContext(auth.WithPrincipal(req.Context(), auth.Principal{Subject: "fixture", Roles: []string{auth.RoleAdmin}})))
		var row struct{ ID string }
		if res.Code != want || json.Unmarshal(res.Body.Bytes(), &row) != nil || row.ID == "" {
			t.Fatalf("%s: %d %s", route, res.Code, res.Body.String())
		}
		return row.ID
	}
	member := post("agent-definitions", `{"project_id":"prj-demo","name":"tester","instructions":"Check","description":"Fixture"}`, 201)
	team := post("agent-teams", fmt.Sprintf(`{"project_id":"prj-demo","name":"restart","coordinator":{"instructions":"Lead"},"members":[%q]}`, member), 201)
	post("team-runs", fmt.Sprintf(`{"team_id":%q,"input":"Report"}`, team), 202)
}

func restartWait(t *testing.T, limit time.Duration, what string, ok func() bool) {
	t.Helper()
	until := time.Now().Add(limit)
	for !ok() {
		if time.Now().After(until) {
			t.Fatalf("timeout waiting for %s", what)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func startRestartGateway(t *testing.T, path, url string) func(syscall.Signal) {
	t.Helper()
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 110*time.Second)
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestGatewayRestartChild$")
	cmd.Dir = dir
	cmd.Env = []string{"KIONGA_RESTART_CHILD=1", "HOME=" + dir, "KIONGA_DATA_PATH=" + path, "KIONGA_AGENT_DESIGNER_RUNNER_URL=" + url, "KIONGA_TEAM_AUDIT_RELAY=kafka", "KAFKA_REST_URL=" + url}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	waited := false
	t.Cleanup(func() {
		cancel()
		if !waited {
			_ = cmd.Wait()
		}
	})
	restartWait(t, 10*time.Second, "gateway health", func() bool {
		addr, err := os.ReadFile(filepath.Join(dir, "address"))
		if err != nil {
			return false
		}
		client := http.Client{Timeout: time.Second}
		res, err := client.Get("http://" + string(addr) + "/api/v1/health")
		if err != nil {
			return false
		}
		defer res.Body.Close()
		return res.StatusCode == 200
	})
	return func(sig syscall.Signal) {
		t.Helper()
		if err := cmd.Process.Signal(sig); err != nil {
			t.Fatal(err)
		}
		deadline := time.AfterFunc(15*time.Second, cancel)
		defer deadline.Stop()
		err := cmd.Wait()
		waited = true
		if sig == syscall.SIGKILL {
			if cmd.ProcessState.Sys().(syscall.WaitStatus).Signal() != sig {
				t.Fatal("unexpected child exit", err)
			}
		} else if err != nil {
			t.Fatal(err)
		}
	}
}

func TestGatewayRestart(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for real lease expiry")
	}
	path := filepath.Join(t.TempDir(), "state")
	seedRestart(t, path)
	var turns, deliveries atomic.Int32
	first := make(chan string, 1)
	replay := make(chan string, 1)
	var secondAt atomic.Int64
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/agent-turns":
			_, _ = io.Copy(io.Discard, r.Body)
			if turns.Add(1) == 1 {
				select {
				case <-r.Context().Done():
				case <-time.After(15 * time.Second):
				}
				return
			}
			secondAt.Store(time.Now().UnixNano())
			_, _ = io.WriteString(w, `{"content":"verified fixture","usage":{"input_tokens":7}}`)
		case "/topics/kionga.audit.operations":
			var batch struct {
				Records []struct{ Value struct{ ID string } }
			}
			if json.NewDecoder(r.Body).Decode(&batch) != nil || len(batch.Records) != 1 || batch.Records[0].Value.ID == "" {
				t.Error("bad audit")
				w.WriteHeader(400)
				return
			}
			switch deliveries.Add(1) {
			case 1:
				first <- batch.Records[0].Value.ID
				select {
				case <-r.Context().Done():
				case <-time.After(15 * time.Second):
				}
				return
			case 2:
				replay <- batch.Records[0].Value.ID
			}
			_, _ = io.WriteString(w, `{"offsets":[{"partition":0,"offset":1}]}`)
		default:
			t.Error("unexpected route", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(fixture.Close)
	stop := startRestartGateway(t, path, fixture.URL)
	restartWait(t, 8*time.Second, "first dispatch and audit", func() bool { return turns.Load() == 1 && len(first) == 1 })
	stop(syscall.SIGKILL)
	read := func() *store.Store {
		if _, err := os.Stat(path); err != nil {
			t.Fatal(err)
		}
		db, err := store.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		return db
	}
	workers := store.ListDocs[agentteam.Worker](read(), "team_worker")
	if len(workers) != 1 || workers[0].LeaseExpiresAt == nil || workers[0].LeaseToken == "" {
		t.Fatal("missing durable lease")
	}
	expiry := *workers[0].LeaseExpiresAt
	stop = startRestartGateway(t, path, fixture.URL)
	restartWait(t, 10*time.Second, "replay", func() bool { return len(replay) == 1 })
	if <-first != <-replay {
		t.Fatal("audit changed identity")
	}
	restartWait(t, 85*time.Second, "settled recovery", func() bool {
		db := read()
		runs := store.ListDocs[agentteam.Run](db, "team_run")
		return len(runs) == 1 && runs[0].SettledAt != nil && len(store.ListDocs[json.RawMessage](db, "team_audit_outbox")) == 0
	})
	stop(syscall.SIGTERM)
	db := read()
	run := store.ListDocs[agentteam.Run](db, "team_run")[0]
	workers = store.ListDocs[agentteam.Worker](db, "team_worker")
	if run.Status != agentteam.RunSucceeded || run.ResumeCount != 1 || len(workers) != 1 || workers[0].LeaseToken != "" || workers[0].Usage.Total() != 7 || turns.Load() != 2 || secondAt.Load() < expiry.UnixNano() {
		t.Fatal("invalid takeover", run.Status, run.ResumeCount, turns.Load())
	}
	stop = startRestartGateway(t, path, fixture.URL)
	stop(syscall.SIGTERM)
	if turns.Load() != 2 {
		t.Fatal("settled run replayed")
	}
}
