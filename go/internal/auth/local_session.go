package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"log"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

const localSessionCookie = "kionga_local_session"

// LocalAccounts verifies administrator-provisioned password logins. The
// bootstrap administrator from KIONGA_LOCAL_USERNAME/PASSWORD always works;
// other subjects are normal users whose role and grants come from UserAccess.
type LocalAccounts interface {
	VerifyLocalAccount(subject, password string) bool
	LocalAccountActive(subject string) bool
}

// LocalSessionStore holds local sessions where every gateway replica can see
// them: the gateway's own store (PostgreSQL when there is more than one
// replica). A session issued by one replica is then valid on all of them,
// and signing out on one revokes it on all of them.
//
// Sessions are stored under the SHA-256 of the cookie's random token, never
// the token, so reading the store does not yield a usable session. Any error
// is treated as "not signed in": an unreachable store never lets a request
// through.
//
// The same store counts failed sign-ins per account, so the throttle is one
// limit across all replicas rather than one per replica.
type LocalSessionStore interface {
	CreateLocalSession(ctx context.Context, tokenHash, subject string, expires time.Time) error
	// LocalSession returns found=false for an unknown or revoked session.
	LocalSession(ctx context.Context, tokenHash string) (subject string, expires time.Time, found bool, err error)
	RevokeLocalSession(ctx context.Context, tokenHash string) error
	// ReserveSignInAttempt atomically decides, through admit, whether an
	// attempt for the account hash may go ahead and, if so, counts it as a
	// failure; a counter idle for more than window is passed as zero.
	ReserveSignInAttempt(ctx context.Context, account string, now time.Time, window time.Duration, admit func(failures int, last time.Time) bool) (admitted bool, failures int, last time.Time, err error)
	ClearSignInFailures(ctx context.Context, account string) error
}

const localSessionTTL = 8 * time.Hour

