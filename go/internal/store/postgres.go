package store

import (
	"cmp"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kiongahq/platform/pkg/api"
)

//go:embed migrations/*.sql
var migrations embed.FS

type Postgres struct {
	pool   *pgxpool.Pool
	tenant string
}

type OutboxEvent struct {
	Sequence int64
	ID       string
	Topic    string
	Key      string
	Payload  json.RawMessage
	Attempts int
}

func OpenPostgres(ctx context.Context, databaseURL, tenant string) (*Postgres, error) {
	if tenant == "" {
		tenant = "default"
	}
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, err
	}
	config.AfterConnect = func(ctx context.Context, connection *pgx.Conn) error {
		_, err := connection.Exec(ctx, `SELECT set_config('app.tenant_id', $1, false)`, tenant)
		return err
	}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	repository := &Postgres{pool: pool, tenant: tenant}
	if err := repository.Migrate(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return repository, nil
}

func (p *Postgres) Close()                         { p.pool.Close() }
func (p *Postgres) Ping(ctx context.Context) error { return p.pool.Ping(ctx) }

func (p *Postgres) Migrate(ctx context.Context) error {
	connection, err := p.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer connection.Release()
	// Every gateway replica may start together. Hold a session-level advisory
	// lock until all embedded migrations have completed.
	const migrationLock int64 = 7033064489216845271
	if _, err := connection.Exec(ctx, `SELECT pg_advisory_lock($1)`, migrationLock); err != nil {
		return err
	}
	defer connection.Exec(context.Background(), `SELECT pg_advisory_unlock($1)`, migrationLock)
	entries, err := migrations.ReadDir("migrations")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		raw, err := migrations.ReadFile("migrations/" + entry.Name())
		if err != nil {
			return err
		}
		if _, err := connection.Exec(ctx, string(raw)); err != nil {
			return fmt.Errorf("migration %s: %w", entry.Name(), err)
		}
	}
	return nil
}

func (p *Postgres) Projects() []api.Project { return list[api.Project](p, "project") }
func (p *Postgres) ProjectOwners(ctx context.Context) (map[string]string, error) {
	rows, err := readJSON(ctx, p.pool, `SELECT jsonb_build_object('id', id, 'owner', COALESCE(payload->>'owner_subject', '')) FROM platform_resources WHERE tenant_id=$1 AND kind='project'`, p.tenant)
	if err != nil {
		return nil, err
	}
	owners := make(map[string]string, len(rows))
	for _, row := range rows {
		var project struct{ ID, Owner string }
		if err := json.Unmarshal(row, &project); err != nil {
			return nil, unavailable(err)
		}
		owners[project.ID] = project.Owner
	}
	return owners, nil
}
func (p *Postgres) Runs() []api.PipelineRun { return list[api.PipelineRun](p, "pipeline_run") }
func (p *Postgres) PipelineDefinitions() []api.PipelineDefinition {
	return list[api.PipelineDefinition](p, "pipeline_definition")
}
func (p *Postgres) Functions() []api.Function     { return list[api.Function](p, "function") }
func (p *Postgres) Models() []api.Model           { return list[api.Model](p, "model") }
func (p *Postgres) Agents() []api.Agent           { return list[api.Agent](p, "agent") }
func (p *Postgres) Tools() []api.Tool             { return list[api.Tool](p, "tool") }
func (p *Postgres) Connections() []api.Connection { return list[api.Connection](p, "connection") }
func (p *Postgres) RunsContext(ctx context.Context) ([]api.PipelineRun, error) {
	return readAll[api.PipelineRun](ctx, p, "pipeline_run")
}
func (p *Postgres) FunctionsContext(ctx context.Context) ([]api.Function, error) {
	return readAll[api.Function](ctx, p, "function")
}
func (p *Postgres) AgentsContext(ctx context.Context) ([]api.Agent, error) {
	return readAll[api.Agent](ctx, p, "agent")
}
func (p *Postgres) ConnectionsContext(ctx context.Context) ([]api.Connection, error) {
	return readList[api.Connection](ctx, p, "connection")
}
func (p *Postgres) UserAccess() ([]api.UserAccess, error) {
	return readList[api.UserAccess](context.Background(), p, "user_access")
}
func (p *Postgres) AccessRequests() ([]api.AccessRequest, error) {
	return readList[api.AccessRequest](context.Background(), p, "access_request")
}

func (p *Postgres) APITokensFor(subject string) ([]api.APIToken, error) {
	tokens, err := readList[api.APIToken](context.Background(), p, "api_token")
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(tokens, func(token api.APIToken) bool { return token.Subject != subject }), nil
}

func (p *Postgres) BlogPosts() []api.BlogPost { return list[api.BlogPost](p, "blog_post") }
func (p *Postgres) BlogPost(identifier string) (api.BlogPost, error) {
	if post, err := get[api.BlogPost](p, "blog_post", identifier); err == nil {
		return post, nil
	}
	for _, post := range p.BlogPosts() {
		if post.Slug == identifier {
			return post, nil
		}
	}
	return api.BlogPost{}, ErrNotFound
}

func (p *Postgres) UpsertBlogPost(postID string, req api.UpsertBlogPostRequest, actor string) (api.BlogPost, error) {
	req, err := validateBlog(req)
	if err != nil {
		return api.BlogPost{}, err
	}
	for _, existing := range p.BlogPosts() {
		if existing.Slug == req.Slug && existing.ID != postID {
			return api.BlogPost{}, ErrConflict
		}
	}
	now := time.Now().UTC()
	if postID != "" {
		post, getErr := p.BlogPost(postID)
		if getErr != nil {
			return post, getErr
		}
		post.Slug, post.Title, post.Summary, post.Content = req.Slug, req.Title, req.Summary, req.Content
		post.Author, post.Tags, post.Status, post.UpdatedAt = req.Author, req.Tags, req.Status, now
		if post.Status == "published" && post.PublishedAt == nil {
			post.PublishedAt = &now
		}
		return post, p.write("blog_post", post.ID, post, "blog.updated", actor, map[string]any{"status": post.Status})
	}
	post := api.BlogPost{ID: id("blog"), Slug: req.Slug, Title: req.Title, Summary: req.Summary, Content: req.Content, Author: req.Author, Tags: req.Tags, Status: req.Status, CreatedAt: now, UpdatedAt: now}
	if post.Status == "published" {
		post.PublishedAt = &now
	}
	return post, p.write("blog_post", post.ID, post, "blog.created", actor, map[string]any{"status": post.Status})
}

