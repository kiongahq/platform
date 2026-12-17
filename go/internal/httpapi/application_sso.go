package httpapi

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/policy"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

// Sign-in proxy for applications and functions with visibility sso.
//
// Applications and functions share one host family: the operator gives an
// sso workload of either kind the host <name>.<base> and the same gateway
// route, so the gateway resolves a host name among both kinds. A name
// belongs to one workload only: deploying a function with an application's
// name, or the reverse, is refused (409), and a name that both kinds carry
// (records from before that rule) is served as neither (409 at the host and
// on both console routes). Below, "application" means either kind; the
// console route is /applications/<name>/sso or /functions/<name>/sso, and
// access needs the applications or the functions service respectively.
//
// The operator sends the Ingress for <app>.<KIONGA_APPLICATIONS_BASE_DOMAIN>
// to the gateway (an ExternalName Service <app>-sso), and records the real
// upstream in the custom resource. The gateway then:
//
//  1. On the application host without a valid application session, redirects
//     to the console: /applications/<app>/sso?next=<path>.
//  2. That console route is behind normal sign-in (signed-out visitors go to
//     the sign-in page and come back). It checks the caller may read the
//     application's project, then redirects to
//     https://<app host>/_kionga/sso?ticket=<signed, 60 s, one application>.
//  3. The application host turns the ticket into a host-only session cookie
//     (8 hours) and redirects to the original path. A ticket works once:
//     its id is recorded in the store every replica shares, and a second
//     redemption on any replica is refused.
//  4. Every proxied request re-checks the subject's access (suspension,
//     service grant and project) before it is forwarded, so revoking access
//     applies on the next request.
//
// Tickets and sessions are HMAC-signed with a key derived from
// KIONGA_SIGNING_KEY (falling back to KIONGA_CREDENTIAL_KEY with the static key
// provider, then KIONGA_INTERNAL_TOKEN), so every gateway replica accepts
// them. Without any of these, a per-process random key is used, which suits a
// single development replica only.
//
// Single use needs state the replicas share. That is the gateway's own
// store: PostgreSQL in every multi-replica install, or the memory of the one
// process that serves a file store. If the store cannot record a redemption
// the ticket is refused, never accepted unrecorded.

const (
	appSessionCookie = "kionga_app_session"
	appTicketTTL     = 60 * time.Second
	// A redemption record outlives its ticket by this margin, so a replica
	// whose clock runs behind cannot accept a ticket whose record was
	// already purged.
	appTicketRecordMargin = 5 * time.Minute
	appTicketPurpose      = "application_ticket"
	appSessionTTL         = 8 * time.Hour
	appSSOPath            = "/_kionga/sso"
	upstreamAnnotation    = "kionga.dev/upstream"
)

func init() {
	registerRoutes(func(s *Server, mux *http.ServeMux) {
		mux.HandleFunc("GET /applications/{name}/sso", func(w http.ResponseWriter, r *http.Request) { s.workloadSignIn(w, r, workloadApplication) })
		mux.HandleFunc("GET /functions/{name}/sso", func(w http.ResponseWriter, r *http.Request) { s.workloadSignIn(w, r, workloadFunction) })
	})
}

type appToken struct {
	Kind string `json:"k"`
	// ID is a ticket's unique id, recorded when the ticket is redeemed.
	// Sessions carry none.
	ID string `json:"i,omitempty"`
	// Workload is the kind the token is for: empty for an application
	// (the form tokens had before functions could be sso, so sessions issued
	// then stay valid) or "function".
	Workload string `json:"w,omitempty"`
	App      string `json:"a"`
	Subject  string `json:"s"`
	// Roles carries the console-time roles for subjects without an access
	// profile (identity-provider administrators); a profile always wins.
	Roles   []string `json:"r,omitempty"`
	Next    string   `json:"n,omitempty"`
	Expires int64    `json:"e"`
}

var (
	appKeyOnce sync.Once
	appKey     []byte
)

