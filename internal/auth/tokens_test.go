package auth_test

import (
	"crypto/sha256"
	"strings"
	"testing"
	"time"

	"atria/internal/auth"
	"atria/internal/core"
	"atria/internal/testutil"
	"atria/internal/users"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTokenLifecycle(t *testing.T) {
	db, user := testutil.SetupTestDB(t)
	defer db.Close()
	ctx := t.Context()

	secret, tok, err := auth.CreateToken(ctx, db, user.ID, "  claude.ai  ", []auth.Scope{auth.ScopeArticlesRead, auth.ScopeTagsWrite, auth.ScopeArticlesRead}, auth.DefaultTokenTTL)
	require.NoError(t, err)

	t.Run("the secret has the prefix and is not stored", func(t *testing.T) {
		assert.True(t, strings.HasPrefix(secret, auth.TokenPrefix))
		assert.Len(t, secret, len(auth.TokenPrefix)+43, "32 random bytes in base64url")
		assert.True(t, strings.HasPrefix(secret, tok.Prefix))
		assert.Less(t, len(tok.Prefix), len(secret))

		var stored []byte
		require.NoError(t, db.QueryRow(`SELECT token_hash FROM api_tokens WHERE id = $1`, tok.ID).Scan(&stored))
		sum := sha256.Sum256([]byte(secret))
		assert.Equal(t, sum[:], stored)

		var n int
		require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM api_tokens WHERE position($1 IN token_prefix || name) > 0`, secret).Scan(&n))
		assert.Zero(t, n, "the full secret is in no column")
	})

	t.Run("name is trimmed, scopes are unique, expiry is the default", func(t *testing.T) {
		assert.Equal(t, "claude.ai", tok.Name)
		assert.Equal(t, []auth.Scope{auth.ScopeArticlesRead, auth.ScopeTagsWrite}, tok.Scopes)
		assert.WithinDuration(t, time.Now().Add(auth.DefaultTokenTTL), tok.ExpiresAt, time.Minute)
	})

	t.Run("authenticate returns the token and records the use", func(t *testing.T) {
		got, err := auth.Authenticate(ctx, db, secret)
		require.NoError(t, err)
		assert.Equal(t, tok.ID, got.ID)
		assert.Equal(t, user.ID, got.UserID)
		assert.True(t, got.ScopeSet().Has(auth.ScopeTagsRead), "tags:write includes tags:read")
		assert.False(t, got.ScopeSet().Has(auth.ScopeNotesRead))
		require.NotNil(t, got.LastUsedAt)

		// A second request within a minute does not write.
		_, err = db.Exec(`UPDATE api_tokens SET last_used_at = NOW() - interval '30 seconds' WHERE id = $1`, tok.ID)
		require.NoError(t, err)
		again, err := auth.Authenticate(ctx, db, secret)
		require.NoError(t, err)
		assert.WithinDuration(t, time.Now().Add(-30*time.Second), *again.LastUsedAt, 5*time.Second)
	})

	t.Run("unknown and malformed secrets are invalid", func(t *testing.T) {
		for _, s := range []string{"", "atria_", secret + "x", strings.TrimPrefix(secret, auth.TokenPrefix), "Bearer " + secret} {
			_, err := auth.Authenticate(ctx, db, s)
			assert.ErrorIs(t, err, auth.ErrTokenInvalid, s)
		}
	})

	t.Run("list shows the token without the secret", func(t *testing.T) {
		list, err := auth.ListTokens(ctx, db, user.ID)
		require.NoError(t, err)
		require.Len(t, list, 1)
		assert.Equal(t, tok.ID, list[0].ID)
		assert.Equal(t, "active", list[0].Status(time.Now()))
		assert.False(t, list[0].ExpiresSoon(time.Now()))
	})

	t.Run("another user can neither see nor revoke it", func(t *testing.T) {
		other, err := users.CreateUser(ctx, db, "other@atria.local", "Other", "a-long-password-1", core.RoleUser)
		require.NoError(t, err)

		list, err := auth.ListTokens(ctx, db, other.ID)
		require.NoError(t, err)
		assert.Empty(t, list)
		assert.ErrorIs(t, auth.RevokeToken(ctx, db, other.ID, tok.ID), auth.ErrTokenNotFound)

		_, err = auth.Authenticate(ctx, db, secret)
		assert.NoError(t, err, "the token still works")
	})

	t.Run("a revoked token is invalid and keeps its row", func(t *testing.T) {
		require.NoError(t, auth.RevokeToken(ctx, db, user.ID, tok.ID))
		require.NoError(t, auth.RevokeToken(ctx, db, user.ID, tok.ID), "revoking twice is fine")

		_, err := auth.Authenticate(ctx, db, secret)
		assert.ErrorIs(t, err, auth.ErrTokenInvalid)

		list, err := auth.ListTokens(ctx, db, user.ID)
		require.NoError(t, err)
		require.Len(t, list, 1)
		assert.Equal(t, "revoked", list[0].Status(time.Now()))
	})

	t.Run("an expired token is invalid", func(t *testing.T) {
		secret, tok, err := auth.CreateToken(ctx, db, user.ID, "short", []auth.Scope{auth.ScopeNotesRead}, time.Hour)
		require.NoError(t, err)
		_, err = db.Exec(`UPDATE api_tokens SET created_at = NOW() - interval '2 hours', expires_at = NOW() - interval '1 second' WHERE id = $1`, tok.ID)
		require.NoError(t, err)

		_, err = auth.Authenticate(ctx, db, secret)
		assert.ErrorIs(t, err, auth.ErrTokenInvalid)
	})

	t.Run("deleting the user deletes the tokens", func(t *testing.T) {
		_, err := db.Exec(`DELETE FROM users WHERE id = $1`, user.ID)
		require.NoError(t, err)
		var n int
		require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM api_tokens WHERE user_id = $1`, user.ID).Scan(&n))
		assert.Zero(t, n)
	})
}

