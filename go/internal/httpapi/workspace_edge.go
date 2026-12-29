package httpapi

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

const edgeCookieName = "kionga_workspace_session"

func workspaceSlug(name string) string {
	digest := sha256.Sum256([]byte(name))
	return fmt.Sprintf("%x", digest[:16])
}

type edgeWorkspaceNameKey struct{}

type edgeStore interface {
	RedeemWorkspaceTicket(context.Context, string) (store.WorkspaceEdgeIdentity, string, error)
	WorkspaceEdgeSession(context.Context, string) (store.WorkspaceEdgeIdentity, error)
	RevokeWorkspaceEdgeSession(context.Context, string) error
}

// WorkspaceHostRouter isolates the control origin from every user workspace
// origin. The wildcard TLS ingress points to the same service, but requests on
// workspace hosts never enter the console/auth router.
func WorkspaceHostRouter(platform http.Handler, repository store.Repository) http.Handler {
	origin, _ := url.Parse(os.Getenv("KIONGA_ALLOWED_ORIGIN"))
	platformHost := strings.ToLower(origin.Hostname())
	base := strings.ToLower(strings.TrimSuffix(os.Getenv("KIONGA_WORKSPACE_BASE_DOMAIN"), "."))
	server := &Server{store: repository}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := strings.ToLower(r.Host)
		if name, _, err := net.SplitHostPort(host); err == nil {
			host = name
		}
		if host == platformHost {
			platform.ServeHTTP(w, r)
			return
		}
		kind, workspace, ok := parseWorkspaceHost(host, base)
		if !ok {
			http.NotFound(w, r)
			return
		}
		started := time.Now()
		server.workspaceEdge(w, r, kind, workspace)
		requestCount.WithLabelValues(r.Method, "workspace").Inc()
		requestDuration.WithLabelValues("workspace").Observe(time.Since(started).Seconds())
	})
}

func parseWorkspaceHost(host, base string) (kind, slug string, ok bool) {
	if base == "" || !strings.HasSuffix(host, "."+base) {
		return "", "", false
	}
	label := strings.TrimSuffix(host, "."+base)
	for _, candidate := range []string{"workbench", "ide", "langflow"} {
		prefix := candidate + "-"
		if strings.HasPrefix(label, prefix) {
			name := strings.TrimPrefix(label, prefix)
			if len(name) != 32 {
				return "", "", false
			}
			for _, char := range name {
				if !(char >= 'a' && char <= 'f' || char >= '0' && char <= '9') {
					return "", "", false
				}
			}
			return candidate, name, true
		}
	}
	return "", "", false
}

