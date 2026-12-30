package auth

import (
	"context"
	"crypto/rsa"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/kiongahq/platform/internal/store"
)

// Platform roles, most to least privileged. "service" is the machine identity
// used by in-platform services (agent runtime, pipeline flows, materializer,
// realtime processor) reporting back through the internal token.
const (
	RoleAdmin    = "admin"
	RoleUser     = "user"
	RoleOperator = "operator"
	RoleEngineer = "engineer"
	RoleViewer   = "viewer"
	RoleService  = "service"
)

type Principal struct {
	Subject string
	Email   string
	Tenant  string
	Roles   []string
	Groups  []string // identity-provider groups, as asserted at login
	// Connector is the identity provider used at sign-in (Dex connector id),
	// empty for local accounts and issuers that do not report it.
	Connector     string
	EmailVerified bool
	Namespaces    []string
	Services      []string
	ProjectIDs    []string
	// WorkspaceProjectID confines a project-specific workspace even when its
	// owner has wider platform grants (including an administrator role).
	WorkspaceProjectID string
	Disabled           bool
	Provisioned        bool
	Credential         string
	// OwnerRoles are the current roles of the person who owns an API token,
	// set when they have an access profile. Allowed and the role baselines
	// use them as an upper limit; they never add to what the token may do.
	OwnerRoles []string
	// TokenID is the verified API token's record, set only for that credential.
	TokenID string
}

type contextKey struct{}

func PrincipalFrom(ctx context.Context) (Principal, bool) {
	value, ok := ctx.Value(contextKey{}).(Principal)
	return value, ok
}

func WithPrincipal(ctx context.Context, principal Principal) context.Context {
	return context.WithValue(ctx, contextKey{}, principal)
}

type Claims struct {
	Email      string   `json:"email"`
	Tenant     string   `json:"tenant"`
	Roles      []string `json:"roles"`
	Groups     []string `json:"groups"`
	Namespaces []string `json:"namespaces"`
	Nonce      string   `json:"nonce"`
	// EmailVerified is nil when the issuer does not say.
	EmailVerified *bool `json:"email_verified,omitempty"`
	// FederatedClaims names the upstream connector a broker such as Dex used
	// (requested with the "federated:id" scope).
	FederatedClaims struct {
		ConnectorID string `json:"connector_id"`
		UserID      string `json:"user_id"`
	} `json:"federated_claims"`
	jwt.RegisteredClaims
}

type Config struct {
	Issuer   string
	Audience string
	JWKSURL  string
	Tenant   string
	// GroupRoles maps identity-provider groups (LDAP groups, GitHub teams,
	// SAML group attributes, via Dex's "groups" claim) to platform roles.
	GroupRoles map[string]string
	// SingleTenantIssuer declares that this issuer serves only Tenant, so a
	// token without a tenant claim (Dex cannot add one) belongs to it. A
	// token that names a different tenant is still rejected.
	SingleTenantIssuer bool
}

type Verifier struct {
	config  Config
	client  *http.Client
	mu      sync.RWMutex
	keys    map[string]*rsa.PublicKey
	expires time.Time
}

func New(config Config) *Verifier {
	return &Verifier{config: config, client: &http.Client{Timeout: 5 * time.Second}, keys: make(map[string]*rsa.PublicKey)}
}

// Middleware authenticates requests: OIDC bearer tokens for people, the
// internal platform token for in-cluster services. Authorization (role
// checks) happens in RBAC, which runs on every deployment profile.
func (v *Verifier) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if publicPath(r.Method, r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		if _, ok := PrincipalFrom(r.Context()); ok {
			next.ServeHTTP(w, r)
			return
		}
		token := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		if token == "" {
			if cookie, err := r.Cookie(SessionCookieName); err == nil {
				token = cookie.Value
			}
		}
		if token == "" {
			if !strings.HasPrefix(r.URL.Path, "/api/") {
				http.Redirect(w, r, "/auth/login?return_to="+url.QueryEscape(r.URL.RequestURI()), http.StatusFound)
				return
			}
			deny(w, http.StatusUnauthorized, "missing bearer token")
			return
		}
		if service, ok := servicePrincipal(token); ok {
			next.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), service)))
			return
		}
		principal, err := v.Verify(r.Context(), token)
		if err != nil {
			deny(w, http.StatusUnauthorized, "invalid bearer token")
			return
		}
		next.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), principal)))
	})
}