func (p *Postgres) DeleteBlogPost(postID, actor string) error {
	post, err := p.BlogPost(postID)
	if err != nil {
		return err
	}
	tag, err := p.pool.Exec(context.Background(), `DELETE FROM platform_resources WHERE tenant_id=$1 AND kind='blog_post' AND id=$2`, p.tenant, post.ID)
	if err != nil || tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	event := api.AuditEvent{ID: id("evt"), Action: "blog.deleted", Resource: "blog_post", ResourceID: post.ID, Actor: actorOrAnonymous(actor), CreatedAt: time.Now().UTC()}
	_, err = p.pool.Exec(context.Background(), `INSERT INTO audit_events (tenant_id,id,action,resource,resource_id,actor,metadata,created_at) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`, p.tenant, event.ID, event.Action, event.Resource, event.ResourceID, event.Actor, event.Metadata, event.CreatedAt)
	return err
}

func (p *Postgres) CreateAPIToken(subject string, req api.CreateAPITokenRequest) (api.CreatedAPIToken, error) {
	req, err := validateTokenRequest(req)
	if err != nil {
		return api.CreatedAPIToken{}, err
	}
	tokenID, prefix, secret, hash, err := generateAPIToken()
	if err != nil {
		return api.CreatedAPIToken{}, err
	}
	now := time.Now().UTC()
	token := api.APIToken{ID: tokenID, Subject: subject, Name: req.Name, Prefix: prefix, SecretHash: hash, Services: req.Services, ProjectIDs: req.ProjectIDs, CreatedAt: now, ExpiresAt: now.Add(time.Duration(req.ExpiresInDays) * 24 * time.Hour)}
	err = p.changeAccess([]string{subjectLock(subject)}, func(ctx context.Context, tx pgx.Tx) error {
		access, err := p.accessForTx(ctx, tx, subject)
		found := err == nil
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		if err := tokenOwnerCurrent(access, found, req); err != nil {
			return err
		}
		return p.writeTx(ctx, tx, "api_token", token.ID, token, "api_token.created", subject, map[string]any{"services": token.Services, "expires_at": token.ExpiresAt})
	})
	if err != nil {
		return api.CreatedAPIToken{}, err
	}
	return api.CreatedAPIToken{Token: token, Secret: secret}, nil
}

// changeAccess runs one change to what a person may reach in a transaction:
// creating an API token for them, or writing or removing their access profile.
//
// It first takes the given advisory locks, in order, and holds them to the end
// of the transaction. Every change takes the lock on its subject, so for one
// person these changes run one after the other on every gateway. A token is
// either committed before its owner is suspended or removed, and revoked by
// that change, or checked after it and refused. The lock is on the subject's
// name, not on the profile's row, because an identity-provider administrator
// has no row until they are first suspended.
//
// Lock order: the lock on all profiles (changeProfile only), then the lock on
// one subject, then rows. Nothing takes them the other way round, and a
// change never holds two subjects. A team run transaction may hold a
// profile's row while this one waits for it, but never waits for these locks.
// The keys have 64 bits, unlike the 32-bit hashtext keys used for documents
// and connections, so they do not meet them.
//
// Read committed, whatever the server's default is: each statement of change
// must see what the previous holder of the lock committed.
func (p *Postgres) changeAccess(locks []string, change func(context.Context, pgx.Tx) error) (err error) {
	defer func() { err = unavailable(err) }()
	ctx := context.Background()
	tx, err := p.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, name := range locks {
		if err := p.lockTx(ctx, tx, name); err != nil {
			return err
		}
	}
	if err := change(ctx, tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// lockTx takes an advisory lock for this tenant until the transaction ends.
func (p *Postgres) lockTx(ctx context.Context, tx pgx.Tx, name string) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1::text || $2::text, 0))`, p.tenant, name)
	return err
}

// allProfilesLock covers every access profile of the tenant.
const allProfilesLock = "/user_access"

func subjectLock(subject string) string { return allProfilesLock + "/" + subject }

// changeProfile writes or removes an access profile, or removes the password
// that its owner signs in with. All of these changes in
// a tenant run one after the other, so what the checks see is still true when
// the change commits: two administrators who suspend each other at the same
// moment are two changes to different people, and the second one sees the
// first. Creating a token does not take the lock on all profiles.
//
// mustExist answers ErrNotFound before the checks when there is no profile.
func (p *Postgres) changeProfile(subject string, mustExist bool, checks []AccessCheck, change func(context.Context, pgx.Tx) error) error {
	return p.changeAccess([]string{allProfilesLock, subjectLock(subject)}, func(ctx context.Context, tx pgx.Tx) error {
		if len(checks) > 0 {
			// A broken record of the person being changed is an error: the
			// checks would take it for a missing one.
			if _, err := p.accessForTx(ctx, tx, subject); err != nil && (mustExist || !errors.Is(err, ErrNotFound)) {
				return err
			}
			profiles, err := p.profilesTx(ctx, tx)
			if err != nil {
				return err
			}
			if err := runAccessChecks(profiles, checks); err != nil {
				return err
			}
		}
		return change(ctx, tx)
	})
}

// profilesTx reads every profile and password inside changeProfile. The
// record's ID is what sign-in looks up, so it is the subject.
func (p *Postgres) profilesTx(ctx context.Context, tx pgx.Tx) (StoredProfiles, error) {
	profiles := StoredProfiles{}
	if err := p.eachRecordTx(ctx, tx, "user_access", func(subject string, payload json.RawMessage) {
		access, err := decodeStoredValue[api.UserAccess](payload)
		if err != nil {
			profiles.Unreadable = append(profiles.Unreadable, subject)
			return
		}
		access.Subject = subject
		profiles.Access = append(profiles.Access, access)
	}); err != nil {
		return StoredProfiles{}, err
	}
	if err := p.eachRecordTx(ctx, tx, LocalAccountKind, func(subject string, payload json.RawMessage) {
		if acceptsPassword(payload) {
			profiles.Passwords = append(profiles.Passwords, subject)
		}
	}); err != nil {
		return StoredProfiles{}, err
	}
	return profiles, nil
}

// eachRecordTx calls visit with the ID and the payload of every record of a
// kind. The ID is selected next to the payload, so a record that does not
// decode still says whose it is.
func (p *Postgres) eachRecordTx(ctx context.Context, tx pgx.Tx, kind string, visit func(id string, payload json.RawMessage)) error {
	rows, err := tx.Query(ctx, `SELECT jsonb_build_object('id', id, 'payload', payload) FROM platform_resources WHERE tenant_id=$1 AND kind=$2 ORDER BY id`, p.tenant, kind)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return err
		}
		record, err := decodeStoredValue[struct {
			ID      string          `json:"id"`
			Payload json.RawMessage `json:"payload"`
		}](raw)
		if err != nil {
			return err
		}
		visit(record.ID, record.Payload)
	}
	return rows.Err()
}

// accessForTx reads a profile inside changeAccess.
func (p *Postgres) accessForTx(ctx context.Context, tx pgx.Tx, subject string) (api.UserAccess, error) {
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT payload FROM platform_resources WHERE tenant_id=$1 AND kind='user_access' AND id=$2`, p.tenant, subject).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return api.UserAccess{}, ErrNotFound
	}
	if err != nil {
		return api.UserAccess{}, err
	}
	return decodeStoredValue[api.UserAccess](raw)
}

