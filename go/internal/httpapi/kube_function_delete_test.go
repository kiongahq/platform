package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
)

// The gateway deletes only the revision whose ownership it checked. If the
// object changed in between, Kubernetes answers 409 and the registry entry
// must survive so the owner keeps control of the name. The fake dynamic
// client drops DeleteOptions, so this test serves the Kubernetes API over
// HTTP and reads the preconditions the real client sends.
func TestKubernetesFunctionDeleteUsesPreconditionsAndKeepsRecordOnConflict(t *testing.T) {
	h := newKubeHarness(t)
	project := createTestProject(t, h.server)
	if deployed := h.do(t, http.MethodPost, "/api/v1/functions", `{"project_id":"`+project+`","name":"guarded-fn","image":"registry/owner:1"}`); deployed.Code != http.StatusAccepted {
		t.Fatalf("deploy: %d %s", deployed.Code, deployed.Body.String())
	}
	live := h.object(t, functionsGVR, "guarded-fn")
	live.SetUID("uid-guarded")
	live.SetResourceVersion("7")
	object, err := json.Marshal(live.Object)
	if err != nil {
		t.Fatal(err)
	}
	path := "/apis/" + functionsGVR.Group + "/" + functionsGVR.Version + "/namespaces/" + testNamespace + "/" + functionsGVR.Resource + "/guarded-fn"
	var mu sync.Mutex
	var deleteBody []byte
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == path && r.Method == http.MethodGet:
			_, _ = w.Write(object)
		case r.URL.Path == path && r.Method == http.MethodDelete:
			mu.Lock()
			deleteBody, _ = io.ReadAll(r.Body)
			mu.Unlock()
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Conflict","code":409,"message":"Precondition failed: UID in precondition: uid-guarded, UID in object meta: uid-replaced"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	client, err := dynamic.NewForConfig(&rest.Config{Host: api.URL})
	if err != nil {
		t.Fatal(err)
	}
	previous := kubeAccessFactory
	kubeAccessFactory = func() (*kubeAccess, error) {
		return &kubeAccess{dynamic: client, core: h.core, namespace: testNamespace}, nil
	}
	defer func() { kubeAccessFactory = previous }()

	res := h.do(t, http.MethodDelete, "/api/v1/functions/guarded-fn", "")
	if res.Code != http.StatusConflict || jsonBody(t, res)["message"] != "workload name unavailable" {
		t.Fatalf("want 409 workload name unavailable, got %d %s", res.Code, res.Body.String())
	}
	if strings.Contains(res.Body.String(), "uid-replaced") || strings.Contains(res.Body.String(), "Precondition") {
		t.Fatalf("the Kubernetes error reached the caller: %s", res.Body.String())
	}
	mu.Lock()
	var options metav1.DeleteOptions
	err = json.Unmarshal(deleteBody, &options)
	mu.Unlock()
	if err != nil || options.Preconditions == nil || options.Preconditions.UID == nil || options.Preconditions.ResourceVersion == nil ||
		*options.Preconditions.UID != "uid-guarded" || *options.Preconditions.ResourceVersion != "7" {
		t.Fatalf("delete did not carry the checked UID and resourceVersion: %s", deleteBody)
	}
	kubeAccessFactory = previous
	listed := h.do(t, http.MethodGet, "/api/v1/functions", "")
	if !strings.Contains(listed.Body.String(), `"guarded-fn"`) {
		t.Fatalf("the registry entry was removed after a conflicting delete: %s", listed.Body.String())
	}
}
