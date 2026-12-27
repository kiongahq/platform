package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/policy"
	"github.com/kiongahq/platform/internal/store"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
)

// Workspace upstreams are configured by the operator, never by a browser URL.
// Hosted users require a separate upstream per subject; a shared Compose
// workspace is available only to the local development administrator.
type workspaceDestination struct {
	*url.URL
	// token is the proxy login credential (JUPYTER_TOKEN/PASSWORD) only.
	token string
	// jobToken authorizes scaffold jobs on a discovered workspace's sidecar
	// (the job-token key); empty until the operator has generated it.
	jobToken string
	name     string
}

type edgeContextKey struct{}

// ideSessionKey caches one backend session per destination and credential, so
// a rotated password never reuses a session opened with the old one.
type ideSessionKey struct{ target, password string }

var ideSessions = struct {
	sync.Mutex
	values map[ideSessionKey]struct {
		cookie  string
		expires time.Time
	}
}{values: make(map[ideSessionKey]struct {
	cookie  string
	expires time.Time
})}

func ideSession(ctx context.Context, target *workspaceDestination) (string, error) {
	if target.token == "" {
		return "", nil
	}
	key := ideSessionKey{target: target.String(), password: target.token}
	ideSessions.Lock()
	cached := ideSessions.values[key]
	ideSessions.Unlock()
	if time.Now().Before(cached.expires) {
		return cached.cookie, nil
	}
	request, _ := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(target.String(), "/")+"/login", strings.NewReader(url.Values{"password": {target.token}}.Encode())) // #nosec G704 -- upstream is operator config or KiongaWorkspace discovery, validated by workspaceTarget
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	client := &http.Client{Timeout: 3 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request) // #nosec G704 -- upstream is operator config or KiongaWorkspace discovery, validated by workspaceTarget
	if err != nil {
		return "", fmt.Errorf("IDE sign-in is unavailable")
	}
	defer response.Body.Close()
	if response.StatusCode != 302 && response.StatusCode != 303 {
		return "", fmt.Errorf("IDE rejected its provisioned credential")
	}
	cookie := ""
	for _, c := range response.Cookies() {
		if c.Value != "" {
			if cookie != "" {
				cookie += "; "
			}
			cookie += c.Name + "=" + c.Value
		}
	}
	if cookie == "" {
		return "", fmt.Errorf("IDE did not establish a session")
	}
	ideSessions.Lock()
	for old, c := range ideSessions.values {
		if time.Now().After(c.expires) {
			delete(ideSessions.values, old)
		}
	}
	ideSessions.values[key] = struct {
		cookie  string
		expires time.Time
	}{cookie, time.Now().Add(15 * time.Minute)}
	ideSessions.Unlock()
	return cookie, nil
}

func workspaceTarget(kind string, r *http.Request) (*workspaceDestination, error) {
	if os.Getenv("KIONGA_ENVIRONMENT") == "production" && os.Getenv("KIONGA_TRUSTED_WORKSPACE_PROXY") != "true" && os.Getenv("KIONGA_WORKSPACE_BASE_DOMAIN") == "" {
		return nil, workspaceWithoutIsolation(r)
	}
	key := map[string]string{"workbench": "KIONGA_JUPYTER_UPSTREAM", "ide": "KIONGA_IDE_UPSTREAM", "langflow": "KIONGA_LANGFLOW_UPSTREAM"}[kind]
	if key == "" {
		return nil, fmt.Errorf("Unknown workspace")
	}
	if namespace := os.Getenv("KIONGA_WORKSPACE_NAMESPACE"); namespace != "" {
		config, err := rest.InClusterConfig()
		if err != nil {
			return nil, fmt.Errorf("Workspace discovery is unavailable")
		}
		config.Timeout = 3 * time.Second
		client, err := dynamic.NewForConfig(config)
		if err != nil {
			return nil, fmt.Errorf("Workspace discovery is unavailable")
		}
		selected, _ := r.Context().Value(edgeWorkspaceNameKey{}).(string)
		return discoverWorkspaceNamed(r.Context(), client, namespace, principal(r).Subject, kind, selected)
	}
	raw := os.Getenv(key)
	if raw == "" {
		return nil, workspaceWithoutUpstream(r, kind, key)
	}
	p := principal(r)
	if strings.Contains(raw, "{subject}") {
		raw = strings.ReplaceAll(raw, "{subject}", fmt.Sprintf("%x", sha256.Sum256([]byte(p.Subject))))
	} else if !localBootstrapAdmin(p) {
		return nil, fmt.Errorf("A personal workspace must be provisioned for this account")
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("The workspace address is invalid; contact your administrator")
	}
	token := os.Getenv("KIONGA_JUPYTER_TOKEN")
	if kind == "ide" {
		token = os.Getenv("KIONGA_IDE_PASSWORD")
	}
	if kind == "langflow" {
		token = ""
	}
	return &workspaceDestination{URL: u, token: token}, nil
}