func publicPath(method, path string) bool {
	if method == http.MethodGet || method == http.MethodHead {
		if strings.HasPrefix(path, "/_next/") || strings.HasPrefix(path, "/fonts/") || strings.HasPrefix(path, "/vendor/highlight/") || strings.HasPrefix(path, "/__next.") {
			return true
		}
		switch strings.TrimSuffix(path, "/") {
		case "", "/login", "/api-docs", "/index.txt", "/login.txt", "/api-docs.txt", "/logo.svg", "/favicon.svg", "/favicon-cobalt.svg", "/icons.svg", "/api/v1/health", "/api/v1/ready", "/api/v1/site", "/api/openapi.json":
			return true
		}
		if strings.HasPrefix(path, "/login/__next.") || strings.HasPrefix(path, "/api-docs/__next.") {
			return true
		}
		if path == "/api/v1/blogs" || strings.HasPrefix(path, "/api/v1/blogs/") || strings.HasPrefix(path, "/media/blog/") {
			return true
		}
	}
	return strings.HasPrefix(path, "/auth/")
}

// servicePrincipal matches the shared internal token that platform services
// use to report state back to the control plane.
func servicePrincipal(bearer string) (Principal, bool) {
	token := os.Getenv("KIONGA_INTERNAL_TOKEN")
	if token == "" || subtle.ConstantTimeCompare([]byte(bearer), []byte(token)) != 1 {
		return Principal{}, false
	}
	return Principal{Subject: "internal-service", Roles: []string{RoleService}}, true
}

// RBAC authorizes every API request. Identity comes from the OIDC middleware
// when it ran; otherwise the internal service token or the local development
// principal (role from KIONGA_LOCAL_ROLE, admin by default) applies. The
// resolved principal is placed on the context so handlers attribute actions.
func RBAC(next http.Handler) http.Handler {
	return RBACWithResolver(next, nil)
}

// AccessResolver returns the administrator-managed access profile of a
// principal's subject. A missing profile is deny-by-default for normal users.
// ok is false only when the subject certainly has no profile; a profile that
// could not be read is an error, and the request is refused.
type AccessResolver func(Principal) (roles, services, projectIDs []string, disabled bool, ok bool, err error)

// ErrTokenWithdrawn is what an AccessResolver returns for an API token that was
// revoked, together with its owner's profile, after the request presented it.
var ErrTokenWithdrawn = errors.New("the API token was revoked")

func denyUnresolved(w http.ResponseWriter, err error) {
	w.Header().Set("Cache-Control", "no-store")
	if errors.Is(err, ErrTokenWithdrawn) {
		deny(w, http.StatusUnauthorized, "invalid API token")
		return
	}
	log.Printf("access: checking the caller's access failed, refusing the request: %q", err.Error())
	deny(w, http.StatusServiceUnavailable, "could not check your access, try again")
}

