package httpapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"time"

	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/store"
)

// streamAccessCheck is the longest an open stream sends without looking at the
// caller's access again. Tests shorten it.
var streamAccessCheck = 2 * time.Second

// streamLifetime ends a run's event stream, and the client connects again.
// Tests shorten it.
var streamLifetime = 5 * time.Minute

// streamSender returns a function that writes and flushes one piece of an open
// stream. A client that stops reading fails the write after
// streamWriteTimeout, so it cannot hold the handler or resume a stalled batch
// much later. The deadline is cleared again, because a stream may stay quiet
// for longer than that.
func streamSender(w http.ResponseWriter) func(text string) bool {
	controller := http.NewResponseController(w)
	deadline := func(at time.Time) bool {
		err := controller.SetWriteDeadline(at)
		return err == nil || errors.Is(err, http.ErrNotSupported)
	}
	return func(text string) bool {
		sent := deadline(time.Now().Add(streamWriteTimeout))
		if sent {
			_, err := io.WriteString(w, text)
			sent = err == nil && controller.Flush() == nil
		}
		// Clear it after a failure too. A deadline that stays set would break a
		// later write, so failing to clear it also ends the stream.
		return deadline(time.Time{}) && sent
	}
}

type credentialCheckKey struct{}

// withCredentialCheck lets an open stream verify a credential that only the
// sign-in layer can check. Each check reads the cluster, so calls closer than
// half of streamAccessCheck share a result. One request's handler calls it from
// one goroutine.
func withCredentialCheck(ctx context.Context, valid func() bool) context.Context {
	last, ok := time.Now(), true
	return context.WithValue(ctx, credentialCheckKey{}, func() bool {
		if ok && time.Since(last) >= streamAccessCheck/2 {
			ok, last = valid(), time.Now()
		}
		return ok
	})
}

// livePrincipal returns the caller with their current role, services and
// projects. Sign-in middleware resolves these once, when a request starts, so
// a response that stays open must ask again before it sends more. ok is false
// when the caller could no longer make a request for method and path, or when
// current access cannot be read. It never widens an API token's own scopes.
func (s *Server) livePrincipal(r *http.Request, method, path string) (p auth.Principal, ok bool) {
	p = principal(r)
	if valid, found := r.Context().Value(credentialCheckKey{}).(func() bool); found && !valid() {
		return p, false
	}
	if p.Subject == "" || slices.Contains(p.Roles, auth.RoleService) {
		return p, auth.Allowed(p, method, path)
	}
	access, err := s.store.AccessFor(p.Subject)
	found := err == nil
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return p, false
	}
	switch {
	case p.Credential == "api_token":
		if !s.tokenActive(p) || (found && access.Disabled) {
			return p, false
		}
		// The owner's profile only narrows a token, as in the sign-in
		// middleware. Projects are narrowed on each lookup.
		if found && access.Role != auth.RoleAdmin && access.Role != auth.RoleOperator {
			p.Services = slices.DeleteFunc(slices.Clone(p.Services), func(name string) bool {
				return !slices.Contains(access.Services, name)
			})
		}
	case found:
		p.Roles, p.Services, p.ProjectIDs = []string{access.Role}, access.Services, access.ProjectIDs
		p.Disabled, p.Provisioned = access.Disabled, true
	case p.Provisioned:
		return p, false // The profile was removed after the request started.
	}
	return p, auth.Allowed(p, method, path)
}

// liveRequest returns r with the caller from livePrincipal.
func (s *Server) liveRequest(r *http.Request) (*http.Request, bool) {
	if principal(r).Subject == "" {
		return r, true // No signed-in caller, so there is nothing to refresh.
	}
	p, ok := s.livePrincipal(r, r.Method, r.URL.Path)
	return r.WithContext(auth.WithPrincipal(r.Context(), p)), ok
}

// tokenActive looks the verified token up by its record. Resolving the secret
// again would write its last use on every check.
func (s *Server) tokenActive(p auth.Principal) bool {
	for _, token := range s.store.APITokensFor(p.Subject) {
		if token.ID == p.TokenID {
			return token.RevokedAt == nil && time.Now().Before(token.ExpiresAt)
		}
	}
	return false
}
