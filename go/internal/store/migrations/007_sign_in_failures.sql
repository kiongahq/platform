-- Failed local (password) sign-ins per account, so every gateway replica
-- applies one shared limit instead of each counting its own attempts. The
-- account is stored as a SHA-256, never the name typed into the form. A row
-- lasts until fifteen minutes after its latest failure and is then purged.
CREATE TABLE IF NOT EXISTS sign_in_failures (
    tenant_id TEXT NOT NULL,
    account_hash TEXT NOT NULL,
    failures INTEGER NOT NULL,
    last_failure TIMESTAMPTZ NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (tenant_id, account_hash)
);
CREATE INDEX IF NOT EXISTS sign_in_failures_expiry_idx ON sign_in_failures (expires_at);
ALTER TABLE sign_in_failures ENABLE ROW LEVEL SECURITY;
ALTER TABLE sign_in_failures FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS sign_in_failures_tenant ON sign_in_failures;
CREATE POLICY sign_in_failures_tenant ON sign_in_failures
    USING (tenant_id = current_setting('app.tenant_id', true))
    WITH CHECK (tenant_id = current_setting('app.tenant_id', true));