func (p *Postgres) RevokeAPIToken(subject, tokenID string) error {
	_, err := mutate(p, "api_token", tokenID, func(token *api.APIToken) error {
		if token.Subject != subject {
			return ErrNotFound
		}
		if token.RevokedAt == nil {
			now := time.Now().UTC()
			token.RevokedAt = &now
		}
		return nil
	}, "api_token.revoked", subject, nil)
	return unavailable(err)
}

func (p *Postgres) ResolveAPIToken(secret string) (api.APIToken, error) {
	tokens, err := readList[api.APIToken](context.Background(), p, "api_token")
	if err != nil {
		return api.APIToken{}, err
	}
	now := time.Now().UTC()
	for _, token := range tokens {
		if strings.HasPrefix(secret, token.Prefix+"_") && token.RevokedAt == nil && now.Before(token.ExpiresAt) && tokenMatches(token, secret) {
			// Write only the last use, and only while the token is active: it
			// may have been revoked since it was read.
			tag, err := p.pool.Exec(context.Background(), `UPDATE platform_resources SET payload=jsonb_set(payload,'{last_used_at}',to_jsonb($3::text)),updated_at=now()
 WHERE tenant_id=$1 AND kind='api_token' AND id=$2 AND payload->>'revoked_at' IS NULL`, p.tenant, token.ID, now.Format(time.RFC3339Nano))
			if err == nil && tag.RowsAffected() == 0 {
				return api.APIToken{}, ErrNotFound
			}
			token.LastUsedAt = &now
			return token, nil
		}
	}
	return api.APIToken{}, ErrNotFound
}

func (p *Postgres) AccessRequestsFor(subject string) ([]api.AccessRequest, error) {
	requests, err := p.AccessRequests()
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(requests, func(request api.AccessRequest) bool { return request.Subject != subject }), nil
}

func (p *Postgres) CreateAccessRequest(subject, email string, req api.CreateAccessRequest) (api.AccessRequest, error) {
	req, err := validateAccessRequest(req)
	if err != nil {
		return api.AccessRequest{}, err
	}
	requests, err := p.AccessRequestsFor(subject)
	if err != nil {
		return api.AccessRequest{}, err
	}
	for _, existing := range requests {
		if existing.Status == "pending" {
			return api.AccessRequest{}, errors.New("a pending access request already exists")
		}
	}
	now := time.Now().UTC()
	request := api.AccessRequest{ID: id("access-request"), Subject: subject, Email: email, Reason: req.Reason, RequestedServices: req.RequestedServices, Status: "pending", CreatedAt: now, UpdatedAt: now}
	return request, p.write("access_request", request.ID, request, "access.requested", subject, nil)
}

func (p *Postgres) ReviewAccessRequest(requestID string, req api.ReviewAccessRequest, reviewer string) (api.AccessRequest, error) {
	if req.Status != "approved" && req.Status != "rejected" {
		return api.AccessRequest{}, errors.New("status must be approved or rejected")
	}
	request, err := get[api.AccessRequest](p, "access_request", requestID)
	if err != nil {
		return request, err
	}
	if request.Status != "pending" {
		return request, errors.New("access request has already been reviewed")
	}
	request.Status, request.Reviewer, request.ReviewNote = req.Status, reviewer, strings.TrimSpace(req.Note)
	request.UpdatedAt = time.Now().UTC()
	return request, p.write("access_request", request.ID, request, "access.request_"+req.Status, reviewer, nil)
}

func (p *Postgres) AccessFor(subject string) (api.UserAccess, error) {
	return get[api.UserAccess](p, "user_access", subject)
}

func (p *Postgres) UpsertUserAccess(subject string, req api.UpsertUserAccessRequest, actor string, checks ...AccessCheck) (api.UserAccess, error) {
	access, err := validateAccess(subject, req)
	if err != nil {
		return api.UserAccess{}, err
	}
	subject = access.Subject
	err = p.changeProfile(subject, false, checks, func(ctx context.Context, tx pgx.Tx) error {
		now := time.Now().UTC()
		access.CreatedAt, access.UpdatedAt = now, now
		// Only the creation time is kept, so without checks an unreadable
		// record is replaced. A failed query aborts the transaction.
		if existing, err := p.accessForTx(ctx, tx, subject); err == nil {
			access.CreatedAt = existing.CreatedAt
		}
		if err := p.writeTx(ctx, tx, "user_access", subject, access, "access.upserted", actor, nil); err != nil {
			return err
		}
		if access.Disabled {
			return p.revokeSubjectTokensTx(ctx, tx, subject, actor, "owner_suspended")
		}
		return nil
	})
	if err != nil {
		return api.UserAccess{}, err
	}
	return access, nil
}

