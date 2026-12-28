package httpapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"testing/iotest"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	clienttesting "k8s.io/client-go/testing"

	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
	kiongav1 "github.com/kiongahq/platform/pkg/kube/v1alpha1"
)

const (
	gitToken    = "tok-very-secret-value"
	imageDigest = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

// imageRepo lets a test act in the middle of a request, or lose the store.
type imageRepo struct {
	*store.Store
	onModels func()
	broken   bool
}

func (r *imageRepo) Models() []api.Model {
	if act := r.onModels; act != nil {
		r.onModels = nil
		act()
	}
	return r.Store.Models()
}

func (r *imageRepo) GetDocument(kind, id string) (json.RawMessage, error) {
	if r.broken && kind == store.ImageKind {
		return nil, errors.New("connection lost")
	}
	return r.Store.GetDocument(kind, id)
}

func (r *imageRepo) UpdateDocument(kind, id string, change func(json.RawMessage) (any, error), action, actor string) (json.RawMessage, error) {
	if r.broken && kind == store.ImageKind {
		return nil, errors.New("connection lost")
	}
	return r.Store.UpdateDocument(kind, id, change, action, actor)
}

type imageHarness struct {
	*kubeHarness
	repo    *imageRepo
	project string
}

func gitTokenSecret(name string, labelled bool, token string) *corev1.Secret {
	secret := workloadSecret(name, labelled)
	secret.Data = map[string][]byte{"token": []byte(token)}
	return secret
}

func newImageHarness(t *testing.T, objects ...runtime.Object) *imageHarness {
	t.Helper()
	t.Setenv("KIONGA_BUILD_REGISTRY", "registry.example.com/kionga/")
	harness := newKubeHarness(t, objects...)
	repo := &imageRepo{Store: store.New()}
	static, _ := fs.Sub(fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("ok")}}, ".")
	harness.server = New(repo, static)
	return &imageHarness{kubeHarness: harness, repo: repo, project: createTestProject(t, harness.server)}
}

// as sends a request as one person.
func (h *imageHarness) as(t *testing.T, who *auth.Principal, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	request := newTestRequest(method, path, strings.NewReader(body))
	request = request.WithContext(auth.WithPrincipal(request.Context(), *who))
	recorder := httptest.NewRecorder()
	h.server.ServeHTTP(recorder, request)
	return recorder
}

// member is a provisioned person with the images service and a compute grant.
func (h *imageHarness) member(t *testing.T, subject, project string, compute api.ComputeGrant, services ...string) *auth.Principal {
	t.Helper()
	services = append(services, "images")
	if _, err := h.repo.UpsertUserAccess(subject, api.UpsertUserAccessRequest{Email: subject + "@example.com", Role: "user", Services: services, ProjectIDs: []string{project}, Compute: compute}, "admin"); err != nil {
		t.Fatal(err)
	}
	return &auth.Principal{Subject: subject, Roles: []string{auth.RoleUser}, Services: services, ProjectIDs: []string{project}, Provisioned: true}
}

func inlineImageBody(project, name string) string {
	return `{"project_id":"` + project + `","name":"` + name + `","inline_dockerfile":"FROM python:3.12-slim\nRUN pip install x\n","build_args":[{"name":"A","value":"1,b=$(id)"}]}`
}

func (h *imageHarness) create(t *testing.T, body string) string {
	t.Helper()
	created := h.do(t, http.MethodPost, "/api/v1/images", body)
	expectStatus(t, created, http.StatusCreated, "create image")
	return "/api/v1/images/" + jsonBody(t, created)["id"].(string)
}

func (h *imageHarness) build(t *testing.T, image string) string {
	t.Helper()
	started := h.do(t, http.MethodPost, image+"/builds", "")
	expectStatus(t, started, http.StatusAccepted, "start build")
	return jsonBody(t, started)["id"].(string)
}

func (h *imageHarness) status(t *testing.T, build, phase string, more map[string]any) {
	t.Helper()
	status := map[string]any{"phase": phase}
	for key, value := range more {
		status[key] = value
	}
	h.setStatus(t, imageBuildsGVR, build, status)
}

func (h *imageHarness) address(name string) string {
	return "registry.example.com/kionga/" + testNamespace + ".images." + h.project + "." + name + "@" + imageDigest
}

// built is an image with one finished build.
func (h *imageHarness) built(t *testing.T, name string) (path, address string) {
	t.Helper()
	path = h.create(t, inlineImageBody(h.project, name))
	h.status(t, h.build(t, path), "Succeeded", map[string]any{"image": h.address(name)})
	return path, h.address(name)
}

func TestImagesAnswerNotConfiguredWithSteps(t *testing.T) {
	routes := [][2]string{{"GET", "/api/v1/images"}, {"POST", "/api/v1/images"}, {"GET", "/api/v1/images/x"}, {"PUT", "/api/v1/images/x"}, {"DELETE", "/api/v1/images/x"}, {"GET", "/api/v1/images/x/builds"}, {"POST", "/api/v1/images/x/builds"}, {"GET", "/api/v1/images/x/builds/b"}, {"POST", "/api/v1/images/x/builds/b/cancel"}, {"GET", "/api/v1/images/x/builds/b/logs"}}
	check := func(server http.Handler, words string) {
		t.Helper()
		for _, route := range routes {
			recorder := httptest.NewRecorder()
			server.ServeHTTP(recorder, newTestRequest(route[0], route[1], strings.NewReader("{}")))
			body := jsonBody(t, recorder)
			steps, _ := body["steps"].([]any)
			message, _ := body["message"].(string)
			if recorder.Code != http.StatusConflict || body["error"] != "not_configured" || len(steps) == 0 || !strings.Contains(message, words) {
				t.Errorf("%v: %d %s", route, recorder.Code, recorder.Body.String())
			}
		}
	}
	t.Setenv("KIONGA_RUNTIME", "compose")
	check(testServer(), "runs on Compose")
	harness := newKubeHarness(t)
	t.Setenv("KIONGA_BUILD_REGISTRY", " ")
	check(harness.server, "KIONGA_BUILD_REGISTRY")
}

func TestImagesOnAnOlderChartAreNotConfigured(t *testing.T) {
	h := newImageHarness(t)
	for _, refused := range []error{
		apierrors.NewNotFound(schema.GroupResource{Group: "kionga.dev", Resource: "kiongaimagebuilds"}, ""),
		apierrors.NewForbidden(schema.GroupResource{Group: "kionga.dev", Resource: "kiongaimagebuilds"}, "", errors.New("at 10.0.0.1")),
	} {
		h.dynamic.PrependReactor("list", "kiongaimagebuilds", func(clienttesting.Action) (bool, runtime.Object, error) { return true, nil, refused })
		recorder := h.do(t, http.MethodGet, "/api/v1/images", "")
		if recorder.Code != http.StatusConflict || jsonBody(t, recorder)["error"] != "not_configured" || strings.Contains(recorder.Body.String(), "10.0.0.1") {
			t.Fatalf("%v: %d %s", refused, recorder.Code, recorder.Body.String())
		}
	}
}