func discoverWorkspace(ctx context.Context, client dynamic.Interface, namespace, subject, kind string) (*workspaceDestination, error) {
	return discoverWorkspaceNamed(ctx, client, namespace, subject, kind, "")
}

func discoverWorkspaceNamed(ctx context.Context, client dynamic.Interface, namespace, subject, kind, selected string) (*workspaceDestination, error) {
	gvr := schema.GroupVersionResource{Group: "kionga.dev", Version: "v1alpha1", Resource: "kiongaworkspaces"}
	list, err := client.Resource(gvr).Namespace(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("Workspace discovery is unavailable; contact your administrator")
	}
	match, ambiguous := matchWorkspace(list.Items, subject, kind, selected)
	if ambiguous {
		return nil, fmt.Errorf("Multiple workspaces are assigned to this identity; contact your administrator")
	}
	if match == nil {
		return nil, fmt.Errorf("Your workspace is still being provisioned")
	}
	disabled, _, _ := unstructured.NestedBool(match.Object, "spec", "disabled")
	if disabled {
		return nil, fmt.Errorf("Your workspace has been suspended")
	}
	services, _, _ := unstructured.NestedStringSlice(match.Object, "spec", "services")
	assigned := false
	for _, service := range services {
		if service == kind {
			assigned = true
		}
	}
	if !assigned {
		return nil, fmt.Errorf("This tool has not been provisioned in your workspace")
	}
	secret, err := client.Resource(schema.GroupVersionResource{Version: "v1", Resource: "secrets"}).Namespace(namespace).Get(ctx, match.GetName()+"-auth", metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("Your workspace credentials are not ready")
	}
	encoded, _, _ := unstructured.NestedString(secret.Object, "data", "token")
	token, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(token) == 0 {
		return nil, fmt.Errorf("Your workspace credentials are invalid")
	}
	port := map[string]string{"workbench": "8888", "ide": "8080", "langflow": "7860"}[kind]
	if port == "" {
		return nil, fmt.Errorf("Unknown workspace")
	}
	jobToken := ""
	if encodedJob, _, _ := unstructured.NestedString(secret.Object, "data", "job-token"); encodedJob != "" {
		if decoded, decodeErr := base64.StdEncoding.DecodeString(encodedJob); decodeErr == nil {
			jobToken = string(decoded)
		}
	}
	target, _ := url.Parse("http://" + match.GetName() + "." + namespace + ".svc:" + port)
	return &workspaceDestination{URL: target, token: string(token), jobToken: jobToken, name: match.GetName()}, nil
}

// matchWorkspace picks the one KiongaWorkspace owned by subject that serves
// kind (and carries the selected name when one is given). ambiguous reports
// more than one candidate; the caller must refuse to guess.
func matchWorkspace(items []unstructured.Unstructured, subject, kind, selected string) (match *unstructured.Unstructured, ambiguous bool) {
	for i := range items {
		item := &items[i]
		owner, _, _ := unstructured.NestedString(item.Object, "spec", "subject")
		if owner != subject {
			continue
		}
		services, _, _ := unstructured.NestedStringSlice(item.Object, "spec", "services")
		if !slices.Contains(services, kind) || (selected != "" && item.GetName() != selected) {
			continue
		}
		if match != nil {
			return nil, true
		}
		match = item
	}
	return match, false
}

