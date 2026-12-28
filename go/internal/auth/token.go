package auth

import (
	"errors"
	"log"
	"net/http"
	"strings"

	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

type APITokenResolver func(string) (api.APIToken, error)

// APITokenMiddleware resolves Kionga personal API keys before OIDC/local role
// middleware. Token principals remain scope-limited and are not expanded by
// the user's interactive-session grants; RBACWithResolver also limits them to
// what their owner's current role allows.
//
// resolve returns store.ErrNotFound for a key that is unknown, revoked or
// expired. Any other error means the keys could not be read: the key may be
// good, so the answer asks the caller to try again.
func APITokenMiddleware(resolve APITokenResolver, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bearer := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		if !strings.HasPrefix(bearer, "nxs_") {
			next.ServeHTTP(w, r)
			return
		}
		token, err := resolve(bearer)
		if errors.Is(err, store.ErrNotFound) {
			deny(w, http.StatusUnauthorized, "invalid API token")
			return
		}
		if err != nil {
			log.Printf("access: reading API tokens failed, refusing the request: %q", err.Error())
			w.Header().Set("Cache-Control", "no-store")
			deny(w, http.StatusServiceUnavailable, "could not check the API token, try again")
			return
		}
		principal := Principal{
			Subject: token.Subject, Roles: []string{RoleUser}, Services: token.Services,
			ProjectIDs: token.ProjectIDs, Provisioned: true, Credential: "api_token", TokenID: token.ID,
		}
		next.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), principal)))
	})
}
