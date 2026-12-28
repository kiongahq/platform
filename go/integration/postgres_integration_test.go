//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/internal/store/storetest"
	"github.com/kiongahq/platform/pkg/api"
)

func TestPostgresPersistsResourceAuditAndOutboxAtomically(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	repository, err := store.OpenPostgres(context.Background(), databaseURL, "integration-test")
	if err != nil {
		t.Fatal(err)
	}
	defer repository.Close()
	project, err := repository.CreateProject(api.CreateProjectRequest{Name: "Integration project"}, "test-user")
	if err != nil && err != store.ErrConflict {
		t.Fatal(err)
	}
	if project.ID != "" {
		if _, err := repository.SubmitPipeline(api.SubmitPipelineRequest{ProjectID: project.ID, Name: "train"}, "test-user"); err != nil {
			t.Fatal(err)
		}
	}
	if len(repository.Audit()) == 0 {
		t.Fatal("expected durable audit event")
	}
	events, err := repository.PendingOutbox(context.Background(), 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) == 0 {
		t.Fatal("expected transactional outbox events")
	}
}

func TestPostgresDocumentsConformance(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	repository, err := store.OpenPostgres(context.Background(), databaseURL, "integration-docs")
	if err != nil {
		t.Fatal(err)
	}
	defer repository.Close()
	kind := fmt.Sprintf("conformance_%d", time.Now().UnixNano())
	storetest.Documents(t, repository, kind)
	storetest.Designs(t, repository, kind)
}

func TestPostgresPipelineRevisions(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	repository, err := store.OpenPostgres(context.Background(), databaseURL, fmt.Sprintf("revisions-%d", time.Now().UnixNano()))
	if err != nil {
		t.Fatal(err)
	}
	defer repository.Close()
	project, err := repository.CreateProject(api.CreateProjectRequest{Name: "Revisions project"}, "tester")
	if err != nil {
		t.Fatal(err)
	}
	storetest.PipelineRevisions(t, repository, project.ID)
	storetest.ProjectRepository(t, repository, fmt.Sprint(time.Now().UnixNano()))
	storetest.ConcurrentStepReports(t, repository, project.ID)
	storetest.RunsByID(t, repository, project.ID)
	storetest.Logs(t, repository, fmt.Sprintf("run-logs-%d", time.Now().UnixNano()))
}