func TestImageIsCreatedBuiltAndReadBack(t *testing.T) {
	h := newImageHarness(t)
	path := h.create(t, inlineImageBody(h.project, "trainer"))
	if list, err := h.dynamic.Resource(imageBuildsGVR).Namespace(testNamespace).List(context.Background(), metav1.ListOptions{}); err != nil || len(list.Items) != 0 {
		t.Fatalf("creating an image builds nothing: %v", err)
	}
	build := h.build(t, path)
	object := h.object(t, imageBuildsGVR, build)
	spec := object.Object["spec"].(map[string]any)
	args := spec["buildArgs"].([]any)[0].(map[string]any)
	if spec["repository"] != h.project+".trainer" || spec["inlineDockerfile"] != "FROM python:3.12-slim\nRUN pip install x\n" || spec["source"] != nil || args["value"] != "1,b=$(id)" || object.GetLabels()["kionga.dev/project"] != h.project {
		t.Fatalf("custom resource: %+v", object.Object)
	}
	if len(build) > 57 {
		t.Fatalf("build name too long for the operator: %s", build)
	}

	active := h.do(t, http.MethodPost, path+"/builds", "")
	if active.Code != http.StatusConflict || jsonBody(t, active)["error"] != "build_active" {
		t.Fatalf("second start: %d %s", active.Code, active.Body.String())
	}
	h.status(t, build, "Running", map[string]any{"startedAt": "2026-01-02T03:04:05Z", "message": "building"})
	running := jsonBody(t, h.do(t, http.MethodGet, path+"/builds/"+build, ""))
	if running["status"] != "running" || running["started_at"] != "2026-01-02T03:04:05Z" || running["message"] != "building" {
		t.Fatalf("running: %v", running)
	}
	// Succeeded without a digest is not a success.
	h.status(t, build, "Succeeded", map[string]any{"image": "registry.example.com/x:latest"})
	if got := jsonBody(t, h.do(t, http.MethodGet, path+"/builds/"+build, "")); got["status"] == "succeeded" || got["image"] != nil {
		t.Fatalf("no digest: %v", got)
	}
	h.status(t, build, "Succeeded", map[string]any{"image": h.address("trainer"), "startedAt": "2026-01-02T03:04:05Z", "completedAt": "2026-01-02T03:06:05Z"})
	list := jsonBody(t, h.do(t, http.MethodGet, "/api/v1/images", ""))
	item := list["items"].([]any)[0].(map[string]any)
	if item["latest_image"] != h.address("trainer") || item["last_build"].(map[string]any)["status"] != "succeeded" || item["kind"] != "dockerfile" || item["inline_dockerfile"] != nil || item["builds"] != nil {
		t.Fatalf("list item: %v", item)
	}

	// The operator's object is gone: the recorded result stays.
	if err := h.dynamic.Resource(imageBuildsGVR).Namespace(testNamespace).Delete(context.Background(), build, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	detail := jsonBody(t, h.do(t, http.MethodGet, path, ""))
	if detail["latest_image"] != h.address("trainer") || detail["builds"].([]any)[0].(map[string]any)["status"] != "succeeded" || detail["inline_dockerfile"] == nil {
		t.Fatalf("detail: %v", detail)
	}
	if again := h.build(t, path); again == build {
		t.Fatal("a build name is used once")
	}
}

func TestImageValidationNamesTheField(t *testing.T) {
	h := newImageHarness(t, gitTokenSecret("platform-key", false, gitToken), gitTokenSecret("broken", true, "a token with spaces"), gitTokenSecret("short", true, "tok-abc"), workloadSecret("empty", true))
	git := func(secret string) string {
		return `{"project_id":"` + h.project + `","name":"private","source":{"git":"https://github.com/acme/x.git"},"git_secret_ref":"` + secret + `"}`
	}
	for body, field := range map[string]string{
		`{}`:                                     "name",
		inlineImageBody("prj-absent", "trainer"): "project_id",
		inlineImageBody(h.project, "x,push=false"):                                                        "name",
		`{"project_id":"` + h.project + `","name":"a","source":{"git":"https://me:pw@github.com/x.git"}}`: "source.git",
		git("absent"):       "git_secret_ref",
		git("platform-key"): "git_secret_ref",
		git("broken"):       "git_secret_ref",
		git("empty"):        "git_secret_ref",
		git("short"):        "git_secret_ref",
	} {
		recorder := h.do(t, http.MethodPost, "/api/v1/images", body)
		if recorder.Code != http.StatusUnprocessableEntity || !strings.Contains(recorder.Body.String(), `"field":"`+field+`"`) || strings.Contains(recorder.Body.String(), gitToken) {
			t.Errorf("%s: %d %s", body, recorder.Code, recorder.Body.String())
		}
	}
	// A platform Secret cannot be told from one that does not exist.
	missing := strings.ReplaceAll(h.do(t, http.MethodPost, "/api/v1/images", git("absent")).Body.String(), "absent", "NAME")
	hidden := strings.ReplaceAll(h.do(t, http.MethodPost, "/api/v1/images", git("platform-key")).Body.String(), "platform-key", "NAME")
	if missing != hidden {
		t.Fatalf("answers differ:\n%s\n%s", missing, hidden)
	}
	if len(store.Images(h.repo)) != 0 {
		t.Fatal("a refused image is not recorded")
	}
	path := h.create(t, inlineImageBody(h.project, "trainer"))
	for _, body := range []string{inlineImageBody(h.project, "other"), inlineImageBody("prj-demo", "trainer")} {
		expectStatus(t, h.do(t, http.MethodPut, path, body), http.StatusUnprocessableEntity, "a new name or project")
	}
	expectStatus(t, h.do(t, http.MethodPost, "/api/v1/images", inlineImageBody(h.project, "trainer")), http.StatusConflict, "same name twice")
	huge := `{"name":"` + strings.Repeat("a", maxImageRequest) + `"}`
	if recorder := h.do(t, http.MethodPost, "/api/v1/images", huge); recorder.Code < 400 || recorder.Code >= 500 {
		t.Fatalf("an unbounded body: %d", recorder.Code)
	}
}

// Somebody without access gets one answer for a hidden image and a missing
// one, on every route.
func TestImagesAreIsolatedByProject(t *testing.T) {
	h := newImageHarness(t)
	path := h.create(t, inlineImageBody(h.project, "trainer"))
	build := h.build(t, path)
	grant := api.ComputeGrant{VCPUs: 8, MemoryGB: 16}
	inside, outside := h.member(t, "alice", h.project, grant), h.member(t, "bob", "prj-other", grant)
	for _, route := range [][3]string{
		{"GET", "", ""}, {"PUT", "", inlineImageBody(h.project, "trainer")}, {"DELETE", "", ""}, {"GET", "/builds", ""}, {"POST", "/builds", ""},
		{"GET", "/builds/" + build, ""}, {"POST", "/builds/" + build + "/cancel", ""}, {"GET", "/builds/" + build + "/logs", ""},
	} {
		hidden := h.as(t, outside, route[0], path+route[1], route[2])
		missing := h.as(t, outside, route[0], "/api/v1/images/absent"+route[1], route[2])
		if hidden.Code != http.StatusNotFound || hidden.Body.String() != missing.Body.String() || hidden.Code != missing.Code {
			t.Errorf("%v: hidden %d %s, missing %d %s", route[:2], hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String())
		}
	}
	if list := jsonBody(t, h.as(t, outside, "GET", "/api/v1/images", "")); list["total"] != float64(0) {
		t.Fatalf("a hidden image is listed: %v", list)
	}
	if list := jsonBody(t, h.as(t, inside, "GET", "/api/v1/images", "")); list["total"] != float64(1) {
		t.Fatalf("a member sees the image: %v", list)
	}
	expectStatus(t, h.as(t, outside, "POST", "/api/v1/images", inlineImageBody(h.project, "other")), http.StatusForbidden, "create in a hidden project")
	if object := h.object(t, imageBuildsGVR, build); object.GetAnnotations()[imageBuildCancelAnnotation] != "" {
		t.Fatal("a stranger cancelled the build")
	}
	if list := jsonBody(t, h.do(t, "GET", "/api/v1/images?project_id=prj-demo", "")); list["total"] != float64(0) {
		t.Fatalf("project filter: %v", list)
	}
}

func TestImageBuildCountsAgainstTheComputeGrant(t *testing.T) {
	h := newImageHarness(t)
	path := h.create(t, inlineImageBody(h.project, "trainer"))
	for subject, grant := range map[string]api.ComputeGrant{"cpu": {VCPUs: 1, MemoryGB: 16}, "memory": {VCPUs: 8, MemoryGB: 2}} {
		refused := h.as(t, h.member(t, subject, h.project, grant), "POST", path+"/builds", "")
		if refused.Code != http.StatusForbidden || jsonBody(t, refused)["error"] != "resource_not_provisioned" {
			t.Errorf("%s: %d %s", subject, refused.Code, refused.Body.String())
		}
	}
	expectStatus(t, h.as(t, h.member(t, "enough", h.project, api.ComputeGrant{VCPUs: 2, MemoryGB: 4}), "POST", path+"/builds", ""), http.StatusAccepted, "a grant that covers a build")
}

func TestPrivateRepositoryTokenStaysInItsSecret(t *testing.T) {
	h := newImageHarness(t, gitTokenSecret("github-read", true, gitToken))
	path := h.create(t, `{"project_id":"`+h.project+`","name":"private","source":{"git":"https://github.com/acme/x.git","ref":"main"},"git_secret_ref":"github-read"}`)
	build := h.build(t, path)
	spec := h.object(t, imageBuildsGVR, build).Object["spec"].(map[string]any)
	if spec["gitSecretRef"].(map[string]any)["name"] != "github-read" || spec["source"].(map[string]any)["ref"] != "main" || spec["inlineDockerfile"] != nil {
		t.Fatalf("spec: %v", spec)
	}
	checked, err := h.core.CoreV1().Secrets(testNamespace).Get(context.Background(), "github-read", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "build-pod", Namespace: testNamespace, Labels: map[string]string{imageBuildLabel: build},
		Annotations: map[string]string{kiongav1.GitSecretVersionAnnotation: kiongav1.GitSecretVersion(checked)}}}
	if _, err := h.core.CoreV1().Pods(testNamespace).Create(context.Background(), pod, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + gitToken))
	previous := openPodLog
	t.Cleanup(func() { openPodLog = previous })
	openPodLog = func(_ context.Context, _ *kubeAccess, name string, options *corev1.PodLogOptions) (io.ReadCloser, error) {
		if name != "build-pod" || options.Container != "buildkit" || *options.TailLines != 50 {
			t.Errorf("log request: %s %+v", name, options)
		}
		return io.NopCloser(strings.NewReader("step 1\necho " + gitToken + "\nAuthorization: basic " + basic + "\nstep 2\n")), nil
	}
	log := h.do(t, http.MethodGet, path+"/builds/"+build+"/logs?tail=50", "")
	expectStatus(t, log, http.StatusOK, "log")
	lines := jsonBody(t, log)["lines"].(string)
	if strings.Contains(lines, gitToken) || strings.Contains(lines, basic) || !strings.Contains(lines, "step 1") || !strings.Contains(lines, "step 2") {
		t.Fatalf("log: %q", lines)
	}
	for _, tail := range []string{"0", "2001", "x"} {
		expectStatus(t, h.do(t, http.MethodGet, path+"/builds/"+build+"/logs?tail="+tail, ""), http.StatusBadRequest, "tail "+tail)
	}
	// A token that cannot be read cannot be removed: no log then.
	h.core.PrependReactor("get", "secrets", func(clienttesting.Action) (bool, runtime.Object, error) { return true, nil, errors.New("timeout") })
	if blind := h.do(t, http.MethodGet, path+"/builds/"+build+"/logs?tail=50", ""); blind.Code != http.StatusBadGateway || strings.Contains(blind.Body.String(), "step 1") {
		t.Fatalf("unredactable log: %d %s", blind.Code, blind.Body.String())
	}
}

