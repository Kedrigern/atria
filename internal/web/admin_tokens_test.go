package web

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"atria/internal/auth"
	"atria/internal/core"
	"atria/internal/testutil"
	"atria/internal/users"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The admin sees the tokens of all users, without the secrets, and revokes
// a leaked one. A user without the admin role sees neither.
func TestAdminTokenView(t *testing.T) {
	db, user := testutil.SetupTestDB(t)
	r := newTestRouter(t, NewServer(db))

	admin, err := users.CreateUser(t.Context(), db, "admin@atria.local", "Admin", "a-long-password-1", core.RoleAdmin)
	require.NoError(t, err)

	secret, tok, err := auth.CreateToken(t.Context(), db, user.ID, "leaky script", []auth.Scope{auth.ScopeNotesWrite}, 90*24*time.Hour)
	require.NoError(t, err)
	_, own, err := auth.CreateToken(t.Context(), db, admin.ID, "admin cron", []auth.Scope{auth.ScopeRSSRead}, 90*24*time.Hour)
	require.NoError(t, err)

	t.Run("a user cannot open the page or revoke", func(t *testing.T) {
		asUser(t, user)
		assert.NotContains(t, getWithCookie(r, "/profile", nil).Body.String(), `href="/settings/tokens"`, "no tab for a user")

		w := getWithCookie(r, "/settings/tokens", nil)
		assert.Equal(t, http.StatusSeeOther, w.Code)
		assert.NotContains(t, w.Body.String(), "leaky script")

		other, err := users.CreateUser(t.Context(), db, "other@atria.local", "Other", "a-long-password-1", core.RoleUser)
		require.NoError(t, err)
		_, otherTok, err := auth.CreateToken(t.Context(), db, other.ID, "other", []auth.Scope{auth.ScopeRSSRead}, time.Hour)
		require.NoError(t, err)
		w = postForm(r, "/api/settings/tokens/"+otherTok.ID.String()+"/revoke", user, url.Values{})
		assert.Equal(t, http.StatusSeeOther, w.Code)
		list, err := auth.ListTokens(t.Context(), db, other.ID)
		require.NoError(t, err)
		assert.Nil(t, list[0].RevokedAt, "a user cannot revoke another user's token")
	})

	asUser(t, admin)

	t.Run("the admin sees all tokens without the secret", func(t *testing.T) {
		assert.Contains(t, getWithCookie(r, "/profile", nil).Body.String(), `href="/settings/tokens"`)

		w := getWithCookie(r, "/settings/tokens", nil)
		require.Equal(t, http.StatusOK, w.Code)
		body := w.Body.String()
		assert.Contains(t, body, "leaky script")
		assert.Contains(t, body, user.Email)
		assert.Contains(t, body, "notes:write")
		assert.Contains(t, body, tok.Prefix+"…")
		assert.Contains(t, body, "admin cron")
		assert.Contains(t, body, "/api/settings/tokens/"+own.ID.String()+"/revoke")
		assert.NotContains(t, body, secret)
		assert.NotRegexp(t, tokenInPage, body)
	})

	t.Run("the admin revokes a token of another user", func(t *testing.T) {
		w := postForm(r, "/api/settings/tokens/"+tok.ID.String()+"/revoke", admin, url.Values{})
		assert.Equal(t, http.StatusSeeOther, w.Code)
		assert.Equal(t, "/settings/tokens", w.Header().Get("Location"))

		_, err := auth.Authenticate(t.Context(), db, secret)
		assert.ErrorIs(t, err, auth.ErrTokenInvalid)

		body := getWithCookie(r, "/settings/tokens", nil).Body.String()
		assert.Contains(t, body, "revoked")
		assert.NotContains(t, body, "/api/settings/tokens/"+tok.ID.String()+"/revoke")
	})

	t.Run("an unknown token is not found", func(t *testing.T) {
		for _, id := range []string{core.NewUUID().String(), "nope"} {
			w := postForm(r, "/api/settings/tokens/"+id+"/revoke", admin, url.Values{})
			assert.Equal(t, http.StatusSeeOther, w.Code)
		}
	})
}

func TestRevokeAnyToken(t *testing.T) {
	db, user := testutil.SetupTestDB(t)
	_, tok, err := auth.CreateToken(t.Context(), db, user.ID, "x", []auth.Scope{auth.ScopeNotesRead}, time.Hour)
	require.NoError(t, err)

	owner, err := auth.RevokeAnyToken(t.Context(), db, tok.ID)
	require.NoError(t, err)
	assert.Equal(t, user.ID, owner)

	_, err = auth.RevokeAnyToken(t.Context(), db, tok.ID)
	assert.NoError(t, err, "revoking twice is fine")

	_, err = auth.RevokeAnyToken(t.Context(), db, core.NewUUID())
	assert.ErrorIs(t, err, auth.ErrTokenNotFound)

	all, err := auth.ListAllTokens(t.Context(), db)
	require.NoError(t, err)
	require.Len(t, all, 1)
	assert.Equal(t, user.Email, all[0].UserEmail)
	assert.NotNil(t, all[0].RevokedAt)
}