// revokeSubjectTokensTx revokes every live API token of subject inside tx,
// writing an api_token.revoked audit event for each, so suspension or
// removal and the revocation commit together.
func (p *Postgres) revokeSubjectTokensTx(ctx context.Context, tx pgx.Tx, subject, actor, reason string) error {
	rows, err := tx.Query(ctx, `SELECT payload FROM platform_resources WHERE tenant_id=$1 AND kind='api_token' AND payload->>'subject'=$2 AND payload->>'revoked_at' IS NULL FOR UPDATE`, p.tenant, subject)
	if err != nil {
		return err
	}
	tokens := []api.APIToken{}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			rows.Close()
			return err
		}
		token, err := decodeStoredValue[api.APIToken](raw)
		if err != nil {
			rows.Close()
			return err
		}
		tokens = append(tokens, token)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	now := time.Now().UTC()
	for _, token := range tokens {
		token.RevokedAt = &now
		if err := p.writeTx(ctx, tx, "api_token", token.ID, token, "api_token.revoked", actor, map[string]any{"subject": subject, "reason": reason}); err != nil {
			return err
		}
	}
	return nil
}

func (p *Postgres) DeleteUserAccess(subject, actor string, checks ...AccessCheck) error {
	subject = CanonicalSubject(subject)
	return p.changeProfile(subject, true, checks, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM platform_resources WHERE tenant_id=$1 AND kind='user_access' AND id=$2`, p.tenant, subject)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		if err := p.revokeSubjectTokensTx(ctx, tx, subject, actor, "owner_removed"); err != nil {
			return err
		}
		event := api.AuditEvent{ID: id("evt"), Action: "access.deleted", Resource: "user_access", ResourceID: subject, Actor: actorOrAnonymous(actor), CreatedAt: time.Now().UTC()}
		_, err = tx.Exec(ctx, `INSERT INTO audit_events (tenant_id,id,action,resource,resource_id,actor,metadata,created_at) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
			p.tenant, event.ID, event.Action, event.Resource, event.ResourceID, event.Actor, event.Metadata, event.CreatedAt)
		if err != nil {
			return err
		}
		commandPayload, _ := json.Marshal(map[string]any{
			"id": subject, "kind": "user_access", "action": event.Action,
			"resource": map[string]any{"subject": subject}, "actor": event.Actor, "tenant": p.tenant, "occurred_at": event.CreatedAt,
		})
		_, err = tx.Exec(ctx, `INSERT INTO outbox_events (tenant_id,id,topic,event_key,payload) VALUES ($1,$2,$3,$4,$5)`,
			p.tenant, id("out"), "kionga.workspace.commands", subject, commandPayload)
		return err
	})
}

func (p *Postgres) Audit() []api.AuditEvent {
	rows, err := p.pool.Query(context.Background(), `SELECT id, action, resource, resource_id, actor, metadata, created_at FROM audit_events WHERE tenant_id=$1 ORDER BY sequence DESC LIMIT 500`, p.tenant)
	if err != nil {
		return []api.AuditEvent{}
	}
	defer rows.Close()
	result := make([]api.AuditEvent, 0)
	for rows.Next() {
		var event api.AuditEvent
		if rows.Scan(&event.ID, &event.Action, &event.Resource, &event.ResourceID, &event.Actor, &event.Metadata, &event.CreatedAt) == nil {
			result = append(result, event)
		}
	}
	return result
}

func (p *Postgres) CreateProject(req api.CreateProjectRequest, actors ...string) (api.Project, error) {
	if len(strings.TrimSpace(req.Name)) < 3 {
		return api.Project{}, errors.New("name must contain at least 3 characters")
	}
	template, err := api.NormalizeProjectRequest(&req)
	if err != nil {
		return api.Project{}, err
	}
	namespace := slug(req.Name)
	for _, project := range p.Projects() {
		if strings.EqualFold(project.Name, req.Name) || project.Namespace == namespace {
			return api.Project{}, ErrConflict
		}
	}
	project := api.Project{
		ID: id("prj"), Name: strings.TrimSpace(req.Name), Description: strings.TrimSpace(req.Description),
		Template: template.ID, TemplateVersion: template.Version, Framework: req.Framework,
		Accelerator: req.Accelerator, RequestedProfile: req.RequestedProfile,
		Capabilities:    append([]string(nil), template.Capabilities...),
		ScaffoldCommand: scaffoldCommand(namespace, template, req),
		Namespace:       namespace, Status: "ready", CreatedAt: time.Now().UTC(), OwnerSubject: req.OwnerSubject,
	}
	if strings.TrimSpace(req.RepositoryURL) != "" {
		repository, err := validateGitRepository(api.SetProjectRepositoryRequest{URL: req.RepositoryURL, DefaultBranch: req.DefaultBranch})
		if err != nil {
			return api.Project{}, err
		}
		project.Repository = &repository
	}
	err = p.write("project", project.ID, project, "project.created", first(actors), nil)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return api.Project{}, ErrConflict
	}
	return project, err
}

func (p *Postgres) SubmitPipeline(req api.SubmitPipelineRequest, actors ...string) (api.PipelineRun, error) {
	if err := p.mustExist("project", req.ProjectID); err != nil {
		return api.PipelineRun{}, err
	}
	steps, mode := defaultSteps("pending"), "prefect"
	var definition *api.PipelineDefinition
	if req.DefinitionID != "" {
		found, err := p.PipelineDefinition(req.DefinitionID)
		if err != nil {
			return api.PipelineRun{}, err
		}
		if found.ProjectID != req.ProjectID {
			return api.PipelineRun{}, ErrNotFound
		}
		definition = &found
		steps, mode = stepsFromDefinition(found), found.ExecutionMode
		if strings.TrimSpace(req.Name) == "" {
			req.Name = found.Name
		}
	}
	if strings.TrimSpace(req.Name) == "" {
		req.Name = "training-pipeline"
	}
	now := time.Now().UTC()
	run := api.PipelineRun{ID: id("run"), ProjectID: req.ProjectID, Name: req.Name, Status: "queued", CreatedAt: now, UpdatedAt: now, DefinitionID: req.DefinitionID, ExecutionMode: mode, Parameters: req.Parameters, Steps: steps, Logs: []api.RunLog{{Timestamp: now, Level: "info", Message: "Run accepted by control plane"}}}
	applyRunProvenance(&run, definition, req, first(actors))
	return run, p.insertRun(run, "pipeline.submitted", first(actors), nil)
}