// A log is only cleared of the token that the Secret holds now. When the build
// may have had another one, nobody sees the log.
func TestBuildLogIsWithheldWhenItsTokenIsNotKnown(t *testing.T) {
	version := func(uid, revision, token string) *corev1.Secret {
		secret := gitTokenSecret("github-read", true, token)
		secret.UID, secret.ResourceVersion = types.UID(uid), revision
		return secret
	}
	checked := kiongav1.GitSecretVersion(version("one", "7", gitToken))
	previous := openPodLog
	t.Cleanup(func() { openPodLog = previous })
	openPodLog = func(context.Context, *kubeAccess, string, *corev1.PodLogOptions) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader("step 1\necho " + gitToken + "\n")), nil
	}
	for name, test := range map[string]struct {
		now       *corev1.Secret
		annotated string
		shown     bool
	}{
		"unchanged":       {version("one", "7", gitToken), checked, true},
		"rotated":         {version("one", "8", "tok-another-value"), checked, false},
		"replaced":        {version("two", "7", "tok-another-value"), checked, false},
		"gone":            {nil, checked, false},
		"not checked":     {version("one", "7", gitToken), "", false},
		"too short":       {version("one", "7", "tok-abc"), checked, false},
		"no token at all": {version("one", "7", ""), checked, false},
	} {
		h := newImageHarness(t, gitTokenSecret("github-read", true, gitToken))
		path := h.create(t, `{"project_id":"`+h.project+`","name":"private","source":{"git":"https://github.com/acme/x.git"},"git_secret_ref":"github-read"}`)
		build := h.build(t, path)
		secrets, pods := h.core.CoreV1().Secrets(testNamespace), h.core.CoreV1().Pods(testNamespace)
		if err := secrets.Delete(context.Background(), "github-read", metav1.DeleteOptions{}); err != nil {
			t.Fatal(err)
		}
		if test.now != nil {
			if _, err := secrets.Create(context.Background(), test.now, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "build-pod", Namespace: testNamespace, Labels: map[string]string{imageBuildLabel: build}}}
		if test.annotated != "" {
			pod.Annotations = map[string]string{kiongav1.GitSecretVersionAnnotation: test.annotated}
		}
		if _, err := pods.Create(context.Background(), pod, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		recorder := h.do(t, http.MethodGet, path+"/builds/"+build+"/logs", "")
		expectStatus(t, recorder, http.StatusOK, name)
		body := jsonBody(t, recorder)
		message, _ := body["message"].(string)
		if strings.Contains(recorder.Body.String(), gitToken) || strings.Contains(body["lines"].(string), "step 1") != test.shown || strings.Contains(message, "withheld") == test.shown {
			t.Errorf("%s: %s", name, recorder.Body.String())
		}
	}
}