func (s *Server) workspaceEdge(w http.ResponseWriter, r *http.Request, kind, slug string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "frame-ancestors "+os.Getenv("KIONGA_ALLOWED_ORIGIN"))
	w.Header().Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
	backend, ok := s.store.(edgeStore)
	if !ok {
		http.Error(w, "Workspace sessions require PostgreSQL", 503)
		return
	}
	if r.URL.Path == "/_kionga/redeem" {
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", 405)
			return
		}
		if r.Header.Get("Origin") != os.Getenv("KIONGA_ALLOWED_ORIGIN") {
			http.Error(w, "Invalid handoff origin", 403)
			return
		}
		if r.URL.RawQuery != "" || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
			http.Error(w, "Invalid handoff transport", 400)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid handoff form", 400)
			return
		}
		next, ok := workspaceNext(r.FormValue("next"), kind)
		if !ok {
			http.Error(w, "Invalid workspace destination", 400)
			return
		}
		identity, session, err := backend.RedeemWorkspaceTicket(r.Context(), r.FormValue("ticket"))
		if err != nil || identity.Kind != kind || workspaceSlug(identity.WorkspaceName) != slug {
			http.Error(w, "Workspace handoff expired or invalid", 401)
			return
		}
		_, allowed, err := s.edgeAccess(identity)
		if err != nil {
			// The ticket is spent, so this session would have no owner.
			_ = backend.RevokeWorkspaceEdgeSession(r.Context(), session)
			edgeUnavailable(w, err)
			return
		}
		if !allowed {
			_ = backend.RevokeWorkspaceEdgeSession(r.Context(), session)
			http.Error(w, "Workspace access revoked", 403)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: edgeCookieName, Value: session, Path: "/", MaxAge: 1800, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
		http.Redirect(w, r, next, http.StatusSeeOther) // #nosec G710 -- workspaceNext builds a path of this workspace
		return
	}
	if r.URL.Path == "/_kionga/logout" {
		if r.Method != http.MethodPost || r.Header.Get("Origin") != "https://"+r.Host {
			http.Error(w, "Forbidden", 403)
			return
		}
		if cookie, err := r.Cookie(edgeCookieName); err == nil {
			_ = backend.RevokeWorkspaceEdgeSession(r.Context(), cookie.Value)
		}
		http.SetCookie(w, &http.Cookie{Name: edgeCookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
		w.WriteHeader(204)
		return
	}
	cookie, err := r.Cookie(edgeCookieName)
	if err != nil {
		http.Error(w, "Workspace sign-in required", 401)
		return
	}
	identity, err := backend.WorkspaceEdgeSession(r.Context(), cookie.Value)
	if err != nil || identity.Kind != kind || workspaceSlug(identity.WorkspaceName) != slug {
		http.Error(w, "Workspace session expired", 401)
		return
	}
	access, allowed, err := s.edgeAccess(identity)
	if err != nil {
		// Not a withdrawal: the session must work again once the profile can
		// be read.
		edgeUnavailable(w, err)
		return
	}
	if !allowed {
		_ = backend.RevokeWorkspaceEdgeSession(r.Context(), cookie.Value)
		http.Error(w, "Workspace access revoked", 403)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Header.Get("Origin") != "https://"+r.Host {
		http.Error(w, "Workspace origin mismatch", 403)
		return
	}
	if r.URL.Path == "/" {
		http.Redirect(w, r, "/workspaces/"+kind+"/", http.StatusFound) // #nosec G710 -- a fixed path of this workspace
		return
	}
	if !strings.HasPrefix(r.URL.Path, "/workspaces/"+kind+"/") {
		http.NotFound(w, r)
		return
	}
	principal := auth.Principal{Subject: identity.Subject, Roles: []string{access.Role}, Services: access.Services, Disabled: access.Disabled, Provisioned: true}
	ctx := context.WithValue(r.Context(), edgeContextKey{}, true)
	ctx = context.WithValue(ctx, edgeWorkspaceNameKey{}, identity.WorkspaceName)
	r = r.WithContext(auth.WithPrincipal(ctx, principal))
	r.SetPathValue("kind", kind)
	s.workspaceProxy(w, r)
}

// edgeAccess reads the profile of a workspace session's owner and whether it
// opens the workspace. An error means the profile could not be read.
func (s *Server) edgeAccess(identity store.WorkspaceEdgeIdentity) (api.UserAccess, bool, error) {
	access, err := s.store.AccessFor(identity.Subject)
	if errors.Is(err, store.ErrNotFound) {
		return access, false, nil
	}
	if err != nil {
		return access, false, err
	}
	if access.Disabled {
		return access, false, nil
	}
	p := auth.Principal{Subject: identity.Subject, Roles: []string{access.Role}, Services: access.Services, Disabled: access.Disabled, Provisioned: true}
	return access, auth.Allowed(p, http.MethodGet, "/workspaces/"+identity.Kind+"/"), nil
}

func edgeUnavailable(w http.ResponseWriter, err error) {
	log.Printf("workspace edge: reading an access profile failed, refusing the request: %q", err.Error())
	http.Error(w, "Your access could not be checked. Try again.", http.StatusServiceUnavailable)
}

// workspaceNext returns the page of a workspace that next asks for. The answer
// starts with the fixed path of that workspace, so it cannot lead elsewhere.
func workspaceNext(next, kind string) (string, bool) {
	root := "/workspaces/" + kind + "/"
	page, ok := strings.CutPrefix(next, root)
	u, err := url.Parse(next)
	if !ok || err != nil || u.Fragment != "" || strings.Contains(next, "\\") || strings.Contains(u.Path, "..") {
		return "", false
	}
	return root + page, true
}