func (p *Postgres) Run(runID string) (api.PipelineRun, error) {
	return get[api.PipelineRun](p, "pipeline_run", runID)
}

func (p *Postgres) RunsByID(ctx context.Context, ids []string) ([]api.PipelineRun, error) {
	rows, err := p.pool.Query(ctx, `SELECT payload FROM platform_resources WHERE tenant_id=$1 AND kind='pipeline_run' AND id = ANY($2)`, p.tenant, ids)
	if err != nil {
		return nil, unavailable(err)
	}
	defer rows.Close()
	var runs []api.PipelineRun
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, unavailable(err)
		}
		run, err := decodeStoredValue[api.PipelineRun](raw)
		if err != nil {
			return nil, unavailable(err)
		}
		runs = append(runs, run)
	}
	return runs, unavailable(rows.Err())
}

func (p *Postgres) CancelRun(runID, by, actor string) (api.PipelineRun, error) {
	return mutate(p, "pipeline_run", runID, func(run *api.PipelineRun) error {
		return cancelRun(run, by, time.Now().UTC())
	}, "pipeline.cancelled", actor, nil)
}
func (p *Postgres) RetryRun(runID, owner, actor string) (api.PipelineRun, error) {
	previous, err := p.Run(runID)
	if err != nil {
		return api.PipelineRun{}, err
	}
	now := time.Now().UTC()
	run := api.PipelineRun{ID: id("run"), ProjectID: previous.ProjectID, Name: previous.Name, ParentRunID: previous.ID, Status: "queued", CreatedAt: now, UpdatedAt: now, DefinitionID: previous.DefinitionID, ExecutionMode: previous.ExecutionMode, Parameters: previous.Parameters, Steps: resetSteps(previous.Steps), Logs: []api.RunLog{{Timestamp: now, Level: "info", Message: "Retry created from " + previous.ID}}}
	run.Trigger, run.Provenance, run.OwnerSubject = "retry", cloneProvenance(previous.Provenance), owner
	return run, p.insertRun(run, "pipeline.retried", actor, map[string]any{"parent_run_id": previous.ID})
}

// SetRunEngine links a control-plane run to its execution engine run id.
func (p *Postgres) SetRunEngine(runID, engineRunID string) (api.PipelineRun, error) {
	return mutate(p, "pipeline_run", runID, func(run *api.PipelineRun) error {
		run.EngineRunID, run.UpdatedAt = engineRunID, time.Now().UTC()
		return nil
	}, "pipeline.engine_linked", "system", map[string]any{"engine_run_id": engineRunID})
}

// UpdateRunStep applies a reported step transition under a row lock; it
// shares the deterministic transition logic with the file store.
func (p *Postgres) UpdateRunStep(runID string, req api.UpdateRunStepRequest, actor string) (api.PipelineRun, error) {
	if req.Step == "" || req.Status == "" {
		return api.PipelineRun{}, errors.New("step and status are required")
	}
	if !validStepStatus(req.Status) {
		return api.PipelineRun{}, fmt.Errorf("invalid step status %q", req.Status)
	}
	return mutate(p, "pipeline_run", runID, func(run *api.PipelineRun) error {
		if !recordStepReport(run, req, time.Now().UTC()) {
			return ErrStaleReport
		}
		return nil
	}, "pipeline.step_reported", actor, map[string]any{"step": req.Step, "status": req.Status})
}

func (p *Postgres) RegisterModel(req api.RegisterModelRequest, actor string) (api.Model, error) {
	req.ProjectID = strings.TrimSpace(req.ProjectID)
	req.Name = strings.TrimSpace(req.Name)
	req.Version = strings.TrimSpace(req.Version)
	req.ArtifactURI = strings.TrimSpace(req.ArtifactURI)
	servingImage, err := normalizeServingImage(req.ServingImage)
	if err != nil {
		return api.Model{}, err
	}
	if err := p.mustExist("project", req.ProjectID); err != nil {
		return api.Model{}, err
	}
	if req.Name == "" || req.Version == "" || req.ArtifactURI == "" {
		return api.Model{}, errors.New("name, version and artifact_uri are required")
	}
	for _, model := range p.Models() {
		if model.ProjectID == req.ProjectID && model.Name == req.Name && model.Version == req.Version {
			return api.Model{}, ErrConflict
		}
	}
	gate := "passed"
	if strings.HasPrefix(req.ArtifactURI, "hf://") {
		gate = "needs_evaluation"
	}
	if accuracy, ok := req.Metrics["accuracy"]; ok && accuracy < .8 {
		gate = "failed"
	}
	model := api.Model{ID: id("mdl"), ProjectID: req.ProjectID, Name: req.Name, Version: req.Version, Stage: "candidate", ArtifactURI: req.ArtifactURI, ServingImage: servingImage, Metrics: req.Metrics, GateStatus: gate, DeploymentStatus: "not_deployed", CreatedAt: time.Now().UTC()}
	model.Source = req.Source
	return model, p.write("model", model.ID, model, "model.registered", actor, nil)
}

func (p *Postgres) PromoteModel(modelID, stage, actor string) (api.Model, error) {
	if stage != "staging" && stage != "production" && stage != "archived" {
		return api.Model{}, errors.New("stage must be staging, production or archived")
	}
	model, err := get[api.Model](p, "model", modelID)
	if err != nil {
		return model, err
	}
	if stage == "production" && model.GateStatus != "passed" {
		return model, errors.New("model evaluation gates have not passed")
	}
	model.PreviousStage = model.Stage
	model.Stage = stage
	return model, p.write("model", model.ID, model, "model.promoted", actor, map[string]any{"stage": stage})
}

func (p *Postgres) DeployModel(modelID string, weight int, actor string) (api.Model, error) {
	if weight < 0 || weight > 100 {
		return api.Model{}, errors.New("canary_weight must be between 0 and 100")
	}
	model, err := get[api.Model](p, "model", modelID)
	if err != nil {
		return model, err
	}
	if model.GateStatus != "passed" {
		return model, errors.New("model evaluation gates have not passed")
	}
	// Pending until a runtime reports the workload ready; never a
	// placeholder endpoint that suggests something is serving.
	model.DeploymentStatus, model.CanaryWeight, model.EndpointURL, model.DeploymentMessage = "pending", weight, "", ""
	return model, p.write("model", model.ID, model, "model.deployed", actor, map[string]any{"canary_weight": weight})
}