func RBACWithResolver(next http.Handler, resolve AccessResolver) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if (!strings.HasPrefix(path, "/api/") && !strings.HasPrefix(path, "/workspaces/")) || path == "/api/v1/health" || path == "/api/v1/ready" || path == "/api/v1/site" || path == "/api/openapi.json" {
			next.ServeHTTP(w, r)
			return
		}
		if publicRead(r.Method, path) {
			// Open to everyone, so nobody's access is looked up and a failed
			// lookup cannot close it. The role of whoever sent the request is
			// unchecked here and must not reach the handler.
			next.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), Principal{})))
			return
		}
		principal, ok := PrincipalFrom(r.Context())
		if !ok {
			bearer := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
			if service, matched := servicePrincipal(bearer); matched {
				principal = service
			} else {
				role := strings.TrimSpace(os.Getenv("KIONGA_LOCAL_ROLE"))
				if role == "" {
					role = RoleAdmin
				}
				principal = Principal{Subject: "local-dev", Roles: []string{role}}
			}
			r = r.WithContext(WithPrincipal(r.Context(), principal))
		}
		if resolve != nil && principal.Credential == "api_token" {
			// A token never outlives or outreaches its owner: re-read the
			// owner's profile on every request so suspension, removed
			// services and a changed role apply immediately. Owners without a
			// profile are identity-provider administrators; their token keeps
			// its own scopes (removing a profile revokes the subject's tokens).
			roles, services, _, disabled, found, err := resolve(principal)
			if err != nil {
				denyUnresolved(w, err)
				return
			}
			if found {
				if disabled {
					deny(w, http.StatusForbidden, "the owner of this API token is suspended")
					return
				}
				if !slices.Contains(roles, RoleAdmin) && !slices.Contains(roles, RoleOperator) {
					principal.Services = intersect(principal.Services, services)
				}
				// Never nil here: a profile that names no role permits nothing.
				principal.OwnerRoles = append([]string{}, roles...)
				r = r.WithContext(WithPrincipal(r.Context(), principal))
			}
		}
		if resolve != nil && principal.Subject != "" && !hasRole(principal, RoleService) && principal.Credential != "api_token" {
			roles, services, projectIDs, disabled, found, err := resolve(principal)
			if err != nil {
				denyUnresolved(w, err)
				return
			}
			if found {
				principal.Roles, principal.Services, principal.ProjectIDs = roles, services, projectIDs
				principal.Disabled, principal.Provisioned = disabled, true
				r = r.WithContext(WithPrincipal(r.Context(), principal))
			}
		}
		if !Allowed(principal, r.Method, path) {
			deny(w, http.StatusForbidden, "access is not provisioned for this service")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (v *Verifier) Verify(ctx context.Context, raw string) (Principal, error) {
	claims, err := v.verifyClaims(ctx, raw)
	if err != nil {
		return Principal{}, err
	}
	return v.principalFromClaims(claims), nil
}

func (v *Verifier) principalFromClaims(claims *Claims) Principal {
	roles := rolesFromClaims(claims, v.config.GroupRoles)
	if len(roles) == 0 {
		// Signed in, but no directory group grants a role: an unprovisioned
		// user. That reaches only /me, the access-request flow and personal
		// settings until an administrator (or open sign-up) creates a
		// profile with services.
		roles = []string{RoleUser}
	}
	return Principal{Subject: claims.Subject, Email: claims.Email, Tenant: claims.Tenant,
		Roles: roles, Groups: claims.Groups,
		Namespaces: claims.Namespaces, Connector: claims.FederatedClaims.ConnectorID,
		EmailVerified: claims.EmailVerified != nil && *claims.EmailVerified}
}

// verifyClaims checks signature, issuer, audience, expiry and tenant and
// returns the raw claims (the browser login also needs the nonce).
func (v *Verifier) verifyClaims(ctx context.Context, raw string) (*Claims, error) {
	claims := &Claims{}
	options := []jwt.ParserOption{jwt.WithExpirationRequired(), jwt.WithIssuedAt(), jwt.WithIssuer(v.config.Issuer)}
	if v.config.Audience != "" {
		options = append(options, jwt.WithAudience(v.config.Audience))
	}
	token, err := jwt.ParseWithClaims(raw, claims, func(token *jwt.Token) (any, error) {
		if token.Method.Alg() != jwt.SigningMethodRS256.Alg() {
			return nil, errors.New("only RS256 is accepted")
		}
		kid, _ := token.Header["kid"].(string)
		return v.key(ctx, kid)
	}, options...)
	if err != nil || !token.Valid {
		return nil, errors.New("token validation failed")
	}
	// Profiles are stored without surrounding spaces. Such a subject would
	// never be found suspended, and must not be taken for the person whose
	// name is left when the spaces go.
	if claims.Subject != store.CanonicalSubject(claims.Subject) {
		return nil, errors.New("subject starts or ends with a space")
	}
	if v.config.SingleTenantIssuer && claims.Tenant == "" {
		claims.Tenant = v.config.Tenant
	}
	if v.config.Tenant != "" && claims.Tenant != v.config.Tenant {
		return nil, errors.New("tenant mismatch")
	}
	return claims, nil
}

// rolesFromClaims: a dedicated "roles" claim wins. Otherwise groups map to
// roles through groupRoles (e.g. "ml-admins" -> "admin"); a group already
// named like a platform role still counts, as before. Duplicates are dropped.
func rolesFromClaims(claims *Claims, groupRoles map[string]string) []string {
	if len(claims.Roles) > 0 {
		return claims.Roles
	}
	seen, roles := map[string]bool{}, []string{}
	for _, group := range claims.Groups {
		role, mapped := groupRoles[group]
		if !mapped && knownRole(group) {
			role, mapped = group, true
		}
		if mapped && !seen[role] {
			seen[role] = true
			roles = append(roles, role)
		}
	}
	return roles
}

func knownRole(name string) bool {
	switch name {
	case RoleAdmin, RoleOperator, RoleEngineer, RoleUser, RoleViewer:
		return true
	}
	return false
}

func (v *Verifier) key(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	v.mu.RLock()
	key, valid := v.keys[kid], time.Now().Before(v.expires)
	v.mu.RUnlock()
	if key != nil && valid {
		return key, nil
	}
	if err := v.refresh(ctx); err != nil {
		return nil, err
	}
	v.mu.RLock()
	defer v.mu.RUnlock()
	key = v.keys[kid]
	if key == nil {
		return nil, errors.New("signing key not found")
	}
	return key, nil
}

func (v *Verifier) refresh(ctx context.Context) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, v.config.JWKSURL, nil)
	if err != nil {
		return err
	}
	response, err := v.client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("JWKS returned %d", response.StatusCode)
	}
	var document struct {
		Keys []struct {
			KID string `json:"kid"`
			KTY string `json:"kty"`
			N   string `json:"n"`
			E   string `json:"e"`
		} `json:"keys"`
	}
	if err := json.NewDecoder(response.Body).Decode(&document); err != nil {
		return err
	}
	keys := make(map[string]*rsa.PublicKey)
	for _, item := range document.Keys {
		if item.KTY != "RSA" {
			continue
		}
		modulus, err := base64.RawURLEncoding.DecodeString(item.N)
		if err != nil {
			continue
		}
		exponent, err := base64.RawURLEncoding.DecodeString(item.E)
		if err != nil {
			continue
		}
		e := 0
		for _, value := range exponent {
			e = e<<8 + int(value)
		}
		keys[item.KID] = &rsa.PublicKey{N: new(big.Int).SetBytes(modulus), E: e}
	}
	if len(keys) == 0 {
		return errors.New("JWKS contained no usable RSA keys")
	}
	v.mu.Lock()
	v.keys, v.expires = keys, time.Now().Add(10*time.Minute)
	v.mu.Unlock()
	return nil
}

