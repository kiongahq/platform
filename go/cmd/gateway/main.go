package main

import (
	"context"
	"embed"
	"errors"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
	// Distroless images ship no zoneinfo; schedules need IANA timezones.
	_ "time/tzdata"

	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/httpapi"
	"github.com/kiongahq/platform/internal/integrations"
	"github.com/kiongahq/platform/internal/keyring"
	"github.com/kiongahq/platform/internal/runtimeconfig"
	"github.com/kiongahq/platform/internal/store"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
)

//go:embed all:frontend-dist
var web embed.FS

func main() {
	serveGatewayProcess(web, (*http.Server).ListenAndServe)
}

// Tests supply loopback listeners and a minimal UI fixture. Startup, store,
// authentication, scheduling, signals and drain use the production path.
func serveGatewayProcess(assets fs.FS, serve func(*http.Server) error) {
	if err := runtimeconfig.Load(); err != nil {
		log.Fatal(err)
	}
	if len(os.Args) > 1 && os.Args[1] == "rewrap" {
		os.Exit(runRewrap(os.Args[2:], os.Stdout, os.Stderr))
	}
	if err := runtimeconfig.ValidateGateway(); err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// Fail closed: with KIONGA_KEY_PROVIDER=openbao the gateway does not start
	// unless OpenBao is reachable, the login works and the transit key binds
	// each credential to its owner.
	ring, err := keyring.FromEnv(ctx, os.Getenv)
	if err != nil {
		log.Fatalf("credential keyring: %v", err)
	}
	httpapi.UseKeyring(ring)
	logKeyring(ring)
	if transit := ring.Transit(); transit != nil && ring.Provider() == keyring.ProviderOpenBao {
		go transit.RunRenewal(ctx)
	}
	static, err := fs.Sub(assets, "frontend-dist")
	if err != nil {
		log.Fatal(err)
	}
	if _, err := fs.Stat(static, "index.html"); err != nil {
		log.Fatal("frontend is not built: run make frontend before building the gateway")
	}
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	var repository store.Repository
	var postgres *store.Postgres
	var relayDone <-chan struct{}
	if databaseURL := os.Getenv("DATABASE_URL"); databaseURL != "" {
		postgres, err = store.OpenPostgres(ctx, databaseURL, os.Getenv("KIONGA_TENANT"))
		if err != nil {
			log.Fatalf("open PostgreSQL repository: %v", err)
		}
		defer func() {
			// A stuck transaction must not keep the process alive indefinitely.
			closed := make(chan struct{})
			go func() { postgres.Close(); close(closed) }()
			select {
			case <-closed:
			case <-time.After(2 * time.Second):
				log.Print("database close deadline reached")
			}
		}()
		go func() {
			ticker := time.NewTicker(time.Hour)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					if err := postgres.PurgeExpiredWorkspaceEdgeSessions(ctx); err != nil {
						log.Printf("workspace session cleanup failed: %v", err)
					}
					if err := postgres.PurgeExpiredSignInState(ctx); err != nil {
						log.Printf("sign-in state cleanup failed: %v", err)
					}
				}
			}
		}()
		repository = postgres
		if kafkaURL := os.Getenv("KAFKA_REST_URL"); kafkaURL != "" {
			worker := store.NewOutboxWorker(postgres, integrations.NewKafkaREST(kafkaURL, os.Getenv("KAFKA_REST_TOKEN")), time.Second)
			relayDone = startRelay(ctx, worker.Run)
		}
		log.Printf("using PostgreSQL control-plane repository")
	} else {
		dataPath := os.Getenv("KIONGA_DATA_PATH")
		if dataPath == "" {
			dataPath = "data/platform.json"
		}
		fileStore, err := store.Open(dataPath)
		if err != nil {
			log.Fatalf("file repository: %v", err)
		}
		repository = fileStore
		relayDone, err = startFileRelay(ctx, fileStore, os.Getenv("KIONGA_TEAM_AUDIT_RELAY"), os.Getenv("KAFKA_REST_URL"))
		if err != nil {
			log.Fatal(err)
		}
		log.Printf("using local file repository at %s", dataPath)
	}
	handler := httpapi.NewWithTeamDrain(repository, static, ctx.Done())
	// A separate cluster-internal listener accepts only verified workspace
	// identities and agent designer run credentials; it is never exposed
	// through the public gateway/Ingress.
	if namespace, localToken := os.Getenv("KIONGA_WORKSPACE_NAMESPACE"), os.Getenv("KIONGA_WORKSPACE_API_TOKEN"); namespace != "" || localToken != "" || os.Getenv("KIONGA_AGENT_DESIGNER_RUNNER_URL") != "" {
		var workspaceClient dynamic.Interface
		if namespace != "" {
			config, err := rest.InClusterConfig()
			if err != nil {
				log.Fatalf("workspace API Kubernetes config: %v", err)
			}
			workspaceClient, err = dynamic.NewForConfig(config)
			if err != nil {
				log.Fatalf("workspace API Kubernetes client: %v", err)
			}
		}
		localSubject := store.CanonicalSubject(os.Getenv("KIONGA_LOCAL_USERNAME"))
		if localSubject == "" {
			localSubject = "admin"
		}
		workspaceHandler := httpapi.DesignerRunIdentity(httpapi.WorkspaceIdentity(handler, workspaceClient, namespace, localToken, localSubject), handler, repository)
		workspaceServer := &http.Server{Addr: ":8087", Handler: workspaceHandler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second}
		go func() {
			if err := serve(workspaceServer); err != nil && err != http.ErrServerClosed {
				log.Printf("workspace API listener failed: %v", err)
			}
		}()
		defer workspaceServer.Close()
	}
	httpapi.StartScheduler(ctx, repository)
	httpapi.StartEngineWatch(ctx, repository)
	httpapi.StartLogRetention(ctx, repository)
	httpapi.StartEditorialPublisher(ctx, repository)
	teamsDone := httpapi.StartTeamRuns(ctx, repository)
	httpapi.LogRefusedSecretRefs(repository)
	// Sign-in: single sign-on through an OIDC broker (Dex: LDAP, SAML,
	// GitHub, Google, Microsoft, ...), local accounts, or both. Local
	// accounts next to SSO are break-glass access and need an explicit
	// password; without SSO they are the development default.
	issuer := os.Getenv("OIDC_ISSUER")
	var sso *auth.SessionManager
	var verifier *auth.Verifier
	if issuer != "" {
		jwksURL := os.Getenv("OIDC_JWKS_URL")
		if jwksURL == "" {
			log.Fatal("OIDC_JWKS_URL is required when OIDC_ISSUER is configured")
		}
		groupRoles, err := auth.ParseGroupRoles(os.Getenv("KIONGA_SSO_GROUP_ROLES"))
		if err != nil {
			log.Fatal(err)
		}
		verifier = auth.New(auth.Config{Issuer: issuer, Audience: os.Getenv("OIDC_AUDIENCE"), JWKSURL: jwksURL,
			Tenant: os.Getenv("KIONGA_TENANT"), GroupRoles: groupRoles,
			SingleTenantIssuer: os.Getenv("KIONGA_SSO_SINGLE_TENANT") == "true"})
		var revokeWorkspaceSessions func(context.Context, string) error
		if postgres != nil {
			revokeWorkspaceSessions = postgres.RevokeWorkspaceEdgeSessionsForSubject
		}
		// Sign-up: what a first single sign-on creates for someone with no
		// account and no mapped directory group (approval by default).
		signup, err := httpapi.ParseSignupPolicy(os.Getenv("KIONGA_SIGNUP"), os.Getenv("KIONGA_SIGNUP_EMAIL_DOMAINS"),
			os.Getenv("KIONGA_SIGNUP_PROFILE"), os.Getenv("KIONGA_SIGNUP_SERVICES"))
		if err != nil {
			log.Fatal(err)
		}
		log.Printf("single sign-on sign-up mode: %s", signup.Mode)
		redirectURL := os.Getenv("OIDC_REDIRECT_URL")
		if os.Getenv("KIONGA_ENVIRONMENT") == "production" && !strings.HasPrefix(redirectURL, "https://") {
			log.Fatal("OIDC_REDIRECT_URL must be https in production")
		}
		sso, err = auth.NewSessionManager(auth.SessionConfig{
			ClientID: os.Getenv("OIDC_CLIENT_ID"), ClientSecret: os.Getenv("OIDC_CLIENT_SECRET"),
			AuthURL: os.Getenv("OIDC_AUTH_URL"), TokenURL: os.Getenv("OIDC_TOKEN_URL"),
			// Secure cookies follow the callback's scheme: browsers such as
			// Safari drop Secure cookies on http://localhost, which broke the
			// login round trip. Production refuses a plain-http callback.
			RedirectURL: redirectURL, Secure: strings.HasPrefix(redirectURL, "https://"),
			Scopes:   strings.Fields(strings.ReplaceAll(os.Getenv("OIDC_SCOPES"), ",", " ")),
			OnLogout: revokeWorkspaceSessions,
			OnLogin:  signup.OnLogin(repository),
		}, verifier)
		if err != nil {
			log.Fatalf("configure single sign-on: %v", err)
		}
	}
	var local *auth.LocalSessionManager
	if issuer == "" || os.Getenv("KIONGA_LOCAL_LOGIN") == "true" {
		username := store.CanonicalSubject(os.Getenv("KIONGA_LOCAL_USERNAME"))
		if username == "" {
			username = "admin"
		}
		password := os.Getenv("KIONGA_LOCAL_PASSWORD")
		if password == "" {
			if issuer != "" {
				log.Fatal("KIONGA_LOCAL_LOGIN=true next to single sign-on requires KIONGA_LOCAL_PASSWORD (break-glass account)")
			}
			password = "kionga-local"
		}
		local = auth.NewLocalSessionManager(username, password, repository, httpapi.LocalAccountStore{Docs: repository})
	}
	providers, err := auth.ParseProviders(os.Getenv("KIONGA_SSO_PROVIDERS"))
	if err != nil {
		log.Fatal(err)
	}
	authenticator, err := auth.NewAuthenticator(sso, verifier, local, providers)
	if err != nil {
		log.Fatalf("configure sign-in: %v", err)
	}
	// Or a file the deployment keeps current (the local stack's Dex writes
	// it from the connectors it enabled); it wins over the inline list.
	if path := os.Getenv("KIONGA_SSO_PROVIDERS_FILE"); path != "" {
		if err := authenticator.UseProvidersFile(path); err != nil {
			log.Fatalf("configure sign-in: %v", err)
		}
	}
	handler = authenticator.Handler(handler)
	switch {
	case sso != nil && local != nil:
		log.Printf("sign-in: single sign-on %v and local break-glass accounts", authenticator.ProviderIDs())
	case sso != nil:
		log.Printf("sign-in: single sign-on %v", authenticator.ProviderIDs())
	default:
		log.Printf("WARNING: single sign-on is not configured; local accounts only (development mode)")
	}
	handler = auth.APITokenMiddleware(repository.ResolveAPIToken, handler)
	if metricsPort := os.Getenv("METRICS_PORT"); metricsPort != "" {
		metricsServer := &http.Server{Addr: ":" + metricsPort, Handler: httpapi.MetricsHandler(), ReadHeaderTimeout: 5 * time.Second}
		go func() {
			if err := metricsServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				log.Printf("gateway metrics listener failed: %v", err)
			}
		}()
		defer metricsServer.Close()
	}
	if os.Getenv("KIONGA_ENVIRONMENT") == "production" && os.Getenv("KIONGA_WORKSPACE_BASE_DOMAIN") != "" {
		handler = httpapi.WorkspaceHostRouter(handler, repository)
	}
	// Hosts <app>.<KIONGA_APPLICATIONS_BASE_DOMAIN> that the operator sends
	// to the gateway (visibility sso) get the sign-in proxy; every other host
	// passes through.
	if os.Getenv("KIONGA_APPLICATIONS_BASE_DOMAIN") != "" {
		handler = httpapi.ApplicationHostRouter(handler, repository)
	}
	server := &http.Server{Addr: ":" + port, Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 90 * time.Second}
	log.Printf("Kionga is ready at http://localhost:%s", port)
	if err := serveAndDrain(ctx, server, func() error { return serve(server) }, teamsDone, relayDone); err != nil {
		log.Fatal(err)
	}
}