// SetModelEndpoint records the live serving endpoint after the serving
// manager has actually started the model server.
func (p *Postgres) SetModelEndpoint(modelID, endpoint, status, message string) (api.Model, error) {
	model, err := get[api.Model](p, "model", modelID)
	if err != nil {
		return model, err
	}
	model.EndpointURL, model.DeploymentStatus, model.DeploymentMessage = endpoint, status, message
	return model, p.write("model", model.ID, model, "model.endpoint_updated", "system", map[string]any{"endpoint": endpoint, "status": status})
}

func (p *Postgres) RollbackModel(modelID, actor string) (api.Model, error) {
	model, err := get[api.Model](p, "model", modelID)
	if err != nil {
		return model, err
	}
	if model.PreviousStage == "" {
		return model, errors.New("no previous stage is available")
	}
	model.Stage, model.PreviousStage, model.DeploymentStatus, model.CanaryWeight = model.PreviousStage, model.Stage, "rolled_back", 0
	return model, p.write("model", model.ID, model, "model.rolled_back", actor, nil)
}

func (p *Postgres) DeployAgent(req api.DeployAgentRequest, actor string) (api.Agent, error) {
	if err := NormalizeAgentRequest(&req); err != nil {
		return api.Agent{}, err
	}
	if err := p.mustExist("project", req.ProjectID); err != nil {
		return api.Agent{}, err
	}
	agent := api.Agent{ID: id("agt"), ProjectID: req.ProjectID, OwnerSubject: req.OwnerSubject, Name: req.Name, Version: req.Version, Image: req.Image, GraphModule: req.GraphModule, FlowJSON: req.FlowJSON, SnapshotID: req.SnapshotID, SnapshotRev: req.SnapshotRev, LLMBackend: req.LLMBackend, Status: "pending", Replicas: req.Replicas, Autoscaling: req.Autoscaling, Scaling: req.Scaling, Resources: req.Resources, Tools: req.Tools, CreatedAt: time.Now().UTC()}
	return agent, p.write("agent", agent.ID, agent, "agent.deployed", actor, nil)
}

func (p *Postgres) SetAgentTraffic(agentID string, weight int, actor string) (api.Agent, error) {
	if weight < 0 || weight > 100 {
		return api.Agent{}, errors.New("canary_weight must be between 0 and 100")
	}
	agent, err := get[api.Agent](p, "agent", agentID)
	if err != nil {
		return agent, err
	}
	agent.CanaryWeight = weight
	return agent, p.write("agent", agent.ID, agent, "agent.traffic_updated", actor, map[string]any{"canary_weight": weight})
}

func (p *Postgres) RegisterTool(req api.RegisterToolRequest, actor string) (api.Tool, error) {
	if req.Name == "" || req.Version == "" || len(req.InputSchema) == 0 {
		return api.Tool{}, errors.New("name, version and input_schema are required")
	}
	for _, tool := range p.Tools() {
		if tool.Name == req.Name && tool.Version == req.Version {
			return api.Tool{}, ErrConflict
		}
	}
	tool := api.Tool{ID: id("tool"), Name: req.Name, Version: req.Version, Description: req.Description, Tags: req.Tags, InputSchema: req.InputSchema, Status: "ready", CreatedAt: time.Now().UTC()}
	return tool, p.write("tool", tool.ID, tool, "tool.registered", actor, nil)
}

func (p *Postgres) FeatureViews() []api.FeatureView {
	return list[api.FeatureView](p, "feature_view")
}

// ApplyFeatureView upserts by name, mirroring `feast apply` semantics.
func (p *Postgres) ApplyFeatureView(req api.ApplyFeatureViewRequest, actor string) (api.FeatureView, error) {
	if req.Name == "" || req.Entity == "" || len(req.Fields) == 0 {
		return api.FeatureView{}, errors.New("name, entity and at least one field are required")
	}
	for _, existing := range p.FeatureViews() {
		if existing.Name == req.Name {
			existing.Entity = req.Entity
			existing.Fields = req.Fields
			existing.Tags = req.Tags
			existing.Source = req.Source
			existing.TTLSeconds = req.TTLSeconds
			return existing, p.write("feature_view", existing.ID, existing, "feature_view.applied", actor, nil)
		}
	}
	view := api.FeatureView{ID: id("fv"), Name: req.Name, Entity: req.Entity, Fields: req.Fields, Tags: req.Tags, Source: req.Source, TTLSeconds: req.TTLSeconds, Status: "registered", CreatedAt: time.Now().UTC()}
	return view, p.write("feature_view", view.ID, view, "feature_view.applied", actor, nil)
}

func (p *Postgres) ReportMaterialization(name string, entityCount int, actor string) (api.FeatureView, error) {
	if entityCount < 0 {
		return api.FeatureView{}, errors.New("entity_count cannot be negative")
	}
	for _, view := range p.FeatureViews() {
		if view.Name == name {
			now := time.Now().UTC()
			view.Status = "materialized"
			view.OnlineEntityCount = entityCount
			view.MaterializedAt = &now
			return view, p.write("feature_view", view.ID, view, "feature_view.materialized", actor, map[string]any{"entity_count": entityCount})
		}
	}
	return api.FeatureView{}, ErrNotFound
}