// readFunc is a reader that does something else as well.
type readFunc func([]byte) (int, error)

func (f readFunc) Read(p []byte) (int, error) { return f(p) }

// The build sees a new token as soon as the Secret has it, also while its log
// is being read.
func TestBuildLogIsWithheldWhenItsTokenChangesDuringTheRead(t *testing.T) {
	const replacement = "tok-the-replacement-value"
	secret := gitTokenSecret("github-read", true, gitToken)
	secret.UID, secret.ResourceVersion = "one", "7"
	h := newImageHarness(t, secret)
	path := h.create(t, `{"project_id":"`+h.project+`","name":"private","source":{"git":"https://github.com/acme/x.git"},"git_secret_ref":"github-read"}`)
	build := h.build(t, path)
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "build-pod", Namespace: testNamespace, Labels: map[string]string{imageBuildLabel: build},
		Annotations: map[string]string{kiongav1.GitSecretVersionAnnotation: kiongav1.GitSecretVersion(secret)}}}
	if _, err := h.core.CoreV1().Pods(testNamespace).Create(context.Background(), pod, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	previous := openPodLog
	t.Cleanup(func() { openPodLog = previous })
	rotated := false
	openPodLog = func(context.Context, *kubeAccess, string, *corev1.PodLogOptions) (io.ReadCloser, error) {
		log := strings.NewReader("step 1\necho " + replacement + "\n")
		return io.NopCloser(readFunc(func(p []byte) (int, error) {
			if !rotated {
				rotated = true
				next := secret.DeepCopy()
				next.ResourceVersion, next.Data["token"] = "8", []byte(replacement)
				if _, err := h.core.CoreV1().Secrets(testNamespace).Update(context.Background(), next, metav1.UpdateOptions{}); err != nil {
					t.Error(err)
				}
			}
			return log.Read(p)
		})), nil
	}
	recorder := h.do(t, http.MethodGet, path+"/builds/"+build+"/logs", "")
	expectStatus(t, recorder, http.StatusOK, "log")
	body := jsonBody(t, recorder)
	if message, _ := body["message"].(string); !rotated || body["lines"] != "" || !strings.Contains(message, "withheld") || strings.Contains(recorder.Body.String(), replacement) {
		t.Fatalf("rotated %v: %s", rotated, recorder.Body.String())
	}
}

// Where a log is cut off, the start of a token could be all that is left of it.
func TestLongBuildLogEndsWithAWholeLine(t *testing.T) {
	h := newImageHarness(t)
	path := h.create(t, inlineImageBody(h.project, "trainer"))
	build := h.build(t, path)
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "build-pod", Namespace: testNamespace, Labels: map[string]string{imageBuildLabel: build}}}
	if _, err := h.core.CoreV1().Pods(testNamespace).Create(context.Background(), pod, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	previous := openPodLog
	t.Cleanup(func() { openPodLog = previous })
	whole := "step 1\n" + strings.Repeat("a", maxLogBytes-20) + "\n"
	for name, log := range map[string]io.Reader{
		"too long":      strings.NewReader(whole + "echo " + gitToken + "\nstep 2\n"),
		"stopped early": io.MultiReader(strings.NewReader("step 1\nstep 2\necho tok-very"), iotest.ErrReader(errors.New("connection reset"))),
	} {
		openPodLog = func(context.Context, *kubeAccess, string, *corev1.PodLogOptions) (io.ReadCloser, error) {
			return io.NopCloser(log), nil
		}
		body := jsonBody(t, h.do(t, http.MethodGet, path+"/builds/"+build+"/logs", ""))
		if lines := body["lines"].(string); !strings.HasPrefix(lines, "step 1\n") || !strings.HasSuffix(lines, "\n") || strings.Contains(lines, "tok") || body["message"] == nil {
			t.Errorf("%s: ends in %q, %v", name, lines[max(0, len(lines)-40):], body["message"])
		}
	}
}

func TestMissingBuildLogSaysWhy(t *testing.T) {
	h := newImageHarness(t)
	path := h.create(t, inlineImageBody(h.project, "trainer"))
	build := h.build(t, path)
	message := func() string {
		body := jsonBody(t, h.do(t, http.MethodGet, path+"/builds/"+build+"/logs", ""))
		return body["message"].(string)
	}
	if got := message(); !strings.Contains(got, "not written a log yet") {
		t.Fatalf("waiting: %q", got)
	}
	h.status(t, build, "Failed", map[string]any{"message": "the build ran out of memory; it may use 4 GiB"})
	if got := message(); !strings.Contains(got, "for a day") {
		t.Fatalf("finished: %q", got)
	}
}