// engineerWrite lists what the engineer role may mutate: the ML lifecycle,
// but not platform configuration (connections stay admin/operator-only).
var engineerWrite = []string{
	"/api/v1/projects", "/api/v1/pipelines", "/api/v1/models", "/api/v1/agents", "/api/v1/agent-designs", "/api/v1/agent-versions", "/api/v1/agent-evaluations", "/api/v1/agent-approvals", "/api/v1/agent-definitions", "/api/v1/agent-teams", "/api/v1/team-runs", "/api/v1/langflow-workspaces", "/api/v1/langflow-snapshots", "/api/v1/knowledge-bases", "/api/v1/rags", "/api/v1/agent-api-connections",
	"/api/v1/tools", "/api/v1/features", "/api/v1/traces", "/api/v1/functions", "/api/v1/applications", "/api/v1/images",
	"/api/v1/realtime", "/api/v1/datasets",
}

// serviceWrite lists the reporting paths in-platform services need: session
// traces, pipeline step transitions, materialization reports and realtime
// stream statistics.
var serviceWrite = []string{
	"/api/v1/traces", "/api/v1/pipelines/runs", "/api/v1/features", "/api/v1/realtime",
}

var userWrite = []string{
	"/api/v1/projects", "/api/v1/pipelines", "/api/v1/models", "/api/v1/agent-designs", "/api/v1/agent-versions", "/api/v1/agent-evaluations", "/api/v1/agent-approvals", "/api/v1/agent-definitions", "/api/v1/agent-teams", "/api/v1/team-runs", "/api/v1/agents", "/api/v1/langflow-workspaces", "/api/v1/knowledge-bases", "/api/v1/rags", "/api/v1/agent-api-connections",
	"/api/v1/tools", "/api/v1/features", "/api/v1/traces", "/api/v1/functions", "/api/v1/applications", "/api/v1/images",
	"/api/v1/realtime", "/api/v1/datasets",
}