func (p *Postgres) AgentSessions(agentID string) []api.AgentSession {
	values := list[api.AgentSession](p, "agent_session")
	result := []api.AgentSession{}
	for _, value := range values {
		if agentID == "" || value.AgentID == agentID {
			result = append(result, value)
		}
	}
	return result
}
func (p *Postgres) AgentTraces(agentID string) []api.AgentTrace {
	values := list[api.AgentTrace](p, "agent_trace")
	result := []api.AgentTrace{}
	for _, value := range values {
		if agentID == "" || value.AgentID == agentID {
			result = append(result, value)
		}
	}
	return result
}
func (p *Postgres) RecordTrace(req api.RecordTraceRequest) (api.AgentTrace, error) {
	if req.AgentID == "" || req.SessionID == "" {
		return api.AgentTrace{}, errors.New("agent_id and session_id are required")
	}
	now := time.Now().UTC()
	trace := api.AgentTrace{ID: id("trace"), AgentID: req.AgentID, SessionID: req.SessionID, Name: req.Name, Status: req.Status, DurationMS: req.DurationMS, Tokens: req.InputTokens + req.OutputTokens, InputTokens: req.InputTokens, OutputTokens: req.OutputTokens, CostUSD: req.CostUSD, Metadata: req.Metadata, CreatedAt: now}
	if err := p.write("agent_trace", trace.ID, trace, "agent.trace_recorded", "trace-proxy", nil); err != nil {
		return trace, err
	}
	// Sessions are scoped per agent: two agents may legitimately use the same
	// session id (e.g. a shared conversation id), so the resource key is the
	// composite while the exposed session id stays client-chosen.
	sessionKey := req.AgentID + "/" + req.SessionID
	session, err := get[api.AgentSession](p, "agent_session", sessionKey)
	if errors.Is(err, ErrNotFound) {
		session = api.AgentSession{ID: req.SessionID, AgentID: req.AgentID, UserID: req.UserID, StartedAt: now}
	} else if err != nil {
		return trace, err
	}
	session.Status, session.CurrentNode, session.UpdatedAt = req.Status, req.CurrentNode, now
	session.UsageAvailable = mergedUsageAvailability(session.UsageAvailable, req.Metadata)
	session.Turns++
	session.InputTokens += req.InputTokens
	session.OutputTokens += req.OutputTokens
	session.CostUSD += req.CostUSD
	return trace, p.write("agent_session", sessionKey, session, "agent.session_updated", "trace-proxy", nil)
}

func (p *Postgres) write(kind, resourceID string, value any, action, actor string, metadata map[string]any) error {
	ctx := context.Background()
	tx, err := p.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := p.writeTx(ctx, tx, kind, resourceID, value, action, actor, metadata); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// rollbackTimeout bounds a rollback on a connection that stopped answering.
const rollbackTimeout = 5 * time.Second

// rollback ends a transaction that was not committed. It also runs after ctx has
// ended, so it has a deadline of its own. After a commit it does nothing.
func rollback(ctx context.Context, tx interface{ Rollback(context.Context) error }) {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
	defer cancel()
	_ = tx.Rollback(cleanup)
}

// mutate is write with a row lock: fn sees the current value and returns
// the next one, so concurrent reporters (parallel pipeline nodes) cannot
// overwrite each other's changes.
func mutate[T any](p *Postgres, kind, resourceID string, fn func(*T) error, action, actor string, metadata map[string]any) (T, error) {
	return mutateContext(context.Background(), p, kind, resourceID, fn, action, actor, metadata)
}

func mutateContext[T any](ctx context.Context, p *Postgres, kind, resourceID string, fn func(*T) error, action, actor string, metadata map[string]any) (T, error) {
	var value T
	tx, err := p.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return value, err
	}
	defer rollback(ctx, tx)
	var raw []byte
	err = tx.QueryRow(ctx, `SELECT payload FROM platform_resources WHERE tenant_id=$1 AND kind=$2 AND id=$3 FOR UPDATE`, p.tenant, kind, resourceID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return value, ErrNotFound
	}
	if err != nil {
		return value, err
	}
	if value, err = decodeStoredValue[T](raw); err != nil {
		return value, err
	}
	if err = fn(&value); err != nil {
		return value, err
	}
	if err = p.writeTx(ctx, tx, kind, resourceID, value, action, actor, metadata); err != nil {
		return value, err
	}
	return value, tx.Commit(ctx)
}