func (s *Server) projectOptions(w http.ResponseWriter, r *http.Request) {
	// Minimal metadata for projects this identity works in: assigned ones
	// (the selector serves every service, not only "projects"), plus
	// projects a policy grants project:Read on, minus explicit denies.
	items := []map[string]string{}
	assigned := allowedProjectIDs(s.store, principal(r))
	a := s.authorizerFor(r)
	for _, p := range s.store.Projects() {
		if restricted := principal(r).WorkspaceProjectID; restricted != "" && (p.ID != restricted || !projectAllowed(s.store, principal(r), p.ID)) {
			continue
		}
		decision := a.check(policy.ProjectRead, policy.ProjectResource(p.ID))
		explicitDeny := !decision.Allowed && decision.DecidedBy != policy.DefaultDeny && decision.DecidedBy != "coarse-gate"
		if explicitDeny || !(decision.Allowed || assigned == nil || assigned[p.ID]) {
			continue
		}
		items = append(items, map[string]string{"id": p.ID, "name": p.Name, "namespace": p.Namespace})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// Workspace readiness states. The console shows the message verbatim; the
// state lets it pick the right next step without parsing prose.
const (
	workspaceReady     = "ready"
	workspaceOffline   = "offline"
	workspaceForbidden = "forbidden"
	// workspaceNotConfigured: nobody has set the workspace up on this install.
	// workspaceUnavailable: it is set up, but not usable by this person now.
	workspaceNotConfigured = "not_configured"
	workspaceUnavailable   = "unavailable"
	workspaceUnauthorized  = "unauthorized"
	workspaceMisrouted     = "misrouted"
	workspaceStarting      = "starting"
)

// classifyWorkspaceProbe explains a non-2xx readiness probe. A 404 on the
// prefixed Jupyter API almost always means the running image predates the
// base_url the gateway proxies to, so it re-probes the unprefixed API to
// confirm before saying so.
func classifyWorkspaceProbe(ctx context.Context, client *http.Client, kind string, target *workspaceDestination, status int) (string, string) {
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden || (status >= 300 && status < 400):
		if kind == "workbench" {
			return workspaceUnauthorized, "Jupyter rejected the gateway token. JUPYTER_TOKEN in the workspace and KIONGA_JUPYTER_TOKEN in the gateway must match; restart both after changing them."
		}
		return workspaceUnauthorized, "The IDE rejected the gateway credentials. KIONGA_IDE_PASSWORD must match the IDE password, or set KIONGA_IDE_AUTH_MODE=none for local use."
	case status == http.StatusNotFound && kind == "workbench":
		root := strings.TrimRight(target.String(), "/") + "/api"
		request, _ := http.NewRequestWithContext(ctx, http.MethodGet, root, nil) // #nosec G704 -- upstream is operator config or KiongaWorkspace discovery, validated by workspaceTarget
		request.Header.Set("Authorization", "token "+target.token)
		if response, err := client.Do(request); err == nil { // #nosec G704 -- upstream is operator config or KiongaWorkspace discovery, validated by workspaceTarget
			response.Body.Close()
			if response.StatusCode < 500 && response.StatusCode != http.StatusNotFound {
				return workspaceMisrouted, "Jupyter is running from an outdated image that does not serve /workspaces/workbench/. Rebuild it from the deploy checkout with make -C deploy local-rebuild (or docker compose -f deploy/compose.yaml up -d --build jupyter)."
			}
		}
		return workspaceMisrouted, "Jupyter does not serve /workspaces/workbench/api. Check that the workspace runs with --ServerApp.base_url=/workspaces/workbench/."
	case status >= 500:
		return workspaceStarting, fmt.Sprintf("Workspace is starting or failing (HTTP %d). Retry in a few seconds; if it persists, check the workspace container logs.", status)
	default:
		return workspaceMisrouted, fmt.Sprintf("Workspace readiness check returned HTTP %d.", status)
	}
}

func (s *Server) workspaces(w http.ResponseWriter, r *http.Request) {
	type entry struct {
		ID        string `json:"id"`
		Name      string `json:"name"`
		Available bool   `json:"available"`
		State     string `json:"state"`
		URL       string `json:"url,omitempty"`
		Message   string `json:"message"`
		// Setup is present only when State is not_configured.
		Setup *workspaceSetup `json:"setup,omitempty"`
		// Lifecycle describes start and stop for JupyterLab and the IDE.
		Lifecycle *workspaceLifecycleView `json:"lifecycle,omitempty"`
	}
	items := make([]entry, 3)
	var wg sync.WaitGroup
	for i, kind := range []string{"workbench", "ide", "langflow"} {
		items[i] = entry{ID: kind, Name: map[string]string{"workbench": "JupyterLab", "ide": "Browser IDE", "langflow": "Langflow"}[kind]}
		wg.Add(1)
		go func(i int, kind string) {
			defer wg.Done()
			e := &items[i]
			if !auth.Allowed(principal(r), http.MethodGet, "/workspaces/"+kind+"/") {
				e.State = workspaceForbidden
				e.Message = "Request access to use this workspace"
				return
			}
			if kind == "langflow" && os.Getenv("KIONGA_WORKSPACE_NAMESPACE") != "" {
				e.State = "managed"
				e.Message = "Choose an instance in Langflow"
				e.URL = "/console/langflow"
				return
			}
			if lifecycleKind(kind) {
				e.Lifecycle = s.lifecycleView(r, kind)
				if lc := e.Lifecycle; lc != nil && lc.Managed && lc.State != "" && lc.State != lifecycleReady {
					e.State, e.Message = lc.State, lc.Message
					if lc.State == lifecycleStopped {
						e.Message = "Stopped. Start it to use " + workspaceDisplayName(kind) + "."
					}
					return
				}
			}
			target, err := workspaceTarget(kind, r)
			if err != nil {
				e.State, e.Message = workspaceUnavailable, err.Error()
				if missing := (*workspaceNotSetUp)(nil); errors.As(err, &missing) {
					e.State, e.Setup = workspaceNotConfigured, &missing.setup
				}
				return
			}
			endpoint := strings.TrimRight(target.String(), "/") + "/healthz"
			if kind == "workbench" {
				endpoint = strings.TrimRight(target.String(), "/") + "/workspaces/workbench/api"
			}
			if kind == "langflow" {
				endpoint = strings.TrimRight(target.String(), "/") + "/health_check"
			}
			ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
			defer cancel()
			request, _ := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil) // #nosec G704 -- upstream is operator config or KiongaWorkspace discovery, validated by workspaceTarget
			if kind == "workbench" {
				request.Header.Set("Authorization", "token "+target.token)
			} else if kind == "ide" {
				cookie, err := ideSession(ctx, target)
				if err != nil {
					e.State = workspaceUnauthorized
					e.Message = err.Error()
					return
				}
				request.Header.Set("Cookie", cookie)
			}
			client := &http.Client{Timeout: 2 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
			response, err := client.Do(request) // #nosec G704 -- upstream is operator config or KiongaWorkspace discovery, validated by workspaceTarget
			if err != nil {
				e.State = workspaceOffline
				if kind == "ide" && os.Getenv("KIONGA_ENVIRONMENT") != "production" && managesConnections(principal(r)) {
					e.Message = "IDE is offline. Run make -C deploy ide-up from the Kionga workspace folder, then retry."
				} else {
					e.Message = "Workspace is offline. Ask your administrator to start it."
				}
				return
			}
			response.Body.Close()
			if response.StatusCode < 200 || response.StatusCode >= 300 {
				e.State, e.Message = classifyWorkspaceProbe(ctx, client, kind, target, response.StatusCode)
				if !managesConnections(principal(r)) {
					e.Message = workspaceFault(kind, e.State)
				}
				return
			}
			e.State = workspaceReady
			e.Available = true
			if os.Getenv("KIONGA_ENVIRONMENT") == "production" && os.Getenv("KIONGA_WORKSPACE_BASE_DOMAIN") != "" {
				e.URL = "/workspace?tool=" + kind
				e.Message = "Ready · isolated workspace"
			} else {
				e.URL = "/workspaces/" + kind + "/"
				e.Message = "Ready · uses your Kionga session"
			}
		}(i, kind)
	}
	wg.Wait()
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) workspaceProxy(w http.ResponseWriter, r *http.Request) {
	kind := r.PathValue("kind")
	if os.Getenv("KIONGA_ENVIRONMENT") == "production" && os.Getenv("KIONGA_TRUSTED_WORKSPACE_PROXY") != "true" && r.Context().Value(edgeContextKey{}) != true {
		writeError(w, 404, "not_found", "Workspace access uses an isolated host")
		return
	}
	if _, ok := auth.PrincipalFrom(r.Context()); !ok {
		writeError(w, 401, "unauthenticated", "Sign in to open your workspace")
		return
	}
	if !auth.Allowed(principal(r), r.Method, "/workspaces/"+kind+"/") {
		writeError(w, 403, "forbidden", "This workspace has not been assigned to you")
		return
	}
	// Never send platform cookies or bearer tokens to a workspace. Prevent
	// cross-origin writes and WebSocket upgrades before injecting its credential.
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || u.Host != r.Host {
			writeError(w, 403, "forbidden", "Cross-origin workspace requests are not allowed")
			return
		}
	}
	target, err := workspaceTarget(kind, r)
	if err != nil {
		writeWorkspaceUnavailable(w, err)
		return
	}
	if expected, ok := r.Context().Value(edgeWorkspaceNameKey{}).(string); ok && target.name != expected {
		writeError(w, 403, "forbidden", "Workspace host does not match the assigned workspace")
		return
	}
	ideCookie := ""
	if kind == "ide" {
		ideCookie, err = ideSession(r.Context(), target)
		if err != nil {
			writeError(w, 503, "workspace_unavailable", err.Error())
			return
		}
	}
	proxy := &httputil.ReverseProxy{Rewrite: func(p *httputil.ProxyRequest) {
		p.SetURL(target.URL)
		if kind == "ide" {
			p.Out.URL.Path = strings.TrimPrefix(r.URL.Path, "/workspaces/ide")
			p.Out.URL.RawPath = ""
		}
		if kind == "langflow" {
			p.Out.URL.Path = strings.TrimPrefix(r.URL.Path, "/workspaces/langflow")
			p.Out.URL.RawPath = ""
		}
		p.Out.Header.Del("Cookie")
		p.Out.Header.Del("Authorization")
		if ideCookie != "" {
			p.Out.Header.Set("Cookie", ideCookie)
		}
		p.SetXForwarded()
		if kind == "workbench" && p.Out.Header.Get("Origin") != "" {
			// Jupyter compares Origin with its upstream Host. Code-server
			// instead compares Origin with X-Forwarded-Host, so the IDE must
			// keep the already-validated browser origin unchanged.
			p.Out.Header.Set("Origin", target.Scheme+"://"+target.Host)
		}
		if kind == "workbench" {
			p.Out.Header.Set("Authorization", "token "+target.token)
		}
	}, ErrorHandler: func(w http.ResponseWriter, r *http.Request, _ error) {
		writeError(w, 503, "workspace_unavailable", "Workspace is offline. Return to Kionga and retry when it is ready.")
	},
		ModifyResponse: func(response *http.Response) error {
			if kind != "langflow" {
				response.Header.Del("Set-Cookie")
			}
			if r.Context().Value(edgeContextKey{}) == true {
				rewriteWorkspaceFramePolicy(response.Header, os.Getenv("KIONGA_ALLOWED_ORIGIN"))
			} else if kind == "langflow" {
				rewriteWorkspaceFramePolicy(response.Header, "'self'")
			}
			if kind == "ide" {
				if path := response.Header.Get("Location"); strings.HasPrefix(path, "/") && !strings.HasPrefix(path, "//") {
					response.Header.Set("Location", "/workspaces/ide"+path)
				}
			}
			return nil
		}}
	// Notebook kernels and IDE terminals are long-lived connections. The
	// gateway's ordinary API deadlines must not cut these streams short.
	controller := http.NewResponseController(w)
	_ = controller.SetReadDeadline(time.Time{})
	_ = controller.SetWriteDeadline(time.Time{})
	proxy.ServeHTTP(w, r)
}

