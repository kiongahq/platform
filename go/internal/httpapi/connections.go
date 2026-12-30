package httpapi

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/kiongahq/platform/internal/integrations"
	"github.com/kiongahq/platform/internal/policy"
	"github.com/kiongahq/platform/internal/runtimeconfig"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

// connectionView is a connection as the API answers it. Version identifies the
// record that was shown; removal must name it.
type connectionView struct {
	api.Connection
	Version string `json:"version"`
}

func viewConnection(c api.Connection) connectionView {
	return connectionView{Connection: c, Version: store.ConnectionVersion(c)}
}

// activeConnection returns the connection that new operations of a kind use, or
// nil without one. With an error nobody can tell, so the address from the
// environment must not be used in its place.
func (s *Server) activeConnection(kind string) (*api.Connection, error) {
	connections, err := s.store.ConnectionsContext(context.Background())
	if err != nil {
		return nil, fmt.Errorf("%w: the active %s connection: %w", store.ErrUnavailable, kind, err)
	}
	return store.ActiveRuntime(connections, kind), nil
}

func newestActive(connections []api.Connection, kind string) *api.Connection {
	return store.ActiveRuntime(connections, kind)
}

func connectionToken(c api.Connection) (string, error) {
	if c.SecretRef == "none" {
		return "", nil
	}
	if !strings.HasPrefix(c.SecretRef, "env:") {
		return "", fmt.Errorf("Use none for an unauthenticated service, or env:VARIABLE for a gateway environment credential")
	}
	token, permitted := runtimeconfig.PlatformSecrets(c.Type).Resolve(c.SecretRef)
	if !permitted {
		return "", fmt.Errorf("This credential reference is not permitted; use env:KIONGA_PLATFORM_SECRET_<NAME> or list the variable in KIONGA_PLATFORM_SECRET_REFS")
	}
	if token == "" {
		return "", fmt.Errorf("The referenced credential is not available on the gateway")
	}
	return token, nil
}

var connectionHTTPClient = &http.Client{Timeout: 4 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}

// prefectClient returns the client for the active engine. Without an address
// every call fails, also when the connection could not be read.
func (s *Server) prefectClient() integrations.Prefect {
	client, _, err := s.activePrefect()
	if err != nil {
		log.Printf("pipelines: %v", err)
	}
	return client
}

// activePrefect also reports whether an engine is configured.
func (s *Server) activePrefect() (integrations.Prefect, bool, error) {
	c, err := s.activeConnection("prefect")
	if err != nil {
		return integrations.NewPrefect("", ""), false, err
	}
	return prefectFor(c), c != nil || os.Getenv("PREFECT_API_URL") != "", nil
}

// prefectFor returns the client for the active connection, or for
// PREFECT_API_URL when there is none.
func prefectFor(c *api.Connection) integrations.Prefect {
	base, token := os.Getenv("PREFECT_API_URL"), ""
	if c != nil {
		base = c.Endpoint
		var err error
		token, err = connectionToken(*c)
		if err != nil {
			base = ""
		}
	}
	return integrations.NewPrefect(base, token)
}

func (s *Server) prefectConfigured() bool {
	_, configured, err := s.activePrefect()
	if err != nil {
		log.Printf("pipelines: %v", err)
	}
	return configured
}

// prefectInUse reports whether c describes the Prefect that new runs use: the
// activated connection or, when none was activated, a connection to the
// address in PREFECT_API_URL.
func prefectInUse(connections []api.Connection, c api.Connection) bool {
	if c.Type != "prefect" {
		return false
	}
	if active := store.ActiveRuntime(connections, "prefect"); active != nil {
		return active.ID == c.ID
	}
	base := os.Getenv("PREFECT_API_URL")
	address := func(value string) string {
		return strings.TrimSuffix(strings.TrimRight(value, "/"), "/api")
	}
	return base != "" && address(c.Endpoint) == address(base)
}

// prefectEngine is the connection that describes the Prefect in use, or nil. Of
// several to the same address, the one checked last knows most.
func prefectEngine(connections []api.Connection) *api.Connection {
	var found *api.Connection
	for i, c := range connections {
		if prefectInUse(connections, c) && (found == nil || c.CheckedAt != nil && (found.CheckedAt == nil || c.CheckedAt.After(*found.CheckedAt))) {
			found = &connections[i]
		}
	}
	return found
}

// connectionSecretIssue is the credential reference rule create and update
// share: an env: reference must be one the platform scope permits, so the
// gateway's own secrets can never be attached to a connection.
func connectionSecretIssue(req api.CreateConnectionRequest) string {
	if strings.HasPrefix(req.SecretRef, "env:") && !runtimeconfig.PlatformSecrets(req.Type).Permits(req.SecretRef) {
		return "Use env:KIONGA_PLATFORM_SECRET_<NAME>, or list the variable in KIONGA_PLATFORM_SECRET_REFS. The gateway's own secrets cannot be referenced."
	}
	return ""
}