func (p *Postgres) writeTx(ctx context.Context, tx pgx.Tx, kind, resourceID string, value any, action, actor string, metadata map[string]any) error {
	payload, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO platform_resources (tenant_id,kind,id,payload) VALUES ($1,$2,$3,$4)
		ON CONFLICT (tenant_id,kind,id) DO UPDATE SET payload=EXCLUDED.payload, updated_at=now()`, p.tenant, kind, resourceID, payload)
	if err != nil {
		return err
	}
	return p.recordTx(ctx, tx, kind, resourceID, payload, action, actor, metadata)
}

// recordTx audits a change to a resource and queues its events in tx.
func (p *Postgres) recordTx(ctx context.Context, tx pgx.Tx, kind, resourceID string, payload []byte, action, actor string, metadata map[string]any) error {
	event := api.AuditEvent{ID: id("evt"), Action: action, Resource: kind, ResourceID: resourceID, Actor: actorOrAnonymous(actor), Metadata: metadata, CreatedAt: time.Now().UTC()}
	eventPayload, _ := json.Marshal(event)
	_, err := tx.Exec(ctx, `INSERT INTO audit_events (tenant_id,id,action,resource,resource_id,actor,metadata,created_at) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
		p.tenant, event.ID, event.Action, event.Resource, event.ResourceID, event.Actor, event.Metadata, event.CreatedAt)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO outbox_events (tenant_id,id,topic,event_key,payload) VALUES ($1,$2,$3,$4,$5)`,
		p.tenant, id("out"), "kionga.audit.operations", resourceID, eventPayload)
	if err != nil {
		return err
	}
	if commandTopic := topicForAction(action); commandTopic != "" {
		commandPayload, marshalErr := json.Marshal(map[string]any{
			"id": resourceID, "kind": kind, "action": action, "resource": json.RawMessage(payload),
			"actor": event.Actor, "tenant": p.tenant, "occurred_at": event.CreatedAt,
		})
		if marshalErr != nil {
			return marshalErr
		}
		if _, err = tx.Exec(ctx, `INSERT INTO outbox_events (tenant_id,id,topic,event_key,payload) VALUES ($1,$2,$3,$4,$5)`,
			p.tenant, id("out"), commandTopic, resourceID, commandPayload); err != nil {
			return err
		}
	}
	return nil
}

func (p *Postgres) PendingOutbox(ctx context.Context, limit int) ([]OutboxEvent, error) {
	rows, err := p.pool.Query(ctx, `SELECT sequence,id,topic,event_key,payload,attempts FROM outbox_events e
 WHERE tenant_id=$1 AND published_at IS NULL AND (retry_after IS NULL OR retry_after <= now())
 AND (topic='kionga.audit.operations' OR NOT EXISTS (
   SELECT 1 FROM outbox_events prior
   WHERE prior.topic<>'kionga.audit.operations' AND prior.tenant_id=e.tenant_id AND prior.topic=e.topic AND prior.event_key=e.event_key
     AND prior.sequence<e.sequence AND prior.published_at IS NULL
 ))
 ORDER BY sequence FOR UPDATE OF e SKIP LOCKED LIMIT $2`, p.tenant, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var events []OutboxEvent
	for rows.Next() {
		var event OutboxEvent
		if err := rows.Scan(&event.Sequence, &event.ID, &event.Topic, &event.Key, &event.Payload, &event.Attempts); err != nil {
			return nil, err
		}
		events = append(events, event)
	}
	return events, rows.Err()
}

const markPublishedSQL = `UPDATE outbox_events SET published_at=now(), attempts=attempts+1, last_error=NULL, retry_after=NULL WHERE tenant_id=$1 AND sequence=$2`

func (p *Postgres) MarkPublished(ctx context.Context, sequence int64) error {
	_, err := p.pool.Exec(ctx, markPublishedSQL, p.tenant, sequence)
	return err
}

const markFailedSQL = `UPDATE outbox_events SET attempts=attempts+1,last_error=$3,
        retry_after=clock_timestamp() + least(60, 2 << least(5, attempts)) * interval '1 second'
        WHERE tenant_id=$1 AND sequence=$2 AND published_at IS NULL`

func (p *Postgres) MarkFailed(ctx context.Context, sequence int64, publishErr error) error {
	_, err := p.pool.Exec(ctx, markFailedSQL, p.tenant, sequence, publishErr.Error())
	return err
}

// list returns the records of a kind for display. A failed read looks like an
// empty list, so nothing that decides access may use it: see readList.
func list[T any](p *Postgres, kind string) []T {
	values, err := readList[T](context.Background(), p, kind)
	if err != nil {
		return []T{}
	}
	return values
}

// readList returns the records of a kind, or ErrUnavailable when they could not
// all be read. A record that does not decode is left out.
func readList[T any](ctx context.Context, p *Postgres, kind string) ([]T, error) {
	raws, err := p.readDocuments(ctx, p.pool, kind)
	if err != nil {
		return nil, err
	}
	result := make([]T, 0, len(raws))
	for _, raw := range raws {
		if value, err := decodeStoredValue[T](raw); err == nil {
			result = append(result, value)
		}
	}
	return result, nil
}

// readAll is readList for a count: a record that does not decode is an error that
// names it, because nobody can tell whose it is.
func readAll[T any](ctx context.Context, p *Postgres, kind string) ([]T, error) {
	raws, err := p.readDocuments(ctx, p.pool, kind)
	if err != nil {
		return nil, err
	}
	result := make([]T, 0, len(raws))
	for _, raw := range raws {
		value, err := decodeStoredValue[T](raw)
		if err != nil {
			var record struct{ ID, Name any }
			_ = json.Unmarshal(raw, &record)
			return nil, damaged(Document{Kind: kind, ID: fmt.Sprint(cmp.Or(record.ID, record.Name))}, err)
		}
		result = append(result, value)
	}
	return result, nil
}

func get[T any](p *Postgres, kind, resourceID string) (T, error) {
	var raw []byte
	err := p.pool.QueryRow(context.Background(), `SELECT payload FROM platform_resources WHERE tenant_id=$1 AND kind=$2 AND id=$3`, p.tenant, kind, resourceID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		var value T
		return value, ErrNotFound
	}
	if err != nil {
		var value T
		return value, unavailable(err)
	}
	value, err := decodeStoredValue[T](raw)
	if err != nil {
		return value, damaged(Document{Kind: kind, ID: resourceID}, err)
	}
	return value, nil
}

func decodeStoredValue[T any](raw []byte) (T, error) {
	var value T
	if err := json.Unmarshal(raw, &value); err != nil {
		return value, err
	}
	if agent, ok := any(&value).(*api.Agent); ok {
		NormalizeAgentRecord(agent)
	}
	return value, nil
}

// mustExist returns ErrNotFound for a record that is not there, and
// ErrUnavailable when nobody can tell.
func (p *Postgres) mustExist(kind, resourceID string) error {
	var exists bool
	if err := p.pool.QueryRow(context.Background(), `SELECT EXISTS(SELECT 1 FROM platform_resources WHERE tenant_id=$1 AND kind=$2 AND id=$3)`, p.tenant, kind, resourceID).Scan(&exists); err != nil {
		return unavailable(err)
	}
	if !exists {
		return ErrNotFound
	}
	return nil
}

func actorOrAnonymous(actor string) string {
	if actor == "" {
		return "anonymous"
	}
	return actor
}

func topicForAction(action string) string {
	switch {
	case strings.HasPrefix(action, "pipeline."):
		return "kionga.pipeline.commands"
	case strings.HasPrefix(action, "model."):
		return "kionga.model.commands"
	case strings.HasPrefix(action, "agent."):
		return "kionga.agent.commands"
	case strings.HasPrefix(action, "tool."):
		return "kionga.tool.commands"
	case strings.HasPrefix(action, "connection."):
		return "kionga.connection.commands"
	case action == "access.upserted" || action == "access.deleted":
		// Access requests and reviews are audit records, not workspace grants.
		return "kionga.workspace.commands"
	default:
		return ""
	}
}

func (p *Postgres) String() string { return fmt.Sprintf("postgres(tenant=%s)", p.tenant) }

// PendingOutbox returns a snapshot. Another replica can publish that row
// before we reach it. Revalidate its generation and hold just that command
// row until the broker call and its acknowledgement have finished.
func (p *Postgres) publishCommand(ctx context.Context, event OutboxEvent, publish func() error) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var seq int64
	err = tx.QueryRow(ctx, `SELECT sequence FROM outbox_events WHERE tenant_id=$1 AND sequence=$2 AND attempts=$3 AND published_at IS NULL
 AND (retry_after IS NULL OR retry_after<=now()) FOR UPDATE SKIP LOCKED`, p.tenant, event.Sequence, event.Attempts).Scan(&seq)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if failure := publish(); failure != nil {
		_, err = tx.Exec(ctx, markFailedSQL, p.tenant, seq, failure.Error())
	} else {
		_, err = tx.Exec(ctx, markPublishedSQL, p.tenant, seq)
	}
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}
