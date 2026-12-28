package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kiongahq/platform/pkg/api"
)

// Provider failures must not hand callers internal URLs or system API bodies.
// A caller's own function output stays visible on invoke.
func TestFunctionProviderErrorsStayGeneric(t *testing.T) {
	f := newIAMFixture(t)
	f.provision("root", "admin", nil)
	t.Setenv("KIONGA_RUNTIME", "compose")
	const internal = "http://gateway.openfaas.internal:8080 secret-namespace"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/system/functions" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`[]`))
		case r.URL.Path == "/function/old-gateway":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("Can't reach service for: old-gateway.openfaas-fn."))
		case r.URL.Path == "/function/gone":
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte("Can't reach service for: gone.openfaas-fn"))
		case strings.HasPrefix(r.URL.Path, "/function/"):
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("model weights missing"))
		default:
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(internal))
		}
	}))
	defer upstream.Close()
	t.Setenv("OPENFAAS_URL", upstream.URL)

	deploy := f.admin("POST", "/api/v1/functions", `{"project_id":"`+f.p1+`","name":"leaky","image":"registry/fn:1"}`)
	expectStatus(t, deploy, http.StatusBadGateway, "deploy failure")
	if strings.Contains(deploy.Body.String(), "secret-namespace") || strings.Contains(deploy.Body.String(), upstream.URL) {
		t.Fatalf("deploy leaked provider details: %s", deploy.Body.String())
	}
	if !strings.Contains(deploy.Body.String(), "HTTP 500") {
		t.Fatalf("deploy should keep the status code: %s", deploy.Body.String())
	}

	if _, err := f.repo.UpsertFunction(api.DeployFunctionRequest{Name: "mine", ProjectID: f.p1, Image: "a:1"}, "root", "root"); err != nil {
		t.Fatal(err)
	}
	invoke := f.admin("POST", "/api/v1/functions/mine/invoke", `{}`)
	expectStatus(t, invoke, http.StatusBadGateway, "invoke failure")
	if !strings.Contains(invoke.Body.String(), "model weights missing") {
		t.Fatalf("invoke should show the caller's own function output: %s", invoke.Body.String())
	}
	if _, err := f.repo.UpsertFunction(api.DeployFunctionRequest{Name: "gone", ProjectID: f.p1, Image: "a:1"}, "root", "root"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.repo.UpsertFunction(api.DeployFunctionRequest{Name: "old-gateway", ProjectID: f.p1, Image: "a:1"}, "root", "root"); err != nil {
		t.Fatal(err)
	}
	if old := f.admin("POST", "/api/v1/functions/old-gateway/invoke", `{}`); strings.Contains(old.Body.String(), "openfaas-fn") {
		t.Fatalf("an older gateway's 500 answer reached the caller: %s", old.Body.String())
	}
	gateway := f.admin("POST", "/api/v1/functions/gone/invoke", `{}`)
	if gateway.Code != http.StatusBadGateway || strings.Contains(gateway.Body.String(), "openfaas-fn") || !strings.Contains(gateway.Body.String(), "HTTP 502") {
		t.Fatalf("a gateway answer must not reach the caller: %d %s", gateway.Code, gateway.Body.String())
	}
	expectStatus(t, f.admin("DELETE", "/api/v1/functions/mine", ""), http.StatusBadGateway, "delete failure")

	upstream.Close()
	for _, res := range []*httptest.ResponseRecorder{
		f.admin("GET", "/api/v1/functions", ""),
		f.admin("POST", "/api/v1/functions/mine/invoke", `{}`),
		f.admin("POST", "/api/v1/functions/mine/invoke-async", `{}`),
	} {
		if res.Code != http.StatusBadGateway || strings.Contains(res.Body.String(), upstream.URL) || strings.Contains(res.Body.String(), "dial tcp") {
			t.Fatalf("transport failure leaked or was not a 502: %d %s", res.Code, res.Body.String())
		}
	}
}

// A request for a project that does not exist must fail before the provider
// creates a workload the registry could never record.
func TestFunctionDeployChecksTheProjectBeforeCreatingWorkloads(t *testing.T) {
	f := newIAMFixture(t)
	f.provision("root", "admin", nil)
	t.Setenv("KIONGA_RUNTIME", "compose")
	writes := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writes++
		}
		_, _ = w.Write([]byte(`[]`))
	}))
	defer upstream.Close()
	t.Setenv("OPENFAAS_URL", upstream.URL)
	expectStatus(t, f.admin("POST", "/api/v1/functions", `{"project_id":"prj-missing","name":"stray","image":"registry/fn:1"}`), http.StatusNotFound, "missing project")
	if writes != 0 {
		t.Fatalf("the provider received %d writes for a missing project", writes)
	}
	expectStatus(t, f.admin("POST", "/api/v1/functions", `{"project_id":"`+f.p1+`","name":"stray","image":"registry/fn:1"}`), http.StatusAccepted, "existing project")
}

func TestKubernetesFunctionTransportErrorsStayGeneric(t *testing.T) {
	h := newKubeHarness(t)
	project := createTestProject(t, h.server)
	if deployed := h.do(t, http.MethodPost, "/api/v1/functions", `{"project_id":"`+project+`","name":"cold-fn","image":"registry/fn:1"}`); deployed.Code != http.StatusAccepted {
		t.Fatalf("deploy: %d %s", deployed.Code, deployed.Body.String())
	}
	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close()
	t.Setenv("KIONGA_KEDA_INTERCEPTOR_URL", dead.URL)
	res := h.do(t, http.MethodPost, "/api/v1/functions/cold-fn/invoke", `{}`)
	if res.Code != http.StatusBadGateway || strings.Contains(res.Body.String(), dead.URL) || strings.Contains(res.Body.String(), "dial tcp") {
		t.Fatalf("interceptor details reached the caller: %d %s", res.Code, res.Body.String())
	}
}

// A pipeline step's deadline replaces the Kubernetes invoke client's limit;
// a request without one keeps the limit.
func TestKubernetesFunctionInvokeHonorsTheCallersDeadline(t *testing.T) {
	h := newKubeHarness(t)
	project := createTestProject(t, h.server)
	if deployed := h.do(t, http.MethodPost, "/api/v1/functions", `{"project_id":"`+project+`","name":"slow-fn","image":"registry/fn:1"}`); deployed.Code != http.StatusAccepted {
		t.Fatalf("deploy: %d %s", deployed.Code, deployed.Body.String())
	}
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(300 * time.Millisecond):
		case <-r.Context().Done():
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer slow.Close()
	t.Setenv("KIONGA_KEDA_INTERCEPTOR_URL", slow.URL)
	previous := functionHTTPClient
	functionHTTPClient = &http.Client{Timeout: 100 * time.Millisecond}
	defer func() { functionHTTPClient = previous }()
	runtime, _ := (&Server{}).functionRuntime(project)
	if runtime == nil {
		t.Fatal("no Kubernetes function runtime")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := runtime.Invoke(ctx, "slow-fn", []byte(`{}`)); err != nil {
		t.Fatalf("a call within its own deadline was cut by the client limit: %v", err)
	}
	if _, err := runtime.Invoke(context.Background(), "slow-fn", []byte(`{}`)); err == nil {
		t.Fatal("a call without a deadline must keep the client limit")
	}
}