func startFileRelay(ctx context.Context, repo *store.Store, mode, endpoint string) (<-chan struct{}, error) {
	switch mode {
	case "", "off":
		return nil, nil
	case "kafka":
		u, err := url.Parse(endpoint)
		if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "http") {
			return nil, errors.New("KIONGA_TEAM_AUDIT_RELAY=kafka requires an HTTP(S) KAFKA_REST_URL without credentials, query or fragment")
		}
		publisher := integrations.NewKafkaREST(endpoint, os.Getenv("KAFKA_REST_TOKEN"))
		return startRelay(ctx, func(ctx context.Context) { repo.RunTeamRelay(ctx, publisher) }), nil
	default:
		return nil, errors.New("invalid KIONGA_TEAM_AUDIT_RELAY, use off or kafka")
	}
}

func serveAndDrain(ctx context.Context, server *http.Server, serve func() error, workers ...<-chan struct{}) error {
	drained := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(drained)
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			log.Print("HTTP drain deadline reached")
		}
		if !waitForDrain(shutdownCtx, workers...) {
			log.Print("gateway drain deadline reached, reconcile outstanding team work")
		}
	})
	defer stop()
	err := serve()
	if err != http.ErrServerClosed || ctx.Err() == nil {
		return err
	}
	<-drained
	return nil
}

func startRelay(ctx context.Context, run func(context.Context)) <-chan struct{} {
	done := make(chan struct{})
	go func() { defer close(done); run(ctx) }()
	return done
}

func waitForDrain(ctx context.Context, workers ...<-chan struct{}) bool {
	for _, done := range workers {
		if done == nil {
			continue
		}
		select {
		case <-done:
		case <-ctx.Done():
			select {
			case <-done:
				continue
			default:
				return false
			}
		}
	}
	return true
}
