package httpapi

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/store"
)

// streamAccessCheck is how often a stream that is driven by its source, not by
// a polling loop, looks at the caller's access again. Tests shorten it.
var streamAccessCheck = 2 * time.Second

// liveRequest returns r with the caller's current role, services and projects.
// Sign-in middleware resolves them once, when a request starts, so a response
// that stays open must ask again before it sends more. ok is false when the
// same request would now be refused, or when current access cannot be read.
func (s *Server) liveRequest(r *http.Request) (live *http.Request, ok bool) {
	p := principal(r)
	if p.Subject == "" || slices.Contains(p.Roles, auth.RoleService) {
		return r, true
	}
	access, err := s.store.AccessFor(p.Subject)
	found := err == nil
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return r, false
	}
	if p.Credential == "api_token" {
		if !s.tokenActive(r, p.Subject) || (found && access.Disabled) {
			return r, false
		}
		// A token keeps its own scopes. The owner's profile only narrows them,
		// as in the sign-in middleware. Projects are narrowed on each lookup.
		if found && access.Role != auth.RoleAdmin && access.Role != auth.RoleOperator {
			p.Services = slices.DeleteFunc(slices.Clone(p.Services), func(name string) bool {
				return !slices.Contains(access.Services, name)
			})
		}
	} else if found {
		p.Roles, p.Services, p.ProjectIDs = []string{access.Role}, access.Services, access.ProjectIDs
		p.Disabled, p.Provisioned = access.Disabled, true
	} else if p.Provisioned {
		return r, false // The profile was removed after the request started.
	}
	if !auth.Allowed(p, r.Method, r.URL.Path) {
		return r, false
	}
	return r.WithContext(auth.WithPrincipal(r.Context(), p)), true
}

// tokenActive reports whether the request's API token is still valid. The token
// was verified when the request started, so its public prefix identifies it.
// Resolving it again would write its last use on every check.
func (s *Server) tokenActive(r *http.Request, subject string) bool {
	secret := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	for _, token := range s.store.APITokensFor(subject) {
		if strings.HasPrefix(secret, token.Prefix+"_") {
			return token.RevokedAt == nil && time.Now().Before(token.ExpiresAt)
		}
	}
	return false
}