func Allowed(principal Principal, method, path string) bool {
	if principal.Disabled {
		return false
	}
	if principal.OwnerRoles != nil {
		// An API token needs both its own scopes and its owner's role to
		// allow the request.
		owner := principal
		owner.Roles, owner.OwnerRoles = principal.OwnerRoles, nil
		if !Allowed(owner, method, path) {
			return false
		}
	}
	if (strings.HasPrefix(path, "/api/v1/rags") || strings.HasPrefix(path, "/api/v1/agent-designs") || strings.HasPrefix(path, "/api/v1/agent-versions") || strings.HasPrefix(path, "/api/v1/agent-evaluations") || strings.HasPrefix(path, "/api/v1/agent-approvals") || strings.HasPrefix(path, "/api/v1/agent-definitions") || strings.HasPrefix(path, "/api/v1/agent-teams") || strings.HasPrefix(path, "/api/v1/team-runs")) && hasRole(principal, RoleService) {
		return false
	}
	if strings.HasPrefix(path, "/workspaces/") || (strings.HasPrefix(path, "/api/v1/workspaces/") && (strings.HasSuffix(path, "/launch") || strings.HasSuffix(path, "/start") || strings.HasSuffix(path, "/stop"))) {
		if principal.Credential == "api_token" || hasRole(principal, RoleService) || hasRole(principal, RoleViewer) {
			return false
		}
		if hasRole(principal, RoleUser) {
			return principal.Provisioned && hasService(principal.Services, serviceForPath(path))
		}
		return hasRole(principal, RoleAdmin) || hasRole(principal, RoleOperator) || hasRole(principal, RoleEngineer)
	}
	if strings.HasPrefix(path, "/api/v1/admin/") {
		return hasRole(principal, RoleAdmin) || hasRole(principal, RoleOperator)
	}
	// Self-service IAM reads (catalog, explain, effective access). The
	// handlers restrict questions about other principals to administrators.
	if strings.HasPrefix(path, "/api/v1/iam/") {
		return method == http.MethodGet && !hasRole(principal, RoleService) && len(principal.Roles) > 0
	}
	// The editorial workspace authorizes with its own membership and session
	// (httpapi/editorial.go); platform roles neither grant nor deny it, but
	// machine identities and API tokens never reach it.
	if strings.HasPrefix(path, "/api/v1/editorial/") {
		return principal.Subject != "" && !hasRole(principal, RoleService) && principal.Credential != "api_token"
	}
	if publicRead(method, path) {
		return true
	}
	if strings.HasPrefix(path, "/api/v1/settings/") {
		return !hasRole(principal, RoleService) && principal.Credential != "api_token" && len(principal.Roles) > 0
	}
	if path == "/api/v1/access-requests" && (method == http.MethodGet || method == http.MethodPost) {
		return !hasRole(principal, RoleService) && len(principal.Roles) > 0
	}
	read := method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions
	for _, role := range principal.Roles {
		switch role {
		case RoleAdmin, RoleOperator:
			return true
		case RoleUser:
			if path == "/api/v1/me" || path == "/api/v1/workspaces" || path == "/api/v1/project-options" {
				return true
			}
			if !read && machineReportingPath(path) {
				return false
			}
			return principal.Provisioned && hasService(principal.Services, serviceForPath(path)) &&
				(read || hasAnyPrefix(path, userWrite) || strings.HasPrefix(path, "/workspaces/") ||
					(strings.HasPrefix(path, "/api/v1/langflow-snapshots/") && strings.HasSuffix(path, "/invoke")))
		case RoleViewer:
			if read {
				return true
			}
		case RoleEngineer:
			if read || hasAnyPrefix(path, engineerWrite) {
				return true
			}
		case RoleService:
			if strings.HasPrefix(path, "/workspaces/") {
				return false
			}
			if method == http.MethodPost && (path == "/api/v1/models" || (strings.HasPrefix(path, "/api/v1/agents/") && strings.HasSuffix(path, "/invoke"))) {
				return true
			}
			if read || hasAnyPrefix(path, serviceWrite) {
				return true
			}
		}
	}
	return false
}