func appSigningKey() []byte {
	appKeyOnce.Do(func() {
		var stable bool
		appKey, stable = deriveAppSigningKey(os.Getenv)
		if !stable {
			log.Printf("application sign-in: no KIONGA_SIGNING_KEY; sessions are valid on this replica only")
		}
	})
	return appKey
}

// deriveAppSigningKey picks the secret that application sign-in tickets and
// sessions are signed with, in order: KIONGA_SIGNING_KEY; KIONGA_CREDENTIAL_KEY,
// which installs from before the signing key existed used, so their tickets
// and sessions stay valid across the upgrade; KIONGA_INTERNAL_TOKEN; and a
// per-process random key (stable false). With KIONGA_KEY_PROVIDER=openbao the
// credential key is skipped: it is at most a temporary legacy read key there,
// and removing it must not change the signing key.
func deriveAppSigningKey(getenv func(string) string) (key []byte, stable bool) {
	secret := getenv("KIONGA_SIGNING_KEY")
	if secret == "" && strings.TrimSpace(getenv("KIONGA_KEY_PROVIDER")) != "openbao" {
		secret = getenv("KIONGA_CREDENTIAL_KEY")
	}
	if secret == "" {
		secret = getenv("KIONGA_INTERNAL_TOKEN")
	}
	stable = secret != ""
	if !stable {
		random := make([]byte, 32)
		_, _ = rand.Read(random)
		secret = string(random)
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("kionga application sign-in v1"))
	return mac.Sum(nil), stable
}

func signAppToken(token appToken) string {
	payload, _ := json.Marshal(token)
	mac := hmac.New(sha256.New, appSigningKey())
	mac.Write(payload)
	return base64.RawURLEncoding.EncodeToString(payload) + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// verifyAppToken checks an application token; see verifyWorkloadToken.
func verifyAppToken(raw, kind, app string, now time.Time) (appToken, error) {
	return verifyWorkloadToken(raw, kind, workloadApplication, app, now)
}

// verifyWorkloadToken checks the signature, token kind, workload kind, name
// and expiry.
func verifyWorkloadToken(raw, kind, workload, app string, now time.Time) (appToken, error) {
	var token appToken
	payloadPart, signaturePart, found := strings.Cut(raw, ".")
	if !found {
		return token, errors.New("malformed")
	}
	// Strict: one spelling per token, so a ticket id cannot be presented
	// again under another encoding of the same bytes.
	payload, err := base64.RawURLEncoding.Strict().DecodeString(payloadPart)
	if err != nil {
		return token, errors.New("malformed")
	}
	signature, err := base64.RawURLEncoding.Strict().DecodeString(signaturePart)
	if err != nil {
		return token, errors.New("malformed")
	}
	mac := hmac.New(sha256.New, appSigningKey())
	mac.Write(payload)
	if !hmac.Equal(signature, mac.Sum(nil)) {
		return token, errors.New("bad signature")
	}
	if err := json.Unmarshal(payload, &token); err != nil {
		return token, errors.New("malformed")
	}
	if token.Kind != kind || tokenWorkload(token) != workload || token.App != app || token.Subject == "" {
		return token, errors.New("not for this application")
	}
	if now.Unix() > token.Expires {
		return token, errors.New("expired")
	}
	return token, nil
}

// tokenWorkload is the workload kind a token was signed for. An application
// token carries no kind; any other value names exactly one kind.
func tokenWorkload(token appToken) string {
	if token.Workload == "" {
		return workloadApplication
	}
	if token.Workload == workloadFunction {
		return workloadFunction
	}
	return "unknown"
}

const (
	workloadApplication = "application"
	workloadFunction    = "function"
)

// edgeWorkload is the sso workload a host name resolves to.
type edgeWorkload struct {
	Kind      string // workloadApplication or workloadFunction
	Name      string
	ProjectID string
}

// consolePath is the console route that hands out tickets for the workload.
func (w edgeWorkload) consolePath() string {
	if w.Kind == workloadFunction {
		return "/functions/" + url.PathEscape(w.Name) + "/sso"
	}
	return "/applications/" + url.PathEscape(w.Name) + "/sso"
}

// tokenKind is the Workload field of the workload's tokens.
func (w edgeWorkload) tokenKind() string {
	if w.Kind == workloadFunction {
		return workloadFunction
	}
	return ""
}

var (
	errEdgeNotFound  = errors.New("no sso workload of this name")
	errEdgeAmbiguous = errors.New("an application and a function share this name")
)

// resolveEdgeWorkload finds the sso workload called name. It looks among
// applications and functions; a name both carry is errEdgeAmbiguous whatever
// their visibility, so neither can take the other's host. A store failure
// reading either kind is returned as is, never read as "none of this kind".
func (s *Server) resolveEdgeWorkload(name string) (edgeWorkload, error) {
	app, appErr := store.GetApplication(s.store, name)
	if appErr != nil && !errors.Is(appErr, store.ErrNotFound) {
		return edgeWorkload{}, appErr
	}
	found, fnErr := s.store.Function(name)
	if fnErr != nil && !errors.Is(fnErr, store.ErrNotFound) {
		return edgeWorkload{}, fnErr
	}
	var function *api.Function
	if fnErr == nil {
		function = &found
	}
	switch {
	case appErr == nil && function != nil:
		log.Printf("sign-in: application and function %q share a name; serving neither", name)
		return edgeWorkload{}, errEdgeAmbiguous
	case appErr == nil && app.Visibility == "sso":
		return edgeWorkload{Kind: workloadApplication, Name: app.Name, ProjectID: app.ProjectID}, nil
	case function != nil && function.Visibility == "sso":
		return edgeWorkload{Kind: workloadFunction, Name: function.Name, ProjectID: function.ProjectID}, nil
	}
	return edgeWorkload{}, errEdgeNotFound
}

// writeEdgeLookupError answers a failed resolveEdgeWorkload.
func writeEdgeLookupError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, errEdgeAmbiguous):
		http.Error(w, "An application and a function share this name, so neither is served. Rename one of them.", http.StatusConflict)
	case errors.Is(err, errEdgeNotFound):
		http.NotFound(w, r)
	default:
		log.Printf("sign-in: workload lookup failed: %q", err.Error())
		http.Error(w, "Sign-in is temporarily unavailable. Try again.", http.StatusServiceUnavailable)
	}
}