func (s *Server) findConnection(id string) *api.Connection {
	for _, item := range s.store.Connections() {
		if item.ID == id {
			copy := item
			return &copy
		}
	}
	return nil
}

// verifyRuntime runs the checks a connection must pass to drive new
// operations: a runtime service, a resolvable credential, no pipeline in
// flight and a reachable service. It writes the refusal and reports false.
func (s *Server) verifyRuntime(w http.ResponseWriter, r *http.Request, c api.Connection) bool {
	if c.Type != "prefect" && c.Type != "openfaas" {
		writeError(w, 422, "monitor_only", "This connection monitors availability. Configure its deployment settings to change its runtime.")
		return false
	}
	if _, err := connectionToken(c); err != nil {
		writeError(w, 422, "credential_unavailable", err.Error())
		return false
	}
	if s.runsInFlight() {
		writeError(w, 409, "runs_active", "Wait for running and queued pipelines to finish before changing runtimes.")
		return false
	}
	if err := checkConnection(r, c); err != nil {
		writeError(w, 422, "connection_failed", err.Error())
		return false
	}
	// The runs check above only refuses early, before the service check. A
	// pipeline submitted after it is caught by the store, which checks for
	// runs in flight in the same step as the runtime write, under a lock that
	// pipeline submission shares (store.ErrRunsActive, writeRuntimeError).
	return true
}

// writeRuntimeError answers the refusals a runtime write can return from the
// store. It reports false when err is none of them.
func writeRuntimeError(w http.ResponseWriter, err error) bool {
	switch {
	case errors.Is(err, store.ErrRunsActive):
		writeError(w, http.StatusConflict, "runs_active", "Wait for running and queued pipelines to finish before changing runtimes.")
	case errors.Is(err, store.ErrConnectionChanged):
		writeError(w, http.StatusConflict, "connection_changed", err.Error())
	default:
		return false
	}
	return true
}

// shownVersion reads the version of the connection the person was shown
// (?version=). An edit or a removal without one is refused: the gateway could
// not tell whether that person has seen the record as it is now. outcome says
// what did not happen, such as "Nothing was saved."
func shownVersion(w http.ResponseWriter, r *http.Request, outcome string) (string, bool) {
	version := r.URL.Query().Get("version")
	if version == "" {
		writeError(w, http.StatusConflict, "version_required", outcome+" Read the connection and send its version, so that only the record you saw is changed.")
	}
	return version, version != ""
}

// writeConnectionChanged refuses an edit or a removal of a record that changed
// since the person was shown it, and sends the current one, as the list shows
// it, so that they can decide again.
func (s *Server) writeConnectionChanged(w http.ResponseWriter, id, outcome string) {
	latest := s.findConnection(id)
	if latest == nil {
		writeError(w, http.StatusNotFound, "not_found", "Connection not found")
		return
	}
	writeJSON(w, http.StatusConflict, map[string]any{"error": "connection_changed", "message": "This connection changed after you opened it. " + outcome, "latest": viewConnection(*latest)})
}

func (s *Server) runsInFlight() bool {
	for _, run := range s.store.Runs() {
		if run.Status == "queued" || run.Status == "running" {
			return true
		}
	}
	return false
}

func (s *Server) activateConnection(w http.ResponseWriter, r *http.Request) {
	c := s.findConnection(r.PathValue("id"))
	if c == nil {
		writeError(w, 404, "not_found", "Connection not found")
		return
	}
	if decision := s.authorize(r, policy.InfraProvision, policy.ConnectionResource(c.ID)); !decision.Allowed {
		writeDenied(w, decision)
		return
	}
	if !s.verifyRuntime(w, r, *c) {
		return
	}
	// The store activates only the target verified above, and only while no
	// pipeline is in flight.
	item, err := s.store.ActivateConnection(*c, actor(r))
	if writeRuntimeError(w, err) {
		return
	}
	writeMutation(w, viewConnection(item), err, http.StatusOK)
}