// localSessionKey is the store key for a session cookie value.
func localSessionKey(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// Failed sign-ins are throttled per account, not per client address: behind
// the TLS edge every request shares the proxy's address. After
// loginFreeFailures misses, each further attempt waits a doubling delay capped
// at loginMaxDelay, so guessing is slow while a locked-out user waits at most
// a minute. A counter is forgotten loginFailureTTL after its latest failure.
//
// The counters live in the shared store, so the limit holds across every
// gateway replica. Each attempt first reserves its place: in one atomic
// step the store checks the delay and counts the attempt as a failure, and
// only then is the password checked; a right password clears the count. So
// guesses sent in parallel, to one replica or many, are admitted no faster
// than the schedule allows. When the store cannot reserve or clear, the
// sign-in is refused with 503 and no password is checked unmetered. Sign-in
// needs the store to record the session anyway, so this locks out no one
// whom a working store would let in.
const (
	loginFreeFailures = 5
	loginMaxDelay     = time.Minute
	loginFailureTTL   = 15 * time.Minute
)

type loginFailures struct {
	count int
	last  time.Time
}

type LocalSessionManager struct {
	username string
	password string
	accounts LocalAccounts
	sessions LocalSessionStore
	now      func() time.Time
}

// loginAccountKey is the store key for a sign-in name: a SHA-256, so the
// store never holds what was typed into the form (which may be a mistyped
// password). The prefix keeps it apart from other hashes in the store.
func loginAccountKey(username string) string {
	sum := sha256.Sum256([]byte("kionga sign-in failures\x00" + username))
	return hex.EncodeToString(sum[:])
}

// NewLocalSessionManager keeps sessions in the given store, which must be the
// one every gateway replica shares.
func NewLocalSessionManager(username, password string, sessions LocalSessionStore, accounts ...LocalAccounts) *LocalSessionManager {
	if sessions == nil {
		panic("auth: local sessions need a session store")
	}
	manager := &LocalSessionManager{username: username, password: password, sessions: sessions,
		now: time.Now}
	if len(accounts) > 0 {
		manager.accounts = accounts[0]
	}
	return manager
}

// principalFor maps a session subject to its starting principal. The RBAC
// resolver later overlays the administrator-managed UserAccess profile.
func (s *LocalSessionManager) principalFor(subject string) Principal {
	if subject == s.username {
		role := os.Getenv("KIONGA_LOCAL_ROLE")
		if role == "" {
			role = RoleAdmin
		}
		return Principal{Subject: subject, Roles: []string{role}}
	}
	return Principal{Subject: subject, Roles: []string{RoleUser}}
}

func (s *LocalSessionManager) Handler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/auth/login":
			http.Redirect(w, r, "/login?return_to="+url.QueryEscape(safeReturnTo(r.URL.Query().Get("return_to"))), http.StatusFound)
			return
		case r.URL.Path == "/auth/local/login" && r.Method == http.MethodPost:
			s.login(w, r)
			return
		case r.URL.Path == "/auth/logout":
			s.logout(w, r)
			return
		case strings.HasPrefix(r.URL.Path, "/api/") && !publicPath(r.Method, r.URL.Path):
			if _, ok := PrincipalFrom(r.Context()); !ok {
				if service, matched := servicePrincipal(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")); matched {
					r = r.WithContext(WithPrincipal(r.Context(), service))
				} else if subject, ok := s.authenticated(r); !ok {
					deny(w, http.StatusUnauthorized, "Sign in to continue.")
					return
				} else {
					r = r.WithContext(WithPrincipal(r.Context(), s.principalFor(subject)))
				}
			}
		case localConsolePath(r.URL.Path):
			if _, ok := s.authenticated(r); !ok {
				http.Redirect(w, r, "/login?return_to="+url.QueryEscape(r.URL.RequestURI()), http.StatusFound)
				return
			}
		}
		if _, ok := PrincipalFrom(r.Context()); !ok {
			if subject, ok := s.authenticated(r); ok {
				r = r.WithContext(WithPrincipal(r.Context(), s.principalFor(subject)))
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *LocalSessionManager) verify(username, password string) bool {
	bootstrap := subtle.ConstantTimeCompare([]byte(username), []byte(s.username)) == 1 &&
		subtle.ConstantTimeCompare([]byte(password), []byte(s.password)) == 1
	if bootstrap {
		return true
	}
	return username != s.username && s.accounts != nil && s.accounts.VerifyLocalAccount(username, password)
}

func (s *LocalSessionManager) login(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		http.Redirect(w, r, "/login?error=invalid&return_to="+url.QueryEscape(safeReturnTo(r.FormValue("return_to"))), http.StatusFound)
		return
	}
	username := r.FormValue("username")
	account := loginAccountKey(username)
	wait, err := s.reserve(r.Context(), account)
	if err != nil {
		log.Printf("local sign-in: could not reserve the attempt in the shared store, refusing it: %q", err.Error())
		deny(w, http.StatusServiceUnavailable, "could not check sign-in attempts")
		return
	}
	if wait > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Round(time.Second).Seconds())+1))
		http.Redirect(w, r, "/login?error=throttled&return_to="+url.QueryEscape(safeReturnTo(r.FormValue("return_to"))), http.StatusSeeOther)
		return
	}
	if !s.verify(username, r.FormValue("password")) {
		// Already counted by the reservation.
		http.Redirect(w, r, "/login?error=invalid&return_to="+url.QueryEscape(safeReturnTo(r.FormValue("return_to"))), http.StatusFound)
		return
	}
	// A sign-in forgets the account's failures. The count is cleared before
	// the session is issued: a store that cannot clear it could not record
	// the session either, and no session is issued while old failures stand.
	if err := s.sessions.ClearSignInFailures(r.Context(), account); err != nil {
		log.Printf("local sign-in: could not clear the failed sign-in count: %q", err.Error())
		deny(w, http.StatusServiceUnavailable, "could not create session")
		return
	}
	token, err := randomToken(32)
	if err != nil {
		deny(w, http.StatusInternalServerError, "could not create session")
		return
	}
	now := s.now()
	expires := now.Add(localSessionTTL)
	if err := s.sessions.CreateLocalSession(r.Context(), localSessionKey(token), username, expires); err != nil {
		log.Printf("local sign-in: could not store the session: %v", err)
		deny(w, http.StatusServiceUnavailable, "could not create session")
		return
	}
	http.SetCookie(w, &http.Cookie{ // #nosec G124 -- Secure follows requestIsHTTPS(r)
		Name: localSessionCookie, Value: token, Path: "/", Expires: expires, MaxAge: int(localSessionTTL.Seconds()),
		HttpOnly: true, Secure: requestIsHTTPS(r), SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, safeReturnTo(r.FormValue("return_to")), http.StatusFound) // #nosec G710 -- target is safeReturnTo-sanitized
}