func TestCancelAsksTheOperatorAndKeepsAResult(t *testing.T) {
	h := newImageHarness(t)
	path := h.create(t, inlineImageBody(h.project, "trainer"))
	build := h.build(t, path)
	cancel := path + "/builds/" + build + "/cancel"
	accepted := h.do(t, http.MethodPost, cancel, "")
	expectStatus(t, accepted, http.StatusAccepted, "cancel")
	// Only the operator knows whether it stopped.
	if body := jsonBody(t, accepted); body["status"] != "pending" || body["cancel_requested"] != true || h.object(t, imageBuildsGVR, build).GetAnnotations()[imageBuildCancelAnnotation] != "true" {
		t.Fatalf("cancel: %v", body)
	}
	h.status(t, build, "Succeeded", map[string]any{"image": h.address("trainer")})
	late := h.do(t, http.MethodPost, cancel, "")
	if late.Code != http.StatusConflict || jsonBody(t, late)["error"] != "build_finished" {
		t.Fatalf("late cancel: %d %s", late.Code, late.Body.String())
	}
	if got := jsonBody(t, h.do(t, http.MethodGet, path, "")); got["latest_image"] != h.address("trainer") {
		t.Fatalf("the finished build keeps its image: %v", got)
	}
	// A cancel Kubernetes never got is not recorded as asked for.
	build = h.build(t, path)
	h.dynamic.PrependReactor("patch", "kiongaimagebuilds", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("dial tcp 10.0.0.1:6443: refused")
	})
	failed := h.do(t, http.MethodPost, path+"/builds/"+build+"/cancel", "")
	if failed.Code != http.StatusBadGateway || strings.Contains(failed.Body.String(), "10.0.0.1") {
		t.Fatalf("failed cancel: %d %s", failed.Code, failed.Body.String())
	}
	if got := jsonBody(t, h.do(t, http.MethodGet, path+"/builds/"+build, "")); got["cancel_requested"] != nil {
		t.Fatalf("recorded a cancel nobody got: %v", got)
	}
}

func TestStartThatKubernetesRefusesOrLoses(t *testing.T) {
	h := newImageHarness(t)
	path := h.create(t, inlineImageBody(h.project, "trainer"))
	var answer error
	h.dynamic.PrependReactor("create", "kiongaimagebuilds", func(clienttesting.Action) (bool, runtime.Object, error) { return answer != nil, nil, answer })
	answer = apierrors.NewForbidden(schema.GroupResource{Resource: "kiongaimagebuilds"}, "x", errors.New("quota at 10.0.0.1"))
	refused := h.do(t, http.MethodPost, path+"/builds", "")
	if refused.Code != http.StatusBadGateway || strings.Contains(refused.Body.String(), "10.0.0.1") {
		t.Fatalf("refused: %d %s", refused.Code, refused.Body.String())
	}
	latest := func() api.ImageBuild {
		image, err := store.GetImage(h.repo, strings.TrimPrefix(path, "/api/v1/images/"))
		if err != nil {
			t.Fatal(err)
		}
		return image.Builds[0]
	}
	if build := latest(); build.Status != api.ImageBuildFailed || strings.Contains(build.Message, "10.0.0.1") {
		t.Fatalf("a refused build has ended: %+v", build)
	}
	// No answer: it may exist, so the record stays open and the next reads
	// find out.
	answer = errors.New("timeout")
	expectStatus(t, h.do(t, http.MethodPost, path+"/builds", ""), http.StatusBadGateway, "lost")
	if build := latest(); build.Status != api.ImageBuildPending {
		t.Fatalf("a lost start is not a failure yet: %+v", build)
	}
	answer = nil
	expectStatus(t, h.do(t, http.MethodPost, path+"/builds", ""), http.StatusConflict, "start while the first is unknown")
}

func TestBuildWithoutItsResourceEndsAfterAGrace(t *testing.T) {
	now := time.Now().UTC()
	young := observeBuild(api.ImageBuild{ID: "b", Status: api.ImageBuildPending, CreatedAt: now.Add(-time.Minute)}, nil, now)
	old := observeBuild(api.ImageBuild{ID: "b", Status: api.ImageBuildRunning, CreatedAt: now.Add(-time.Hour)}, nil, now)
	done := observeBuild(api.ImageBuild{ID: "b", Status: api.ImageBuildSucceeded, CreatedAt: now.Add(-time.Hour)}, nil, now)
	if young.Status != api.ImageBuildPending || old.Status != api.ImageBuildFailed || !strings.Contains(old.Message, "unknown") || done.Status != api.ImageBuildSucceeded {
		t.Fatalf("young %+v\nold %+v\ndone %+v", young, old, done)
	}
}

// An unreachable cluster says nothing about a build.
func TestUnreadableClusterDoesNotFailBuilds(t *testing.T) {
	h := newImageHarness(t)
	path := h.create(t, inlineImageBody(h.project, "trainer"))
	h.build(t, path)
	h.dynamic.PrependReactor("list", "kiongaimagebuilds", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("dial tcp 10.0.0.1:6443: refused")
	})
	for _, target := range []string{"/api/v1/images", path} {
		recorder := h.do(t, http.MethodGet, target, "")
		if recorder.Code != http.StatusBadGateway || strings.Contains(recorder.Body.String(), "10.0.0.1") {
			t.Fatalf("%s: %d %s", target, recorder.Code, recorder.Body.String())
		}
	}
	if image := store.Images(h.repo)[0]; image.Builds[0].Status != api.ImageBuildPending {
		t.Fatalf("build: %+v", image.Builds[0])
	}
}

func TestImageInUseIsNotDeleted(t *testing.T) {
	h := newImageHarness(t)
	path, address := h.built(t, "trainer")
	expectStatus(t, h.do(t, http.MethodGet, path, ""), http.StatusOK, "read")
	app := `{"name":"billing","project_id":"` + h.project + `","image":"` + address + `","visibility":"public"}`
	expectStatus(t, h.do(t, http.MethodPost, "/api/v1/applications", app), http.StatusCreated, "deploy the image")
	pipeline := `{"project_id":"` + h.project + `","name":"nightly","version":"1","execution_mode":"prefect","jobs":[{"name":"train","kind":"container","image":"` + address + `","command":["true"],"resources":{"cpu":"100m","memory":"64Mi"}}]}`
	expectStatus(t, h.do(t, http.MethodPost, "/api/v1/pipelines/definitions", pipeline), http.StatusCreated, "use it in a pipeline")
	// The registry setting changed since; the image still runs from the old one.
	t.Setenv("KIONGA_BUILD_REGISTRY", "elsewhere.example.com")
	refused := h.do(t, http.MethodDelete, path, "")
	body := jsonBody(t, refused)
	if refused.Code != http.StatusConflict || body["error"] != "image_in_use" || !strings.Contains(body["message"].(string), "application billing, pipeline nightly") {
		t.Fatalf("delete: %d %s", refused.Code, refused.Body.String())
	}
	// Somebody without the applications service learns that it is used, not by what.
	member := h.as(t, h.member(t, "alice", h.project, api.ComputeGrant{VCPUs: 4, MemoryGB: 8}), http.MethodDelete, path, "")
	if member.Code != http.StatusConflict || strings.Contains(member.Body.String(), "billing") || strings.Contains(member.Body.String(), "nightly") || !strings.Contains(member.Body.String(), "do not have access to") {
		t.Fatalf("member: %d %s", member.Code, member.Body.String())
	}
	h.object(t, imageBuildsGVR, store.Images(h.repo)[0].Builds[0].ID)
}