const appTicketRefused = "Sign-in link expired, already used or invalid. Open the application again."

var errAppTicketStore = errors.New("sign-in state unavailable")

func newAppTicketID() (string, error) {
	random := make([]byte, 16)
	if _, err := rand.Read(random); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(random), nil
}

// redeemAppTicket makes a verified ticket single-use. It records the ticket
// id in the shared store and fails when the id was recorded before (a
// replay, on this replica or another), when the ticket has no id, or when
// the store cannot answer (errAppTicketStore): an unrecorded ticket is never
// accepted. It runs only after the signature check, so a caller without a
// valid ticket cannot add records. Ticket fields and store errors are logged
// quoted (%q), so no value can start a log line of its own.
func (s *Server) redeemAppTicket(r *http.Request, ticket appToken) error {
	if ticket.ID == "" {
		return errors.New("ticket has no id")
	}
	expires := time.Unix(ticket.Expires, 0).Add(appTicketRecordMargin)
	err := s.store.RedeemOnce(r.Context(), appTicketPurpose, ticket.App+"/"+ticket.ID, expires)
	if errors.Is(err, store.ErrAlreadyRedeemed) {
		log.Printf("%s %q sign-in: ticket for %q was presented again and refused", tokenWorkload(ticket), ticket.App, ticket.Subject)
		return err
	}
	if err != nil {
		log.Printf("%s %q sign-in: could not record the ticket, refusing it: %q", tokenWorkload(ticket), ticket.App, err.Error())
		return errAppTicketStore
	}
	return nil
}