// reserve admits the account's next attempt, counting it as a failure, or
// returns how long the account must still wait. The decision and the count
// are one atomic step in the shared store.
func (s *LocalSessionManager) reserve(ctx context.Context, account string) (time.Duration, error) {
	now := s.now()
	var wait time.Duration
	admitted, _, _, err := s.sessions.ReserveSignInAttempt(ctx, account, now, loginFailureTTL, func(count int, last time.Time) bool {
		wait = failureDelay(loginFailures{count: count, last: last}, now)
		return wait <= 0
	})
	if err != nil || admitted {
		return 0, err
	}
	return wait, nil
}

// failureDelay is the wait a counter imposes at now.
func failureDelay(failed loginFailures, now time.Time) time.Duration {
	if failed.count < loginFreeFailures {
		return 0
	}
	delay := loginMaxDelay
	if shift := failed.count - loginFreeFailures; shift < 6 {
		delay = min(time.Second<<shift, loginMaxDelay)
	}
	return failed.last.Add(delay).Sub(now)
}

// requestIsHTTPS reports whether the browser reached the gateway over TLS,
// directly or through the TLS edge.
func requestIsHTTPS(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func (s *LocalSessionManager) logout(w http.ResponseWriter, r *http.Request) {
	if err := s.endSession(w, r); err != nil {
		deny(w, http.StatusServiceUnavailable, "could not end the session")
		return
	}
	http.Redirect(w, r, "/", http.StatusFound)
}

// endSession revokes the caller's local session for every replica and clears
// its cookie. The cookie is kept when revocation fails, so sign-out can be
// retried instead of reporting success while the session is still live.
func (s *LocalSessionManager) endSession(w http.ResponseWriter, r *http.Request) error {
	if cookie, err := r.Cookie(localSessionCookie); err == nil && cookie.Value != "" {
		if err := s.sessions.RevokeLocalSession(r.Context(), localSessionKey(cookie.Value)); err != nil {
			log.Printf("local sign-out: could not revoke the session: %v", err)
			return err
		}
	}
	http.SetCookie(w, &http.Cookie{Name: localSessionCookie, Value: "", Path: "/", MaxAge: -1, Expires: time.Unix(1, 0), HttpOnly: true, Secure: requestIsHTTPS(r), SameSite: http.SameSiteLaxMode}) // #nosec G124 -- Secure follows requestIsHTTPS(r)
	return nil
}

// authenticated returns the session subject. The session is looked up in the
// shared store on every request, so a sign-out on any replica applies at
// once. A provisioned account whose password login was removed loses its
// sessions on the next request. A store that cannot answer means not signed
// in.
func (s *LocalSessionManager) authenticated(r *http.Request) (string, bool) {
	cookie, err := r.Cookie(localSessionCookie)
	if err != nil || cookie.Value == "" {
		return "", false
	}
	key := localSessionKey(cookie.Value)
	subject, expires, found, err := s.sessions.LocalSession(r.Context(), key)
	if err != nil {
		log.Printf("local session check failed, treating the request as signed out: %v", err)
		return "", false
	}
	if !found || subject == "" || s.now().After(expires) {
		return "", false
	}
	if subject != s.username && (s.accounts == nil || !s.accounts.LocalAccountActive(subject)) {
		if err := s.sessions.RevokeLocalSession(r.Context(), key); err != nil {
			log.Printf("local session of a removed account could not be revoked: %v", err)
		}
		return "", false
	}
	return subject, true
}

func localConsolePath(path string) bool {
	return path == "/console" || strings.HasPrefix(path, "/console/") || path == "/workspace" || path == "/workspace/" || path == "/studio" || strings.HasPrefix(path, "/studio/") || strings.HasPrefix(path, "/workspaces/")
}