func TestDeletingAnImageStopsItsBuildAndIsAudited(t *testing.T) {
	h := newImageHarness(t)
	path := h.create(t, inlineImageBody(h.project, "trainer"))
	other := h.create(t, inlineImageBody(h.project, "trainer-2"))
	build, kept := h.build(t, path), h.build(t, other)
	expectStatus(t, h.do(t, http.MethodDelete, path, ""), http.StatusNoContent, "delete")
	if _, err := h.dynamic.Resource(imageBuildsGVR).Namespace(testNamespace).Get(context.Background(), build, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("the build goes with its image: %v", err)
	}
	h.object(t, imageBuildsGVR, kept)
	expectStatus(t, h.do(t, http.MethodGet, path, ""), http.StatusNotFound, "read after delete")
	actions := map[string]int{}
	for _, event := range h.repo.Audit() {
		actions[event.Action]++
	}
	if actions["image.created"] != 2 || actions["image.build_started"] != 2 || actions["image.deleted"] != 1 {
		t.Fatalf("audit: %v", actions)
	}
}

// remove deletes the harness's image as another person does.
func (h *imageHarness) remove(t *testing.T, id string) api.Image {
	t.Helper()
	old, err := store.GetImage(h.repo, id)
	if err == nil {
		old, err = store.BeginImageDelete(h.repo, old, "bob")
	}
	if err == nil {
		err = store.DeleteImage(h.repo, old, "bob")
	}
	if err != nil {
		t.Error(err)
	}
	return old
}

// recreate finishes the delete of the harness's image and creates it again, as
// other people can do at any moment. It returns the new image with a build.
func (h *imageHarness) recreate(t *testing.T, id string) api.Image {
	t.Helper()
	old := h.remove(t, id)
	if _, err := store.SaveImage(h.repo, api.ImageRequest{ProjectID: old.ProjectID, Name: old.Name, InlineDockerfile: old.InlineDockerfile}, true, "carol"); err != nil {
		t.Error(err)
	}
	fresh, err := store.StartImageBuild(h.repo, id, old.Name+"-fresh", "carol")
	if err == nil {
		err = h.dynamic.Tracker().Create(imageBuildsGVR, imageBuildObject(fresh, fresh.Builds[0], testNamespace), testNamespace)
	}
	if err != nil {
		t.Error(err)
	}
	return fresh
}