func TestPostgresEngineRuns(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	repository, err := store.OpenPostgres(context.Background(), databaseURL, fmt.Sprintf("engine-runs-%d", time.Now().UnixNano()))
	if err != nil {
		t.Fatal(err)
	}
	defer repository.Close()
	project, err := repository.CreateProject(api.CreateProjectRequest{Name: "Engine runs"}, "tester")
	if err != nil {
		t.Fatal(err)
	}
	storetest.EngineRuns(t, repository, project.ID)
	t.Run("step reports", func(t *testing.T) { storetest.StepReports(t, repository, project.ID) })
	t.Run("retry provenance", func(t *testing.T) { storetest.RetryProvenance(t, repository, project.ID) })
	t.Run("cancel", func(t *testing.T) { storetest.CancelRuns(t, repository, project.ID) })

	// A call whose deadline has passed reads and changes nothing.
	run, err := repository.SubmitPipeline(api.SubmitPipelineRequest{ProjectID: project.ID, Name: "late"}, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if run, err = repository.SetRunEngine(run.ID, "flow-late"); err != nil {
		t.Fatal(err)
	}
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := repository.UnfinishedEngineRuns(ended); err == nil {
		t.Error("runs were listed after the deadline")
	}
	if _, err := repository.ConnectionsContext(ended); err == nil {
		t.Error("connections were read after the deadline")
	}
	if _, ok, err := repository.CloseEngineRun(ended, run.ID, store.EngineClose{EngineRunID: run.EngineRunID, SeenAt: run.UpdatedAt, Status: "failed", EngineState: "FAILED", Reason: "late"}, "watch"); ok || err == nil {
		t.Errorf("a run was closed after the deadline: %v %v", ok, err)
	}
	if _, err := repository.UpdateDocumentContext(ended, "scheduler_lease", "late", func(json.RawMessage) (any, error) { return map[string]any{}, nil }, "", "watch"); err == nil {
		t.Error("a lease was written after the deadline")
	}
	if got, err := repository.Run(run.ID); err != nil || got.Status != "queued" {
		t.Errorf("run %s %v", got.Status, err)
	}
}

func TestPostgresIAMPolicies(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	repository, err := store.OpenPostgres(context.Background(), databaseURL, fmt.Sprintf("iam-%d", time.Now().UnixNano()))
	if err != nil {
		t.Fatal(err)
	}
	defer repository.Close()
	storetest.IAM(t, repository)
}

func TestPostgresFeatureCatalogAndScaffoldJobs(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	repository, err := store.OpenPostgres(context.Background(), databaseURL, "integration-test")
	if err != nil {
		t.Fatal(err)
	}
	defer repository.Close()
	storetest.FeatureCatalog(t, repository)
	storetest.ScaffoldJobs(t, repository)
}

func TestPostgresEditorialRevisionsMediaAndSchedule(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	repository, err := store.OpenPostgres(context.Background(), databaseURL, fmt.Sprintf("editorial-%d", time.Now().UnixNano()))
	if err != nil {
		t.Fatal(err)
	}
	defer repository.Close()
	storetest.Editorial(t, repository)
}

func TestPostgresRevokesTokensWhenAccessIsWithdrawn(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	repository, err := store.OpenPostgres(context.Background(), databaseURL, fmt.Sprintf("tokens-%d", time.Now().UnixNano()))
	if err != nil {
		t.Fatal(err)
	}
	defer repository.Close()
	storetest.TokenRevocation(t, repository, fmt.Sprint(time.Now().UnixNano()))
	// The store of a race names its sessions, so it can be seen waiting.
	race := newTokenRace(t)
	storetest.AccessChecks(t, race.db, fmt.Sprint(time.Now().UnixNano()), func() bool { return waitsFor(waitSubject)(race.blocked()) })
	storetest.PasswordChecks(t, race.db, fmt.Sprint(time.Now().UnixNano()), func() bool { return waitsFor(waitSubject)(race.blocked()) })
}

func TestPostgresConnections(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	repository, err := store.OpenPostgres(context.Background(), databaseURL, fmt.Sprintf("connections-%d", time.Now().UnixNano()))
	if err != nil {
		t.Fatal(err)
	}
	defer repository.Close()
	storetest.Connections(t, repository)
	storetest.ConnectionRemoval(t, repository)
}

// Whichever release saves a command, the database numbers it, and only those of
// connections. The second start runs the migration again.
func TestPostgresNumbersConnectionCommands(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	repository, err := store.OpenPostgres(t.Context(), databaseURL, fmt.Sprintf("numbered-%d", time.Now().UnixNano()))
	if err != nil {
		t.Fatal(err)
	}
	defer repository.Close()
	if err := repository.Migrate(t.Context()); err != nil {
		t.Fatalf("the second migration: %v", err)
	}
	last := int64(0)
	for _, name := range []string{"first", "second"} {
		if _, err := repository.CreateConnection(api.CreateConnectionRequest{Name: name, Type: "prefect", Endpoint: "http://engine:4200/api", SecretRef: "env:KIONGA_PLATFORM_SECRET_NUMBERED"}, "admin"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := repository.CreateProject(api.CreateProjectRequest{Name: fmt.Sprintf("Numbered %d", time.Now().UnixNano())}, "admin"); err != nil {
		t.Fatal(err)
	}
	events, err := repository.PendingOutbox(t.Context(), 100)
	if err != nil {
		t.Fatal(err)
	}
	commands, others := 0, 0
	for _, event := range events {
		var payload struct {
			ID       string `json:"id"`
			Kind     string `json:"kind"`
			Sequence *int64 `json:"sequence"`
		}
		if err := json.Unmarshal(event.Payload, &payload); err != nil || payload.ID == "" {
			t.Fatalf("%s: %s %v", event.Topic, event.Payload, err)
		}
		if event.Topic != "kionga.connection.commands" {
			others++
			if payload.Sequence != nil || payload.Kind == "connection_command" {
				t.Fatalf("%s was numbered: %s", event.Topic, event.Payload)
			}
			continue
		}
		commands++
		if payload.Sequence == nil || *payload.Sequence != event.Sequence || event.Sequence <= last {
			t.Fatalf("command %d after %d: %s", event.Sequence, last, event.Payload)
		}
		// Workers of earlier releases refuse every kind they do not know.
		if payload.Kind != "connection_command" {
			t.Fatalf("a worker of an earlier release would take %s", event.Payload)
		}
		last = event.Sequence
	}
	if commands != 2 || others == 0 {
		t.Fatalf("%d connection commands and %d other events", commands, others)
	}
}

func TestPostgresRuntimeGuard(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	repository, err := store.OpenPostgres(context.Background(), databaseURL, fmt.Sprintf("runtime-guard-%d", time.Now().UnixNano()))
	if err != nil {
		t.Fatal(err)
	}
	defer repository.Close()
	storetest.RuntimeGuard(t, repository)
}

// Two connections stand for two gateway replicas on one database.
func TestPostgresSingleUseTokensAcrossReplicas(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	suffix := fmt.Sprint(time.Now().UnixNano())
	tenant := "sign-in-" + suffix
	first, err := store.OpenPostgres(context.Background(), databaseURL, tenant)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := store.OpenPostgres(context.Background(), databaseURL, tenant)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	storetest.SingleUseTokens(t, first, second, suffix)
	storetest.LocalSessions(t, first, second, suffix)
	storetest.SignInFailures(t, first, second, suffix)

	// Another tenant on the same database shares nothing.
	other, err := store.OpenPostgres(context.Background(), databaseURL, tenant+"-other")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if err := other.RedeemOnce(context.Background(), "ticket", "once-"+suffix, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("another tenant was refused a token id used elsewhere: %v", err)
	}
}

// Two gateways, each with its own connection pool and session manager, on
// one database: a local session issued by one is accepted by the other, and
// signing out on one ends it on both.
func TestPostgresLocalSessionsAcrossGateways(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	tenant := fmt.Sprintf("local-sessions-%d", time.Now().UnixNano())
	gateways := make([]http.Handler, 2)
	for i := range gateways {
		repository, err := store.OpenPostgres(context.Background(), databaseURL, tenant)
		if err != nil {
			t.Fatal(err)
		}
		defer repository.Close()
		gateways[i] = auth.NewLocalSessionManager("admin", "correct-password", repository).Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
	}
	call := func(gateway http.Handler, method, path, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		if cookie != nil {
			request.AddCookie(cookie)
		}
		response := httptest.NewRecorder()
		gateway.ServeHTTP(response, request)
		return response
	}
	login := call(gateways[0], http.MethodPost, "/auth/local/login", "username=admin&password=correct-password", nil)
	if login.Code != http.StatusFound || len(login.Result().Cookies()) != 1 {
		t.Fatalf("sign-in: %d %v", login.Code, login.Result().Cookies())
	}
	cookie := login.Result().Cookies()[0]
	for i, gateway := range gateways {
		if response := call(gateway, http.MethodGet, "/api/v1/me", "", cookie); response.Code != http.StatusOK {
			t.Fatalf("gateway %d refused a session issued by gateway 0: %d", i, response.Code)
		}
	}
	forged := &http.Cookie{Name: cookie.Name, Value: cookie.Value[:len(cookie.Value)-1]}
	if response := call(gateways[1], http.MethodGet, "/api/v1/me", "", forged); response.Code != http.StatusUnauthorized {
		t.Fatalf("a tampered session was accepted: %d", response.Code)
	}
	if response := call(gateways[1], http.MethodGet, "/auth/logout", "", cookie); response.Code != http.StatusFound {
		t.Fatalf("sign-out: %d", response.Code)
	}
	for i, gateway := range gateways {
		if response := call(gateway, http.MethodGet, "/api/v1/me", "", cookie); response.Code != http.StatusUnauthorized {
			t.Fatalf("gateway %d accepted the session after sign-out on gateway 1: %d", i, response.Code)
		}
	}
}

// Two gateways, each with its own connection pool and session manager, on
// one database: failed sign-ins spread over both count against one limit,
// so the second gateway throttles an account it has seen fail only twice.
func TestPostgresSignInThrottleAcrossGateways(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	tenant := fmt.Sprintf("sign-in-throttle-%d", time.Now().UnixNano())
	gateways := make([]http.Handler, 2)
	for i := range gateways {
		repository, err := store.OpenPostgres(context.Background(), databaseURL, tenant)
		if err != nil {
			t.Fatal(err)
		}
		defer repository.Close()
		gateways[i] = auth.NewLocalSessionManager("admin", "correct-password", repository).Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
	}
	login := func(gateway http.Handler, username, password string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "/auth/local/login", strings.NewReader("username="+username+"&password="+password))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		response := httptest.NewRecorder()
		gateway.ServeHTTP(response, request)
		return response
	}
	// Five misses (the free allowance), alternating gateways: three on
	// gateway 0, two on gateway 1.
	for i := 0; i < 5; i++ {
		if response := login(gateways[i%2], "admin", "guess"); !strings.Contains(response.Header().Get("Location"), "error=invalid") {
			t.Fatalf("attempt %d: %d %s", i, response.Code, response.Header().Get("Location"))
		}
	}
	for i, gateway := range gateways {
		response := login(gateway, "admin", "correct-password")
		if !strings.Contains(response.Header().Get("Location"), "error=throttled") || len(response.Result().Cookies()) != 0 {
			t.Fatalf("gateway %d let the account through after 5 failures spread over 2 gateways: %d %s", i, response.Code, response.Header().Get("Location"))
		}
	}
	if response := login(gateways[1], "someone-else", "guess"); !strings.Contains(response.Header().Get("Location"), "error=invalid") {
		t.Fatalf("another account was throttled: %s", response.Header().Get("Location"))
	}
}

// burstGate holds every password check of a burst until each request has
// either reached the check or been answered without one. A throttle that
// checks first and counts afterwards then lets every request reach the
// check before any failure is counted; one that reserves first lets only
// the admitted ones through. No timing is involved: the deadline only turns
// a hang into a failure.
type burstGate struct {
	mu      sync.Mutex
	total   int
	settled int
	checked int
	open    chan struct{}
}

func newBurstGate(total int) *burstGate { return &burstGate{total: total, open: make(chan struct{})} }

func (g *burstGate) settle() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.settled++
	if g.settled == g.total {
		close(g.open)
	}
}

func (g *burstGate) VerifyLocalAccount(string, string) bool {
	g.mu.Lock()
	g.checked++
	g.mu.Unlock()
	g.settle()
	select {
	case <-g.open:
	case <-time.After(30 * time.Second):
	}
	return false
}
func (g *burstGate) LocalAccountActive(string) bool { return true }

// A burst of parallel guesses spread over two gateways on one database:
// each attempt is counted before its password is checked, under the row
// lock, so only the five free attempts reach the password check.
func TestPostgresParallelGuessesAcrossGatewaysAreThrottled(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	const burst = 24
	tenant := fmt.Sprintf("sign-in-burst-%d", time.Now().UnixNano())
	accounts := newBurstGate(burst)
	gateways := make([]http.Handler, 2)
	for i := range gateways {
		repository, err := store.OpenPostgres(context.Background(), databaseURL, tenant)
		if err != nil {
			t.Fatal(err)
		}
		defer repository.Close()
		gateways[i] = auth.NewLocalSessionManager("admin", "correct-password", repository, accounts).Handler(http.NotFoundHandler())
	}
	results := make(chan string, burst)
	for i := 0; i < burst; i++ {
		go func() {
			request := httptest.NewRequest(http.MethodPost, "/auth/local/login", strings.NewReader("username=dana&password=guess"))
			request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			response := httptest.NewRecorder()
			gateways[i%2].ServeHTTP(response, request)
			if !strings.Contains(response.Header().Get("Location"), "error=invalid") { // answered without a password check
				accounts.settle()
			}
			results <- fmt.Sprint(response.Code, " ", response.Header().Get("Location"))
		}()
	}
	var invalid, throttled int
	for i := 0; i < burst; i++ {
		switch result := <-results; {
		case strings.Contains(result, "error=invalid"):
			invalid++
		case strings.Contains(result, "error=throttled"):
			throttled++
		default:
			t.Fatalf("unexpected response: %s", result)
		}
	}
	if checked := accounts.checked; checked != 5 || invalid != 5 || throttled != burst-5 {
		t.Fatalf("burst of %d over 2 gateways: %d passwords checked, %d invalid, %d throttled; want 5 checked", burst, checked, invalid, throttled)
	}
}

func TestPostgresSealedCredentials(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	repository, err := store.OpenPostgres(context.Background(), databaseURL, fmt.Sprintf("sealed-%d", time.Now().UnixNano()))
	if err != nil {
		t.Fatal(err)
	}
	defer repository.Close()
	storetest.SealedCredentials(t, repository, fmt.Sprint(time.Now().UnixNano()))
}

func TestPostgresAuditRetry(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	ctx := context.Background()
	db, err := store.OpenPostgres(ctx, url, fmt.Sprintf("retry-%d", time.Now().UnixNano()))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, id := range []string{"first", "second"} {
		if _, err := store.UpdateDoc(db, "agent_team", id, func(string, bool) (string, error) { return id, nil }, "agent_team.created", "fixture"); err != nil {
			t.Fatal(err)
		}
	}
	batch, err := db.PendingOutbox(ctx, 2)
	if err != nil || len(batch) != 2 || batch[0].Topic != "kionga.audit.operations" {
		t.Fatal("expected audit pair", err)
	}
	if err := db.MarkFailed(ctx, batch[0].Sequence, fmt.Errorf("record_rejected")); err != nil {
		t.Fatal(err)
	}
	next, err := db.PendingOutbox(ctx, 1)
	if err != nil || len(next) != 1 || next[0].ID != batch[1].ID {
		t.Fatal("later record blocked", err)
	}
	time.Sleep(2200 * time.Millisecond)
	next, err = db.PendingOutbox(ctx, 1)
	if err != nil || len(next) != 1 || next[0].ID != batch[0].ID || next[0].Attempts != 1 {
		t.Fatal("retry not retained", err)
	}
}

// Use database timestamps on both sides of MarkFailed. This checks the
// exponential schedule and cap without sleeping through every delay.
func TestPostgresCommandBackoff(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	ctx := context.Background()
	tenant := fmt.Sprintf("command-retry-%d", time.Now().UnixNano())
	db, err := store.OpenPostgres(ctx, url, tenant)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	observer, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer observer.Close(ctx)
	if _, err := observer.Exec(ctx, `SELECT set_config('app.tenant_id',$1,false)`, tenant); err != nil {
		t.Fatal(err)
	}
	project, err := db.CreateProject(api.CreateProjectRequest{Name: "Retry fixture"}, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SubmitPipeline(api.SubmitPipelineRequest{ProjectID: project.ID, Name: "example"}, "fixture"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateProject(api.CreateProjectRequest{Name: "Later audit"}, "fixture"); err != nil {
		t.Fatal(err)
	}
	batch, err := db.PendingOutbox(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	var command int64
	for _, event := range batch {
		if event.Topic == "kionga.pipeline.commands" {
			command = event.Sequence
			break
		}
		if err := db.MarkPublished(ctx, event.Sequence); err != nil {
			t.Fatal(err)
		}
	}
	if command == 0 {
		t.Fatal("no command")
	}
	for _, delay := range []int{2, 4, 8, 16, 32, 60, 60} {
		var before, after, due time.Time
		if err := observer.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&before); err != nil {
			t.Fatal(err)
		}
		if err := db.MarkFailed(ctx, command, fmt.Errorf("fixture failure")); err != nil {
			t.Fatal(err)
		}
		if err := observer.QueryRow(ctx, `SELECT clock_timestamp(),retry_after FROM outbox_events WHERE tenant_id=$1 AND sequence=$2`, tenant, command).Scan(&after, &due); err != nil {
			t.Fatal(err)
		}
		d := time.Duration(delay) * time.Second
		if due.Before(before.Add(d)) || due.After(after.Add(d)) {
			t.Fatalf("expected %d second retry", delay)
		}
	}
	next, err := db.PendingOutbox(ctx, 1)
	if err != nil || len(next) != 1 || next[0].Sequence <= command || next[0].Topic != "kionga.audit.operations" {
		t.Fatal("audit blocked by failed command", err)
	}
}

type orderingSink struct {
	onAudit func()
	actions []string
	actors  []string
	during  func()
}

func (p *orderingSink) PublishConfirmed(_ context.Context, topic string, raw json.RawMessage) error {
	if topic == "kionga.audit.operations" {
		if p.onAudit != nil {
			f := p.onAudit
			p.onAudit = nil
			f()
		}
		return nil
	}
	var row map[string]any
	if err := json.Unmarshal(raw, &row); err != nil {
		return err
	}
	p.actors = append(p.actors, fmt.Sprint(row["actor"]))
	p.actions = append(p.actions, fmt.Sprint(row["id"], "/", row["action"]))
	if p.during != nil {
		check := p.during
		p.during = nil
		check()
		return fmt.Errorf("broker unavailable")
	}
	return nil
}

func TestPostgresAccessOrder(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	tenant := fmt.Sprintf("ordered-%d", time.Now().UnixNano())
	db, err := store.OpenPostgres(ctx, url, tenant)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	grant := api.UpsertUserAccessRequest{Email: "a@example.com", Role: "user", Services: []string{"projects"}}
	if _, err := db.UpsertUserAccess("a", grant, "fixture"); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteUserAccess("a", "fixture"); err != nil {
		t.Fatal(err)
	}
	sink := &orderingSink{}
	worker := store.NewOutboxWorker(db, sink, time.Second)
	flush := func() {
		t.Helper()
		if err := worker.Flush(ctx); err != nil {
			t.Fatal(err)
		}
	}
	// Simulate another publisher inspecting the queue during delivery.
	sink.during = func() {
		events, err := db.PendingOutbox(ctx, 100)
		if err != nil {
			t.Fatal(err)
		}
		for _, event := range events {
			if event.Topic == "kionga.workspace.commands" {
				t.Fatal("locked command or successor visible")
			}
		}
	}
	flush()
	grant.Email = "b@example.com"
	if _, err := db.UpsertUserAccess("b", grant, "fixture"); err != nil {
		t.Fatal(err)
	}
	flush()
	if strings.Join(sink.actions, ",") != "a/access.upserted,b/access.upserted" {
		t.Fatal(sink.actions)
	}
	time.Sleep(2200 * time.Millisecond)
	flush()
	if strings.Join(sink.actions, ",") != "a/access.upserted,b/access.upserted,a/access.upserted,a/access.deleted" {
		t.Fatal(sink.actions)
	}
}

func TestPostgresStaleCommandSnapshot(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	db, err := store.OpenPostgres(ctx, url, fmt.Sprintf("overlap-%d", time.Now().UnixNano()))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	grant := api.UpsertUserAccessRequest{Email: "a@example.com", Role: "user", Services: []string{"projects"}}
	if _, err := db.UpsertUserAccess("a", grant, "fixture"); err != nil {
		t.Fatal(err)
	}
	first, second := &orderingSink{}, &orderingSink{during: func() {}}
	// First holds an old batch while second fails the command. Even after
	// retry_after passes, the first snapshot has the wrong attempt count.
	first.onAudit = func() {
		if err := store.NewOutboxWorker(db, second, time.Second).Flush(ctx); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2200 * time.Millisecond)
	}
	w := store.NewOutboxWorker(db, first, time.Second)
	if err := w.Flush(ctx); err != nil || len(first.actions) != 0 || len(second.actions) != 1 {
		t.Fatal(first.actions, second.actions, err)
	}
	if err := w.Flush(ctx); err != nil || len(first.actions) != 1 {
		t.Fatal(first.actions, err)
	}
}

func TestPostgresCommandBudget(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	ctx := context.Background()
	db, err := store.OpenPostgres(ctx, url, fmt.Sprintf("budget-%d", time.Now().UnixNano()))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for i := 0; i < 101; i++ {
		if _, err := db.UpsertUserAccess("same", api.UpsertUserAccessRequest{Email: "same@example.com", Role: "user", Services: []string{"projects"}}, fmt.Sprintf("fixture-%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	// Keep only the ordered commands pending so every budget unit is observable.
	pending, err := db.PendingOutbox(ctx, 200)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range pending {
		if row.Topic == "kionga.audit.operations" {
			if err := db.MarkPublished(ctx, row.Sequence); err != nil {
				t.Fatal(err)
			}
		}
	}
	sink := &orderingSink{}
	worker := store.NewOutboxWorker(db, sink, time.Second)
	for _, want := range []int{100, 101} {
		if err := worker.Flush(ctx); err != nil {
			t.Fatal(err)
		}
		if len(sink.actions) != want {
			t.Fatalf("got %d, want %d", len(sink.actions), want)
		}
		for i, action := range sink.actions {
			if action != "same/access.upserted" || sink.actors[i] != fmt.Sprintf("fixture-%d", i) {
				t.Fatal(i, action)
			}
		}
	}
}