func TestCreateTokenValidation(t *testing.T) {
	db, user := testutil.SetupTestDB(t)
	defer db.Close()
	ctx := t.Context()
	read := []auth.Scope{auth.ScopeArticlesRead}

	cases := map[string]struct {
		name   string
		scopes []auth.Scope
		ttl    time.Duration
	}{
		"empty name":     {"  ", read, time.Hour},
		"long name":      {strings.Repeat("a", 101), read, time.Hour},
		"no scopes":      {"x", nil, time.Hour},
		"unknown scope":  {"x", []auth.Scope{"admin:write"}, time.Hour},
		"zero lifetime":  {"x", read, 0},
		"over 365 days":  {"x", read, auth.MaxTokenTTL + time.Hour},
		"negative ttl":   {"x", read, -time.Hour},
		"empty scope id": {"x", []auth.Scope{""}, time.Hour},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, _, err := auth.CreateToken(ctx, db, user.ID, tc.name, tc.scopes, tc.ttl)
			assert.Error(t, err)
		})
	}

	_, tok, err := auth.CreateToken(ctx, db, user.ID, "max", read, auth.MaxTokenTTL)
	require.NoError(t, err, "exactly 365 days is allowed")
	assert.WithinDuration(t, time.Now().Add(auth.MaxTokenTTL), tok.ExpiresAt, time.Minute)
}

func TestTokenExpiresSoon(t *testing.T) {
	now := time.Now()
	tok := auth.Token{ExpiresAt: now.Add(10 * 24 * time.Hour)}
	assert.True(t, tok.ExpiresSoon(now))

	tok.ExpiresAt = now.Add(20 * 24 * time.Hour)
	assert.False(t, tok.ExpiresSoon(now))

	tok.ExpiresAt = now.Add(-time.Hour)
	assert.Equal(t, "expired", tok.Status(now))
	assert.False(t, tok.ExpiresSoon(now), "an expired token is not 'soon'")
}

func TestParseScopes(t *testing.T) {
	got, err := auth.ParseScopes([]string{" notes:write", "notes:write", "tags:read"})
	require.NoError(t, err)
	assert.Equal(t, []auth.Scope{auth.ScopeNotesWrite, auth.ScopeTagsRead}, got)

	_, err = auth.ParseScopes([]string{"notes:delete"})
	assert.ErrorContains(t, err, "notes:delete")
}

func TestTokenInputErrorsAreInputErrors(t *testing.T) {
	db, user := testutil.SetupTestDB(t)
	defer db.Close()

	_, _, err := auth.CreateToken(t.Context(), db, user.ID, "", []auth.Scope{auth.ScopeNotesRead}, time.Hour)
	var inputErr *auth.InputError
	assert.ErrorAs(t, err, &inputErr)

	_, err = auth.ParseScopes(nil)
	assert.ErrorAs(t, err, &inputErr)
}