// publicRead reports the API reads that need no identity: published articles.
func publicRead(method, path string) bool {
	return method == http.MethodGet && (path == "/api/v1/blogs" || strings.HasPrefix(path, "/api/v1/blogs/"))
}

func machineReportingPath(path string) bool {
	return path == "/api/v1/traces" ||
		(strings.HasPrefix(path, "/api/v1/pipelines/runs/") && (strings.HasSuffix(path, "/steps") || strings.HasSuffix(path, "/logs"))) ||
		(strings.HasPrefix(path, "/api/v1/features/") && strings.HasSuffix(path, "/materialized")) ||
		strings.HasPrefix(path, "/api/v1/realtime/")
}

func hasRole(principal Principal, expected string) bool {
	for _, role := range principal.Roles {
		if role == expected {
			return true
		}
	}
	return false
}

func hasService(services []string, expected string) bool {
	if expected == "" {
		return false
	}
	for _, service := range services {
		if service == expected {
			return true
		}
	}
	return false
}

// ServiceForPath names the service a user needs for a path, "" when none.
func ServiceForPath(path string) string { return serviceForPath(path) }

func serviceForPath(path string) string {
	switch {
	case strings.HasPrefix(path, "/workspaces/workbench/"):
		return "workbench"
	case strings.HasPrefix(path, "/workspaces/ide/"):
		return "ide"
	case strings.HasPrefix(path, "/workspaces/langflow/"):
		return "langflow"
	case strings.HasPrefix(path, "/api/v1/workspaces/workbench/"):
		return "workbench"
	case strings.HasPrefix(path, "/api/v1/workspaces/ide/"):
		return "ide"
	case strings.HasPrefix(path, "/api/v1/workspaces/langflow/"):
		return "langflow"
	case strings.HasPrefix(path, "/api/v1/langflow-workspaces"):
		return "langflow"
	case strings.HasPrefix(path, "/api/v1/langflow-snapshots"):
		return "langflow"
	case strings.HasPrefix(path, "/api/v1/knowledge-bases"), strings.HasPrefix(path, "/api/v1/rags"):
		return "langflow"
	case strings.HasPrefix(path, "/api/v1/agent-api-connections"):
		return "langflow"
	case strings.HasPrefix(path, "/api/v1/datasets"):
		return "langflow"
	case strings.HasPrefix(path, "/api/v1/registered-storage"):
		return "langflow"
	case path == "/api/v1/dashboard", path == "/api/v1/onboarding/readiness", path == "/api/v1/events":
		return "overview"
	case strings.HasPrefix(path, "/api/v1/project-templates"):
		return "projects"
	case strings.HasPrefix(path, "/api/v1/projects/") && strings.HasSuffix(path, "/repository"):
		return "git"
	case strings.HasPrefix(path, "/api/v1/projects"):
		return "projects"
	case strings.HasPrefix(path, "/api/v1/pipelines"), strings.HasPrefix(path, "/api/v1/logs"):
		return "pipelines"
	case strings.HasPrefix(path, "/api/v1/models"):
		return "models"
	case strings.HasPrefix(path, "/api/v1/agents"), strings.HasPrefix(path, "/api/v1/agent-designs"), strings.HasPrefix(path, "/api/v1/agent-versions"), strings.HasPrefix(path, "/api/v1/agent-evaluations"), strings.HasPrefix(path, "/api/v1/agent-approvals"), strings.HasPrefix(path, "/api/v1/agent-definitions"), strings.HasPrefix(path, "/api/v1/agent-teams"), strings.HasPrefix(path, "/api/v1/team-runs"), strings.HasPrefix(path, "/api/v1/traces"):
		return "agents"
	case strings.HasPrefix(path, "/api/v1/features"):
		return "features"
	case strings.HasPrefix(path, "/api/v1/storage"):
		return "storage"
	case strings.HasPrefix(path, "/api/v1/realtime"):
		return "realtime"
	case strings.HasPrefix(path, "/api/v1/catalog"), strings.HasPrefix(path, "/api/v1/tools"), strings.HasPrefix(path, "/api/v1/prompts"):
		return "catalog"
	case strings.HasPrefix(path, "/api/v1/components"), strings.HasPrefix(path, "/api/v1/connections"), strings.HasPrefix(path, "/api/v1/observability"):
		return "platform"
	case strings.HasPrefix(path, "/api/v1/functions"):
		return "functions"
	case strings.HasPrefix(path, "/api/v1/applications"):
		return "applications"
	case strings.HasPrefix(path, "/api/v1/images"):
		return "images"
	}
	return ""
}