// names lists the builds in the cluster.
func (h *imageHarness) names(t *testing.T) []string {
	t.Helper()
	list, err := h.dynamic.Resource(imageBuildsGVR).Namespace(testNamespace).List(context.Background(), metav1.ListOptions{})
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

// expectOnly fails unless exactly these builds are in the cluster.
func (h *imageHarness) expectOnly(t *testing.T, name string, builds ...string) {
	t.Helper()
	slices.Sort(builds)
	if found := h.names(t); !slices.Equal(found, append([]string{}, builds...)) {
		t.Errorf("%s: %v is in the cluster, want %v", name, found, builds)
	}
}

// The image is deleted while its build is being created, and perhaps created
// again: nothing is left running that nobody can see.
func TestStartRacingADeleteLeavesNoBuild(t *testing.T) {
	for _, again := range []bool{false, true} {
		for name, answer := range map[string]error{"created": nil, "answer lost": errors.New("timeout")} {
			h := newImageHarness(t)
			path := h.create(t, inlineImageBody(h.project, "trainer"))
			id := strings.TrimPrefix(path, "/api/v1/images/")
			var left []string
			h.dynamic.PrependReactor("create", "kiongaimagebuilds", func(action clienttesting.Action) (bool, runtime.Object, error) {
				if again {
					left = []string{h.recreate(t, id).Builds[0].ID}
				} else {
					h.remove(t, id)
				}
				if answer == nil {
					return false, nil, nil
				}
				if err := h.dynamic.Tracker().Create(imageBuildsGVR, action.(clienttesting.CreateAction).GetObject(), testNamespace); err != nil {
					t.Error(err)
				}
				return true, nil, answer
			})
			expectStatus(t, h.do(t, http.MethodPost, path+"/builds", ""), http.StatusNotFound, name)
			h.expectOnly(t, name, left...)
		}
	}
}

// giveUp records what a reader finds when a build is missing for too long.
func (h *imageHarness) giveUp(t *testing.T, id string) {
	t.Helper()
	image, err := store.GetImage(h.repo, id)
	if err == nil {
		_, err = store.RecordImageBuilds(h.repo, id, []api.ImageBuild{observeBuild(image.Builds[0], nil, time.Now().Add(2*imageBuildGrace))})
	}
	if err != nil {
		t.Error(err)
	}
}

// A build that reaches the cluster after it was given up is taken back, since
// the image may have another one by then.
func TestBuildThatArrivesTooLateIsTakenBack(t *testing.T) {
	for name, answer := range map[string]error{"created": nil, "answer lost": errors.New("timeout")} {
		h := newImageHarness(t)
		path := h.create(t, inlineImageBody(h.project, "trainer"))
		late := true
		h.dynamic.PrependReactor("create", "kiongaimagebuilds", func(action clienttesting.Action) (bool, runtime.Object, error) {
			if !late {
				return false, nil, nil
			}
			late = false
			h.giveUp(t, strings.TrimPrefix(path, "/api/v1/images/"))
			if answer == nil {
				return false, nil, nil
			}
			if err := h.dynamic.Tracker().Create(imageBuildsGVR, action.(clienttesting.CreateAction).GetObject(), testNamespace); err != nil {
				t.Error(err)
			}
			return true, nil, answer
		})
		expectStatus(t, h.do(t, http.MethodPost, path+"/builds", ""), http.StatusBadGateway, name)
		h.expectOnly(t, name)
		h.expectOnly(t, name+", next", h.build(t, path))
	}
}

// Somebody looks at the images while a build starts, before it is in the
// cluster, and records what they saw long after the start answered 202.
func TestStartedBuildIsNotGivenUpByAnOlderLook(t *testing.T) {
	h := newImageHarness(t)
	path := h.create(t, inlineImageBody(h.project, "trainer"))
	id := strings.TrimPrefix(path, "/api/v1/images/")
	var before api.Image
	h.dynamic.PrependReactor("create", "kiongaimagebuilds", func(clienttesting.Action) (bool, runtime.Object, error) {
		var err error
		if before, err = store.GetImage(h.repo, id); err != nil {
			t.Error(err)
		}
		return false, nil, nil
	})
	build := h.build(t, path)
	seen := []api.ImageBuild{observeBuild(before.Builds[0], nil, time.Now().Add(2*imageBuildGrace))}
	if !seen[0].Lost() {
		t.Fatalf("the older look saw %+v", seen[0])
	}
	after, err := store.RecordImageBuilds(h.repo, id, seen)
	if err != nil || after.Builds[0].Finished() || !after.Builds[0].Arrived {
		t.Fatalf("%+v, %v", after.Builds, err)
	}
	expectStatus(t, h.do(t, http.MethodPost, path+"/builds", ""), http.StatusConflict, "second start")
	expectStatus(t, h.do(t, http.MethodGet, "/api/v1/images", ""), http.StatusOK, "list")
	h.expectOnly(t, "started", build)

	// A build that arrived and is gone since is still given up.
	if err := h.dynamic.Tracker().Delete(imageBuildsGVR, testNamespace, build); err != nil {
		t.Fatal(err)
	}
	h.giveUp(t, id)
	if image, err := store.GetImage(h.repo, id); err != nil || !image.Builds[0].Lost() {
		t.Errorf("%+v, %v", image.Builds, err)
	}
	h.expectOnly(t, "next", h.build(t, path))
}

// A start whose answer from the cluster was lost learns from the next look that
// the build arrived.
func TestLookRecordsThatABuildArrived(t *testing.T) {
	h := newImageHarness(t)
	path := h.create(t, inlineImageBody(h.project, "trainer"))
	id := strings.TrimPrefix(path, "/api/v1/images/")
	h.dynamic.PrependReactor("create", "kiongaimagebuilds", func(action clienttesting.Action) (bool, runtime.Object, error) {
		if err := h.dynamic.Tracker().Create(imageBuildsGVR, action.(clienttesting.CreateAction).GetObject(), testNamespace); err != nil {
			t.Error(err)
		}
		return true, nil, errors.New("timeout")
	})
	expectStatus(t, h.do(t, http.MethodPost, path+"/builds", ""), http.StatusBadGateway, "start")
	before, err := store.GetImage(h.repo, id)
	if err != nil || before.Builds[0].Arrived {
		t.Fatalf("%+v, %v", before.Builds, err)
	}
	expectStatus(t, h.do(t, http.MethodGet, path, ""), http.StatusOK, "look")
	seen := observeBuild(before.Builds[0], nil, time.Now().Add(2*imageBuildGrace))
	if after, err := store.RecordImageBuilds(h.repo, id, []api.ImageBuild{seen}); err != nil || after.Builds[0].Finished() || !after.Builds[0].Arrived {
		t.Errorf("%+v, %v", after.Builds, err)
	}
}

// A start that cannot read its record does not say that all is well. What it
// leaves behind goes with the next look at the images.
func TestStartWithoutItsRecordIsCleanedUpLater(t *testing.T) {
	h := newImageHarness(t)
	path := h.create(t, inlineImageBody(h.project, "trainer"))
	h.dynamic.PrependReactor("create", "kiongaimagebuilds", func(clienttesting.Action) (bool, runtime.Object, error) {
		h.remove(t, strings.TrimPrefix(path, "/api/v1/images/"))
		h.repo.broken = true
		return false, nil, nil
	})
	expectStatus(t, h.do(t, http.MethodPost, path+"/builds", ""), http.StatusServiceUnavailable, "start")
	left := h.names(t)
	if len(left) != 1 {
		t.Fatalf("in the cluster: %v", left)
	}
	expectStatus(t, h.do(t, http.MethodGet, "/api/v1/images", ""), http.StatusOK, "list without the store")
	h.expectOnly(t, "nobody knows whether it has a record", left...)
	h.repo.broken = false
	expectStatus(t, h.do(t, http.MethodGet, "/api/v1/images", ""), http.StatusOK, "list")
	h.expectOnly(t, "without a record")
}

// Looking at the images, and starting a build, remove the builds that no
// record accounts for, and no others.
func TestStrayBuildsAreRemoved(t *testing.T) {
	for _, by := range []string{"list", "list of another project", "start"} {
		h := newImageHarness(t)
		path := h.create(t, inlineImageBody(h.project, "trainer"))
		id := strings.TrimPrefix(path, "/api/v1/images/")
		h.build(t, path)
		h.giveUp(t, id)
		image, err := store.GetImage(h.repo, id)
		if err != nil {
			t.Fatal(err)
		}
		if err := h.dynamic.Tracker().Create(imageBuildsGVR, imageBuildObject(image, api.ImageBuild{ID: "trainer-forgotten"}, testNamespace), testNamespace); err != nil {
			t.Fatal(err)
		}
		other := h.build(t, h.create(t, inlineImageBody(h.project, "other")))
		switch by {
		case "list":
			expectStatus(t, h.do(t, http.MethodGet, "/api/v1/images", ""), http.StatusOK, by)
			h.expectOnly(t, by, other)
		case "list of another project":
			expectStatus(t, h.as(t, h.member(t, "eve", "prj-other", api.ComputeGrant{}), http.MethodGet, "/api/v1/images", ""), http.StatusOK, by)
			h.expectOnly(t, by, other)
		case "start":
			h.expectOnly(t, by, other, h.build(t, path))
		}
	}
}

// A build that started after the records were read is not a stray one.
func TestBuildThatIsNewerThanTheRecordsStays(t *testing.T) {
	h := newImageHarness(t)
	path := h.create(t, inlineImageBody(h.project, "trainer"))
	var fresh string
	h.dynamic.PrependReactor("list", "kiongaimagebuilds", func(clienttesting.Action) (bool, runtime.Object, error) {
		if fresh == "" {
			fresh = h.recreate(t, strings.TrimPrefix(path, "/api/v1/images/")).Builds[0].ID
		}
		return false, nil, nil
	})
	expectStatus(t, h.do(t, http.MethodGet, "/api/v1/images", ""), http.StatusOK, "list")
	h.expectOnly(t, "newer", fresh)
}

// Two people delete an image, and it is created again before the slower one is
// done. That delete leaves the new image and its build alone.
func TestSlowDeleteLeavesANewImageOfThatNameAlone(t *testing.T) {
	for _, moment := range []string{"check", "list", "delete"} { // what the slower delete is about to do
		h := newImageHarness(t)
		path := h.create(t, inlineImageBody(h.project, "trainer"))
		h.build(t, path)
		var fresh api.Image
		if moment == "check" {
			h.repo.onModels = func() { fresh = h.recreate(t, strings.TrimPrefix(path, "/api/v1/images/")) }
		}
		h.dynamic.PrependReactor(moment, "kiongaimagebuilds", func(action clienttesting.Action) (bool, runtime.Object, error) {
			if fresh.ID == "" {
				fresh = h.recreate(t, strings.TrimPrefix(path, "/api/v1/images/"))
			}
			return false, nil, nil
		})
		expectStatus(t, h.do(t, http.MethodDelete, path, ""), http.StatusNoContent, moment)
		current, err := store.GetImage(h.repo, fresh.ID)
		if err != nil || !store.SameImage(current, fresh) || current.Deleting || len(current.Builds) != 1 {
			t.Errorf("%s: the new image: %+v %v", moment, current, err)
		}
		if _, err := h.dynamic.Resource(imageBuildsGVR).Namespace(testNamespace).Get(context.Background(), fresh.Builds[0].ID, metav1.GetOptions{}); err != nil {
			t.Errorf("%s: the new image's build: %v", moment, err)
		}
	}
}

// Both deletes of one image succeed, also when the other one is done first.
func TestDeleteOfAnImageThatIsJustGoneSucceeds(t *testing.T) {
	h := newImageHarness(t)
	path := h.create(t, inlineImageBody(h.project, "trainer"))
	h.dynamic.PrependReactor("list", "kiongaimagebuilds", func(clienttesting.Action) (bool, runtime.Object, error) {
		old, err := store.GetImage(h.repo, strings.TrimPrefix(path, "/api/v1/images/"))
		if err == nil {
			err = store.DeleteImage(h.repo, old, "bob")
		}
		if err != nil {
			t.Error(err)
		}
		return false, nil, nil
	})
	expectStatus(t, h.do(t, http.MethodDelete, path, ""), http.StatusNoContent, "delete")
}

// A delete has listed the builds, and removes the record only after the new
// build looked at it: the mark tells the start to take its build back.
func TestStartDuringADeleteLeavesNoBuild(t *testing.T) {
	for name, answer := range map[string]error{"created": nil, "answer lost": errors.New("timeout")} {
		h := newImageHarness(t)
		path := h.create(t, inlineImageBody(h.project, "trainer"))
		h.dynamic.PrependReactor("create", "kiongaimagebuilds", func(action clienttesting.Action) (bool, runtime.Object, error) {
			image, err := store.GetImage(h.repo, strings.TrimPrefix(path, "/api/v1/images/"))
			if err == nil {
				_, err = store.BeginImageDelete(h.repo, image, "bob")
			}
			if err != nil {
				t.Error(err)
			}
			if answer == nil {
				return false, nil, nil
			}
			object := action.(clienttesting.CreateAction).GetObject()
			if err := h.dynamic.Tracker().Create(imageBuildsGVR, object, testNamespace); err != nil {
				t.Error(err)
			}
			return true, nil, answer
		})
		expectStatus(t, h.do(t, http.MethodPost, path+"/builds", ""), http.StatusNotFound, name)
		list, err := h.dynamic.Resource(imageBuildsGVR).Namespace(testNamespace).List(context.Background(), metav1.ListOptions{})
		if err != nil || len(list.Items) != 0 {
			t.Fatalf("%s: left behind: %v %v", name, list, err)
		}
	}
}

func TestDeleteThatFailsHalfwayGoesOn(t *testing.T) {
	h := newImageHarness(t)
	path := h.create(t, inlineImageBody(h.project, "trainer"))
	build := h.build(t, path)
	fail := true
	h.dynamic.PrependReactor("delete", "kiongaimagebuilds", func(clienttesting.Action) (bool, runtime.Object, error) { return fail, nil, errors.New("timeout") })
	expectStatus(t, h.do(t, http.MethodDelete, path, ""), http.StatusBadGateway, "delete")
	if got := jsonBody(t, h.do(t, http.MethodGet, path, "")); got["deleting"] != true {
		t.Fatalf("the image says so: %v", got)
	}
	refused := h.do(t, http.MethodPost, path+"/builds", "")
	if refused.Code != http.StatusConflict || jsonBody(t, refused)["error"] != "image_deleting" {
		t.Fatalf("start: %d %s", refused.Code, refused.Body.String())
	}
	fail = false
	expectStatus(t, h.do(t, http.MethodDelete, path, ""), http.StatusNoContent, "delete again")
	if _, err := h.dynamic.Resource(imageBuildsGVR).Namespace(testNamespace).Get(context.Background(), build, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("the build goes with its image: %v", err)
	}
	expectStatus(t, h.do(t, http.MethodGet, path, ""), http.StatusNotFound, "read after delete")
}

// A custom resource that carries another image's labels says nothing about
// this one.
func TestBuildStatusOfAnotherImageIsIgnored(t *testing.T) {
	h := newImageHarness(t)
	path := h.create(t, inlineImageBody(h.project, "trainer"))
	build := h.build(t, path)
	h.status(t, build, "Succeeded", map[string]any{"image": "evil.example.com/x@" + imageDigest})
	object := h.object(t, imageBuildsGVR, build)
	labels := object.GetLabels()
	labels["kionga.dev/project"] = "prj-other"
	object.SetLabels(labels)
	if _, err := h.dynamic.Resource(imageBuildsGVR).Namespace(testNamespace).Update(context.Background(), object, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := jsonBody(t, h.do(t, http.MethodGet, path, "")); got["latest_image"] != nil {
		t.Fatalf("took another project's result: %v", got)
	}
}

func TestImageRoutesAreDocumented(t *testing.T) {
	for path, methods := range map[string][]string{
		"/api/v1/images": {"get", "post"}, "/api/v1/images/{id}": {"get", "put", "delete"}, "/api/v1/images/{id}/builds": {"get", "post"},
		"/api/v1/images/{id}/builds/{build}": {"get"}, "/api/v1/images/{id}/builds/{build}/cancel": {"post"}, "/api/v1/images/{id}/builds/{build}/logs": {"get"},
	} {
		entry, _ := openapiPaths[path].(map[string]any)
		for _, method := range methods {
			if entry[method] == nil {
				t.Errorf("%s %s has no OpenAPI entry", method, path)
			}
		}
	}
}