func rewriteWorkspaceFramePolicy(header http.Header, origin string) {
	// Preserve all upstream CSP directives except frame-ancestors. The
	// internal service's SAMEORIGIN policy would block the isolated iframe.
	header.Del("X-Frame-Options")
	policies := header.Values("Content-Security-Policy")
	header.Del("Content-Security-Policy")
	for _, policy := range policies {
		parts := strings.Split(policy, ";")
		kept := make([]string, 0, len(parts)+1)
		for _, part := range parts {
			if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(part)), "frame-ancestors") && strings.TrimSpace(part) != "" {
				kept = append(kept, strings.TrimSpace(part))
			}
		}
		kept = append(kept, "frame-ancestors "+origin)
		header.Add("Content-Security-Policy", strings.Join(kept, "; "))
	}
	if len(policies) == 0 {
		header.Set("Content-Security-Policy", "frame-ancestors "+origin)
	}
	header.Set("Referrer-Policy", "no-referrer")
}

func (s *Server) launchWorkspace(w http.ResponseWriter, r *http.Request) {
	kind := r.PathValue("kind")
	if !auth.Allowed(principal(r), r.Method, "/api/v1/workspaces/"+kind+"/launch") {
		writeError(w, 403, "forbidden", "This workspace has not been assigned to you")
		return
	}
	target, err := workspaceTarget(kind, r)
	if err != nil {
		writeWorkspaceUnavailable(w, err)
		return
	}
	var req struct {
		ProjectID string `json:"project_id"`
	}
	if err := decode(r, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	destination := "/workspaces/" + kind + "/"
	if kind == "workbench" {
		destination += "lab"
	}
	if decision := s.authorize(r, policy.WorkspaceOpen, policy.WorkspaceResource(req.ProjectID, kind)); !decision.Allowed {
		writeDenied(w, decision)
		return
	}
	if req.ProjectID != "" {
		project, err := s.store.Project(req.ProjectID)
		if err != nil {
			writeError(w, 404, "not_found", "Project not found")
			return
		}
		folder, err := resolveProjectPath(project.Namespace)
		if err != nil {
			writeError(w, 422, "validation_error", err.Error())
			return
		}
		if kind == "ide" {
			cookie, err := ideSession(r.Context(), target)
			if err != nil {
				writeError(w, 503, "workspace_unavailable", err.Error())
				return
			}
			body, _ := json.Marshal(map[string]string{"namespace": project.Namespace})
			request, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, strings.TrimRight(target.String(), "/")+"/proxy/8890/prepare-project", bytes.NewReader(body)) // #nosec G704 -- upstream is operator config or KiongaWorkspace discovery, validated by workspaceTarget
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Cookie", cookie)
			client := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
			response, err := client.Do(request) // #nosec G704 -- upstream is operator config or KiongaWorkspace discovery, validated by workspaceTarget
			if err != nil {
				writeError(w, 503, "workspace_unavailable", "Could not prepare the IDE project folder. Please retry.")
				return
			}
			response.Body.Close()
			if response.StatusCode != 200 {
				writeError(w, 502, "workspace_unavailable", "The IDE could not prepare this project folder. Rebuild or update its workspace image.")
				return
			}
			s.writeWorkspaceLaunch(w, r, target, kind, folder.ideFolderURL())
			return
		}
		// Jupyter and the IDE share /workspace. The contents API creates the
		// selected project folder without invoking a shell or accepting a path.
		upstream, err := workspaceTarget("workbench", r)
		if err != nil {
			writeError(w, 503, "workspace_unavailable", "Start the project's Jupyter workspace to prepare its shared folder")
			return
		}
		for _, path := range []string{"projects", folder.Relative} {
			endpoint := strings.TrimRight(upstream.String(), "/") + "/workspaces/workbench/api/contents/" + path
			client := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
			get, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, endpoint, nil) // #nosec G704 -- upstream is operator config or KiongaWorkspace discovery, validated by workspaceTarget
			get.Header.Set("Authorization", "token "+upstream.token)
			response, err := client.Do(get) // #nosec G704 -- upstream is operator config or KiongaWorkspace discovery, validated by workspaceTarget
			if err != nil {
				writeError(w, 503, "workspace_unavailable", "Could not reach the shared workspace. Please retry.")
				return
			}
			response.Body.Close()
			if response.StatusCode == 200 {
				continue
			}
			if response.StatusCode != 404 {
				writeError(w, 502, "workspace_unavailable", "Could not read the project folder. Check workspace credentials.")
				return
			}
			put, _ := http.NewRequestWithContext(r.Context(), http.MethodPut, endpoint, bytes.NewBufferString(`{"type":"directory"}`)) // #nosec G704 -- upstream is operator config or KiongaWorkspace discovery, validated by workspaceTarget
			put.Header.Set("Authorization", "token "+upstream.token)
			put.Header.Set("Content-Type", "application/json")
			response, err = client.Do(put) // #nosec G704 -- upstream is operator config or KiongaWorkspace discovery, validated by workspaceTarget
			if err != nil {
				writeError(w, 502, "workspace_unavailable", "Could not prepare the project folder. Please retry.")
				return
			}
			response.Body.Close()
			if response.StatusCode < 200 || response.StatusCode >= 300 {
				writeError(w, 502, "workspace_unavailable", "Could not prepare the project folder. Check workspace storage permissions.")
				return
			}
		}
		destination = folder.jupyterTreeURL()
	}
	s.writeWorkspaceLaunch(w, r, target, kind, destination)
}

