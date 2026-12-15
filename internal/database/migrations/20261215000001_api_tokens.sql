-- +goose Up

-- API tokens for agents and scripts. The token is a secret string; the
-- database stores only its SHA-256, the same as sessions. A revoked token
-- keeps its row so that logs and audit records can still name it.
-- Design: docs/architecture/permissions.md, section 6.
CREATE TABLE api_tokens (
    id UUID PRIMARY KEY,
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name TEXT NOT NULL CHECK (length(trim(name)) BETWEEN 1 AND 100),
    token_hash BYTEA NOT NULL UNIQUE,
    token_prefix TEXT NOT NULL,
    scopes TEXT[] NOT NULL CHECK (cardinality(scopes) > 0),
    expires_at TIMESTAMPTZ NOT NULL,
    last_used_at TIMESTAMPTZ,
    revoked_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CHECK (expires_at > created_at)
);
CREATE INDEX idx_api_tokens_user_id ON api_tokens(user_id);

-- +goose Down

DROP TABLE IF EXISTS api_tokens;
