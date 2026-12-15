package main

import (
	"encoding/json"
	"regexp"
	"testing"

	"atria/internal/auth"
	"atria/internal/testutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var tokenSecretRe = regexp.MustCompile(`(?m)^atria_[A-Za-z0-9_-]{43}$`)

// The user makes a token for an agent, sees it in the list without the
// secret, and revokes it by name; the secret then stops working.
func TestTokenCommands(t *testing.T) {
	db, user := testutil.SetupTestDB(t)
	t.Setenv("DATABASE_URL", testutil.TestDatabaseURL(t))
	t.Setenv("ATRIA_USER", user.Email)

	out := mustCLI(t, "token", "create", "summarizer", "--scope", "articles:read,tags:write", "--days", "30")
	secret := tokenSecretRe.FindString(out)
	require.NotEmpty(t, secret, out)
	assert.Contains(t, out, "articles:read, tags:write")
	assert.Contains(t, out, "only now")

	tok, err := auth.Authenticate(t.Context(), db, secret)
	require.NoError(t, err)
	assert.Equal(t, user.ID, tok.UserID)

	t.Run("list does not show the secret", func(t *testing.T) {
		out := mustCLI(t, "token", "list")
		assert.Contains(t, out, "summarizer")
		assert.Contains(t, out, tok.Prefix)
		assert.Contains(t, out, "active")
		assert.NotContains(t, out, secret)

		out = mustCLI(t, "token", "list", "--format", "json")
		var list []map[string]any
		require.NoError(t, json.Unmarshal([]byte(out), &list), out)
		require.Len(t, list, 1)
		assert.NotContains(t, out, secret)
	})

	t.Run("bad input is rejected", func(t *testing.T) {
		_, err := runCLI(t, "token", "create", "x", "--scope", "notes:delete")
		assert.ErrorContains(t, err, "notes:delete")
		_, err = runCLI(t, "token", "create", "x", "--scope", "notes:read", "--days", "400")
		assert.Error(t, err)
		_, err = runCLI(t, "token", "create", "x")
		assert.Error(t, err, "--scope is required")
	})

	t.Run("revoke by name", func(t *testing.T) {
		out := mustCLI(t, "token", "revoke", "summarizer")
		assert.Contains(t, out, "Revoked")

		_, err := auth.Authenticate(t.Context(), db, secret)
		assert.ErrorIs(t, err, auth.ErrTokenInvalid)

		_, err = runCLI(t, "token", "revoke", "summarizer")
		assert.Error(t, err, "a revoked token is not found again")

		out = mustCLI(t, "token", "list")
		assert.Contains(t, out, "revoked")
	})
}