func (s *Server) writeWorkspaceLaunch(w http.ResponseWriter, r *http.Request, target *workspaceDestination, kind, destination string) {
	if os.Getenv("KIONGA_ENVIRONMENT") == "production" && os.Getenv("KIONGA_WORKSPACE_BASE_DOMAIN") != "" {
		issuer, ok := s.store.(interface {
			IssueWorkspaceTicket(context.Context, store.WorkspaceEdgeIdentity) (string, error)
		})
		if !ok || target.name == "" {
			writeError(w, 503, "workspace_unavailable", "Isolated workspace access is not configured")
			return
		}
		ticket, err := issuer.IssueWorkspaceTicket(r.Context(), store.WorkspaceEdgeIdentity{Subject: principal(r).Subject, WorkspaceName: target.name, Kind: kind})
		if err != nil {
			writeError(w, 503, "workspace_unavailable", "Could not create workspace handoff")
			return
		}
		host := kind + "-" + workspaceSlug(target.name) + "." + os.Getenv("KIONGA_WORKSPACE_BASE_DOMAIN")
		if _, _, valid := parseWorkspaceHost(host, os.Getenv("KIONGA_WORKSPACE_BASE_DOMAIN")); !valid {
			writeError(w, 503, "workspace_unavailable", "Workspace name cannot be routed on the isolated domain")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, 200, map[string]string{"url": "https://" + host + "/_kionga/redeem", "ticket": ticket, "next": destination})
		return
	}
	writeJSON(w, 200, map[string]string{"url": destination})
}