// updateConnection replaces a connection's name, service, address and
// credential reference under the rules of create. A connection that has been
// activated as a runtime keeps its activation: it cannot change service, and
// a new address or credential is saved only after it passes the same checks
// as activation, so new operations never reach a target nobody verified. A
// connection that was never activated returns to pending when its target
// changes, until it is tested again.
//
// The request names the version that person was shown, as for a removal. The
// store compares it in the same step as the write, so an edit never overwrites
// what somebody saved since.
func (s *Server) updateConnection(w http.ResponseWriter, r *http.Request) {
	var req api.CreateConnectionRequest
	if err := decode(r, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	current := s.findConnection(r.PathValue("id"))
	if current == nil {
		writeError(w, http.StatusNotFound, "not_found", "Connection not found")
		return
	}
	if decision := s.authorize(r, policy.InfraProvision, policy.ConnectionResource(current.ID)); !decision.Allowed {
		writeDenied(w, decision)
		return
	}
	const outcome = "Nothing was saved."
	version, ok := shownVersion(w, r, outcome)
	if !ok {
		return
	}
	if err := store.ValidateConnectionRequest(req); err != nil {
		writeError(w, http.StatusUnprocessableEntity, "validation_error", err.Error())
		return
	}
	if message := connectionSecretIssue(req); message != "" {
		writeError(w, http.StatusUnprocessableEntity, "invalid_request", message)
		return
	}
	// Refused here too, so that an outdated edit sends nothing to a service.
	if store.ConnectionVersion(*current) != version {
		s.writeConnectionChanged(w, current.ID, outcome)
		return
	}
	verified := false
	if current.ActivatedAt != nil && store.ConnectionTargetChanged(*current, req) {
		if req.Type != current.Type {
			writeError(w, http.StatusConflict, "active_runtime", store.ErrConnectionTypeLocked.Error())
			return
		}
		candidate := *current
		candidate.Endpoint, candidate.SecretRef = req.Endpoint, req.SecretRef
		if !s.verifyRuntime(w, r, candidate) {
			return
		}
		verified = true
	}
	item, err := s.store.UpdateConnection(current.ID, version, req, verified, actor(r))
	// Somebody edited, checked or activated it after the read above.
	if errors.Is(err, store.ErrConnectionChanged) {
		s.writeConnectionChanged(w, current.ID, outcome)
		return
	}
	// A pipeline submitted after the checks above: nothing was saved.
	if writeRuntimeError(w, err) {
		return
	}
	writeMutation(w, viewConnection(item), err, http.StatusOK)
}

// removeConnection removes a connection a person asked to remove. The request
// names the version that person was shown (?version=), so a confirmation given
// for an older record never removes what somebody saved since. The store
// compares it, and refuses the active runtime, which pipelines and functions
// depend on, in the same step as the removal. Only the record goes: the service and the gateway
// variable that holds its credential are left as they are.
func (s *Server) removeConnection(w http.ResponseWriter, r *http.Request) {
	current := s.findConnection(r.PathValue("id"))
	if current == nil {
		writeError(w, http.StatusNotFound, "not_found", "Connection not found")
		return
	}
	if decision := s.authorize(r, policy.InfraProvision, policy.ConnectionResource(current.ID)); !decision.Allowed {
		writeDenied(w, decision)
		return
	}
	const outcome = "Nothing was removed."
	version, ok := shownVersion(w, r, outcome)
	if !ok {
		return
	}
	err := s.store.RemoveConnection(current.ID, version, actor(r))
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, store.ErrConnectionActive):
		writeError(w, http.StatusConflict, "active_runtime", err.Error())
	case errors.Is(err, store.ErrConnectionChanged):
		s.writeConnectionChanged(w, current.ID, outcome)
	default:
		writeMutation(w, struct{}{}, err, http.StatusNoContent)
	}
}

// unreachableService says why a service did not answer in words a person can
// act on. The raw network error goes to the gateway log.
func unreachableService(address, host string, err error) string {
	var wrapped *url.Error
	if errors.As(err, &wrapped) {
		err = wrapped.Err // leaves out the request address
	}
	log.Printf("connection check: %q did not answer: %q", address, err.Error())
	reason := "Check the address and that the service is running."
	var name *net.DNSError
	var certificate *tls.CertificateVerificationError
	var timeout net.Error
	switch {
	case errors.As(err, &name):
		reason = "The gateway cannot find a server with the name " + host + "."
	case errors.Is(err, syscall.ECONNREFUSED):
		reason = "Nothing accepts connections at " + address + ". Check that the service is running and that the port is right."
	case errors.As(err, &certificate):
		reason = "The gateway does not trust the TLS certificate of " + address + "."
	case errors.As(err, &timeout) && timeout.Timeout():
		reason = address + " did not answer in time."
	}
	if ip := net.ParseIP(host); host == "localhost" || ip.IsLoopback() {
		reason += " This address means the gateway's own machine or container."
	}
	return "Service could not be reached. " + reason
}

func checkConnection(r *http.Request, c api.Connection) error {
	target, err := url.Parse(c.Endpoint)
	if err != nil || (target.Scheme != "http" && target.Scheme != "https") || target.Host == "" || target.User != nil || target.Fragment != "" {
		return fmt.Errorf("Use an HTTP or HTTPS service address without embedded credentials")
	}
	token, err := connectionToken(c)
	if err != nil {
		return err
	}
	switch c.Type {
	case "prefect":
		target.Path = strings.TrimSuffix(strings.TrimRight(target.Path, "/"), "/api") + "/api/health"
	case "openfaas":
		target.Path = strings.TrimRight(target.Path, "/") + "/system/functions"
	}
	request, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, target.String(), nil)
	if token != "" {
		if c.Type == "openfaas" {
			user := os.Getenv("OPENFAAS_USER")
			if user == "" {
				user = "admin"
			}
			request.SetBasicAuth(user, token)
		} else {
			request.Header.Set("Authorization", "Bearer "+token)
		}
	}
	response, err := connectionHTTPClient.Do(request)
	if err != nil {
		return errors.New(unreachableService(target.Host, target.Hostname(), err))
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("Service returned %s; verify its address and credentials", response.Status)
	}
	return nil
}