// safeAppNext returns next when it is a local path on the application host,
// otherwise "/". It accepts only a path that starts with exactly one "/",
// and rejects:
//   - "//" and "/\" starts (protocol-relative and browser-normalised hosts);
//   - any backslash, control character, space or non-ASCII byte, raw or
//     percent-encoded (tab and newline injection, %2f%2f and %5c tricks);
//   - anything url.Parse reads as having a scheme, host, user or opaque part;
//   - the sign-in endpoint itself.
//
// The result is rebuilt from the parsed path and query, never from the input.
func safeAppNext(next string) string {
	if len(next) > 2048 || !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.HasPrefix(next, "/\\") {
		return "/"
	}
	decoded, err := url.PathUnescape(next)
	if err != nil {
		return "/"
	}
	for _, candidate := range []string{next, decoded} {
		if strings.HasPrefix(candidate, "//") || strings.HasPrefix(candidate, "/\\") || strings.ContainsAny(candidate, "\\") {
			return "/"
		}
		for _, char := range candidate {
			if char <= ' ' || char >= 0x7f {
				return "/"
			}
		}
	}
	parsed, err := url.Parse(next)
	if err != nil || parsed.Scheme != "" || parsed.Host != "" || parsed.User != nil || parsed.Opaque != "" || parsed.Fragment != "" {
		return "/"
	}
	if !strings.HasPrefix(parsed.Path, "/") || strings.HasPrefix(parsed.Path, "//") || parsed.Path == appSSOPath || strings.HasPrefix(parsed.Path, appSSOPath+"/") {
		return "/"
	}
	local := &url.URL{Path: parsed.Path, RawPath: parsed.RawPath, RawQuery: parsed.RawQuery}
	result := local.String()
	if !strings.HasPrefix(result, "/") || strings.HasPrefix(result, "//") || strings.HasPrefix(result, "/\\") {
		return "/"
	}
	return result
}

func applicationConsoleOrigin() string {
	return strings.TrimRight(strings.TrimSpace(os.Getenv("KIONGA_ALLOWED_ORIGIN")), "/")
}

// applicationHost returns the application name when host is
// <name>.<KIONGA_APPLICATIONS_BASE_DOMAIN>, a valid application name and not
// the console host.
func applicationHost(host string) (string, bool) {
	base := applicationsBaseDomain()
	if base == "" {
		return "", false
	}
	host = strings.ToLower(host)
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	if host == installHost() || !strings.HasSuffix(host, "."+base) {
		return "", false
	}
	name := strings.TrimSuffix(host, "."+base)
	if api.ValidateApplicationName(name) != nil {
		return "", false
	}
	return name, true
}

// ApplicationHostRouter serves sso application hosts and passes every other
// request to next.
func ApplicationHostRouter(next http.Handler, repository store.Repository) http.Handler {
	server := &Server{store: repository}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, ok := applicationHost(r.Host)
		if !ok {
			next.ServeHTTP(w, r)
			return
		}
		server.applicationEdge(w, r, name)
	})
}

// workloadAccess reports whether a subject may use a workload now: an
// enabled profile with the workload's service (applications or functions)
// and the workload's project. Function hosts also honor invocation denies.
func (s *Server) workloadAccess(r *http.Request, principal auth.Principal, workload edgeWorkload) bool {
	service := "/api/v1/applications"
	if workload.Kind == workloadFunction {
		service = "/api/v1/functions"
	}
	if principal.Disabled || !auth.Allowed(principal, http.MethodGet, service) {
		return false
	}
	if !projectAllowed(s.store, principal, workload.ProjectID) {
		return false
	}
	if workload.Kind == workloadFunction {
		a := newAuthorizer(s.store, principal, requestContext(r))
		return a.permitsDelegatedUse(policy.FunctionInvoke, policy.FunctionResource(workload.ProjectID, workload.Name))
	}
	return true
}

// noAccess is the refusal for a subject without access to the workload.
func noAccess(w http.ResponseWriter, workload edgeWorkload) {
	http.Error(w, "Your account has no access to this "+workload.Kind+"'s project.", http.StatusForbidden)
}