func hasAnyPrefix(path string, prefixes []string) bool {
	for _, prefix := range prefixes {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

// Permissions summarizes what a principal may do, keyed the way the console
// gates its controls. Derived from Allowed so the UI can never drift from
// what the API actually enforces.
func Permissions(principal Principal) map[string]bool {
	return map[string]bool{
		"projects_write":     Allowed(principal, http.MethodPost, "/api/v1/projects"),
		"pipelines_write":    Allowed(principal, http.MethodPost, "/api/v1/pipelines/submit"),
		"models_write":       Allowed(principal, http.MethodPost, "/api/v1/models"),
		"agents_write":       Allowed(principal, http.MethodPost, "/api/v1/agents"),
		"tools_write":        Allowed(principal, http.MethodPost, "/api/v1/tools"),
		"features_write":     Allowed(principal, http.MethodPost, "/api/v1/features"),
		"functions_write":    Allowed(principal, http.MethodPost, "/api/v1/functions"),
		"applications_write": Allowed(principal, http.MethodPost, "/api/v1/applications"),
		"images_write":       Allowed(principal, http.MethodPost, "/api/v1/images"),
		"git_write":          Allowed(principal, http.MethodPut, "/api/v1/projects/example/repository"),
		"connections_write":  Allowed(principal, http.MethodPost, "/api/v1/connections"),
		"access_manage":      Allowed(principal, http.MethodPut, "/api/v1/admin/users/example"),
		"iam_manage":         Allowed(principal, http.MethodPut, "/api/v1/admin/iam/policies/example"),
	}
}

func deny(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": http.StatusText(status), "message": message})
}

// intersect returns the values of scoped that are also in granted, in order.
func intersect(scoped, granted []string) []string {
	result := make([]string, 0, len(scoped))
	for _, value := range scoped {
		if slices.Contains(granted, value) {
			result = append(result, value)
		}
	}
	return result
}