// subjectPrincipal rebuilds a principal from the access profile, as the
// API's role middleware does. Without a profile the given roles stand (an
// identity-provider administrator); a user role without a profile is not
// provisioned and is denied by auth.Allowed. When the profile cannot be
// read the subject is denied: a suspended profile must never fall back to
// the roles a ticket or session carries.
func (s *Server) subjectPrincipal(subject string, roles []string) auth.Principal {
	access, err := s.store.AccessFor(subject)
	if errors.Is(err, store.ErrNotFound) {
		return auth.Principal{Subject: subject, Roles: roles}
	}
	if err != nil {
		log.Printf("sign-in: reading the access profile of %q failed, denying: %q", subject, err.Error())
		return auth.Principal{Subject: subject, Disabled: true}
	}
	return auth.Principal{Subject: subject, Roles: []string{access.Role}, Services: access.Services, ProjectIDs: access.ProjectIDs, Disabled: access.Disabled, Provisioned: true}
}

// workloadSignIn runs on the console origin behind normal sign-in and hands
// a short ticket to the host of the application or function (kind) named in
// the path.
func (s *Server) workloadSignIn(w http.ResponseWriter, r *http.Request, kind string) {
	w.Header().Set("Cache-Control", "no-store")
	value, signedIn := auth.PrincipalFrom(r.Context())
	if !signedIn || value.Subject == "" {
		http.Redirect(w, r, "/auth/login?return_to="+url.QueryEscape(r.URL.RequestURI()), http.StatusFound)
		return
	}
	app, err := s.resolveEdgeWorkload(r.PathValue("name"))
	if err == nil && app.Kind != kind {
		err = errEdgeNotFound
	}
	if err != nil {
		writeEdgeLookupError(w, r, err)
		return
	}
	// Non-API routes skip the role middleware, so resolve the profile here.
	value = s.subjectPrincipal(value.Subject, value.Roles)
	if !s.workloadAccess(r, value, app) {
		noAccess(w, app)
		return
	}
	base := applicationsBaseDomain()
	if base == "" {
		http.NotFound(w, r)
		return
	}
	id, err := newAppTicketID()
	if err != nil {
		http.Error(w, "Sign-in is temporarily unavailable. Try again.", http.StatusServiceUnavailable)
		return
	}
	ticket := signAppToken(appToken{Kind: "ticket", ID: id, Workload: app.tokenKind(), App: app.Name, Subject: value.Subject, Roles: value.Roles, Next: safeAppNext(r.URL.Query().Get("next")), Expires: time.Now().Add(appTicketTTL).Unix()})
	target := "https://" + app.Name + "." + base + appSSOPath + "?ticket=" + url.QueryEscape(ticket)
	http.Redirect(w, r, target, http.StatusFound) // #nosec G710 -- host is <validated application name>.<configured base domain>
}

// applicationEdge serves one sso application or function host.
func (s *Server) applicationEdge(w http.ResponseWriter, r *http.Request, name string) {
	w.Header().Set("Referrer-Policy", "no-referrer")
	app, err := s.resolveEdgeWorkload(name)
	if err != nil {
		writeEdgeLookupError(w, r, err)
		return
	}
	now := time.Now()
	if r.URL.Path == appSSOPath {
		w.Header().Set("Cache-Control", "no-store")
		ticket, err := verifyWorkloadToken(r.URL.Query().Get("ticket"), "ticket", app.Kind, name, now)
		if err == nil {
			err = s.redeemAppTicket(r, ticket)
		}
		if errors.Is(err, errAppTicketStore) {
			http.Error(w, "Sign-in is temporarily unavailable. Open the application again.", http.StatusServiceUnavailable)
			return
		}
		if err != nil {
			// One answer for every refusal, a replay included. Opening the
			// application again starts a new sign-in.
			http.Error(w, appTicketRefused, http.StatusUnauthorized)
			return
		}
		if !s.workloadAccess(r, s.subjectPrincipal(ticket.Subject, ticket.Roles), app) {
			noAccess(w, app)
			return
		}
		session := signAppToken(appToken{Kind: "session", Workload: app.tokenKind(), App: name, Subject: ticket.Subject, Roles: ticket.Roles, Expires: now.Add(appSessionTTL).Unix()})
		http.SetCookie(w, &http.Cookie{Name: appSessionCookie, Value: session, Path: "/", MaxAge: int(appSessionTTL.Seconds()), HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
		http.Redirect(w, r, safeAppNext(ticket.Next), http.StatusSeeOther) // #nosec G710 -- local path validated by safeAppNext
		return
	}
	cookie, err := r.Cookie(appSessionCookie)
	var session appToken
	if err == nil {
		session, err = verifyWorkloadToken(cookie.Value, "session", app.Kind, name, now)
	}
	if err != nil {
		origin := applicationConsoleOrigin()
		if origin == "" {
			http.Error(w, "Sign-in is not configured for applications (KIONGA_ALLOWED_ORIGIN).", http.StatusServiceUnavailable)
			return
		}
		target := origin + app.consolePath() + "?next=" + url.QueryEscape(r.URL.RequestURI())
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "Sign in to continue.", http.StatusUnauthorized)
			return
		}
		http.Redirect(w, r, target, http.StatusFound) // #nosec G710 -- console origin is operator configuration
		return
	}
	if !s.workloadAccess(r, s.subjectPrincipal(session.Subject, session.Roles), app) {
		noAccess(w, app)
		return
	}
	upstream, err := s.workloadUpstream(r, app)
	if err != nil {
		http.Error(w, "The "+app.Kind+" is not reachable yet: "+err.Error(), http.StatusServiceUnavailable)
		return
	}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(out *httputil.ProxyRequest) {
			out.SetURL(upstream)
			out.SetXForwarded()
			out.Out.Header.Set("X-Forwarded-Host", r.Host)
			for key := range out.Out.Header {
				if strings.HasPrefix(strings.ToLower(key), "x-kionga-") {
					out.Out.Header.Del(key)
				}
			}
			out.Out.Header.Set("X-Kionga-Subject", session.Subject)
			stripCookie(out.Out, appSessionCookie)
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			log.Printf("%s %q proxy: %q", app.Kind, name, err.Error())
			http.Error(w, "The "+app.Kind+" did not answer.", http.StatusBadGateway)
		},
	}
	proxy.ServeHTTP(w, r)
}

// workloadUpstream reads where the operator says the workload runs: the
// kionga.dev/upstream annotation of its KiongaApplication or KiongaFunction,
// else status.internalURL.
func (s *Server) workloadUpstream(r *http.Request, workload edgeWorkload) (*url.URL, error) {
	access, err := s.kube()
	if err != nil {
		return nil, errKubernetesUnavailable
	}
	resource, objectName := applicationsGVR, applicationObjectName(workload.Name)
	if workload.Kind == workloadFunction {
		resource, objectName = functionsGVR, workload.Name
	}
	object, err := access.dynamic.Resource(resource).Namespace(access.namespace).Get(r.Context(), objectName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, errors.New("the " + workload.Kind + " resource does not exist")
	}
	if err != nil {
		return nil, err
	}
	raw := strings.TrimSpace(object.GetAnnotations()[upstreamAnnotation])
	if raw == "" {
		raw, _, _ = unstructured.NestedString(object.Object, "status", "internalURL")
	}
	if raw == "" {
		return nil, errors.New("the operator has not published its address")
	}
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw // host:port form
	}
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil {
		return nil, fmt.Errorf("invalid upstream %q", raw)
	}
	return parsed, nil
}

func stripCookie(request *http.Request, name string) {
	cookies := request.Cookies()
	request.Header.Del("Cookie")
	kept := slices.DeleteFunc(cookies, func(cookie *http.Cookie) bool { return cookie.Name == name })
	for _, cookie := range kept {
		request.AddCookie(cookie)
	}
}
