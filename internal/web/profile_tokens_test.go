package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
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

var tokenInPage = regexp.MustCompile(`atria_[A-Za-z0-9_-]{43}`)

// The user creates a token on /profile, copies it from the page that shows
// it once, sees it in the list and revokes it.
func TestProfileTokenManagement(t *testing.T) {
	db, user := testutil.SetupTestDB(t)
	r := newTestRouter(t, NewServer(db))
	asUser(t, user)

	page := getWithCookie(r, "/profile", nil)
	require.Equal(t, http.StatusOK, page.Code)
	assert.Contains(t, page.Body.String(), `id="api-tokens"`)
	assert.Contains(t, page.Body.String(), "You have no API tokens.")
	assert.Contains(t, page.Body.String(), `value="tags:write"`)

	w := postForm(r, "/api/profile/tokens", user, url.Values{
		"name":  {"summarizer"},
		"scope": {"articles:read", "tags:write"},
		"days":  {"30"},
	})
	// Post/Redirect/Get: the form answers with a redirect, which carries a
	// one-time key, never the secret.
	require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
	location := w.Header().Get("Location")
	require.True(t, strings.HasPrefix(location, "/profile?new_token="), location)
	assert.False(t, tokenInPage.MatchString(location), "the secret is not in the URL")
	assert.False(t, tokenInPage.MatchString(w.Body.String()))
	for _, cookie := range w.Result().Cookies() {
		assert.False(t, tokenInPage.MatchString(cookie.Value), "the secret is not in a cookie")
	}

	// A browser does not send the #fragment.
	location, _, _ = strings.Cut(location, "#")
	shown := getWithCookie(r, location, nil)
	require.Equal(t, http.StatusOK, shown.Code)
	secret := tokenInPage.FindString(shown.Body.String())
	require.NotEmpty(t, secret, "the page shows the new token")
	assert.Contains(t, shown.Body.String(), "only once")
	assert.Equal(t, "no-store", shown.Header().Get("Cache-Control"))

	reload := getWithCookie(r, location, nil)
	assert.False(t, tokenInPage.MatchString(reload.Body.String()), "a reload does not show the token again")
	assert.Contains(t, reload.Body.String(), "was shown already")
	list, err := auth.ListTokens(t.Context(), db, user.ID)
	require.NoError(t, err)
	assert.Len(t, list, 1, "a reload makes no second token")

	tok, err := auth.Authenticate(t.Context(), db, secret)
	require.NoError(t, err)
	assert.Equal(t, "summarizer", tok.Name)
	assert.Equal(t, []auth.Scope{auth.ScopeArticlesRead, auth.ScopeTagsWrite}, tok.Scopes)
	assert.WithinDuration(t, time.Now().Add(30*24*time.Hour), tok.ExpiresAt, time.Minute)

	t.Run("the list shows the token but never the secret again", func(t *testing.T) {
		body := getWithCookie(r, "/profile", nil).Body.String()
		assert.Contains(t, body, "summarizer")
		assert.Contains(t, body, tok.Prefix+"…")
		assert.Contains(t, body, "articles:read, tags:write")
		assert.NotContains(t, body, secret)
		assert.Contains(t, body, "/api/profile/tokens/"+tok.ID.String()+"/revoke")
	})

	t.Run("a token without permissions is not created", func(t *testing.T) {
		w := postForm(r, "/api/profile/tokens", user, url.Values{"name": {"empty"}, "days": {"30"}})
		assert.Equal(t, http.StatusFound, w.Code)
		assert.Equal(t, "/profile#api-tokens", w.Header().Get("Location"))
		list, _ := auth.ListTokens(t.Context(), db, user.ID)
		assert.Len(t, list, 1)
	})

	t.Run("an unknown permission is not created", func(t *testing.T) {
		w := postForm(r, "/api/profile/tokens", user, url.Values{"name": {"x"}, "scope": {"admin:write"}})
		assert.Equal(t, http.StatusFound, w.Code)
		list, _ := auth.ListTokens(t.Context(), db, user.ID)
		assert.Len(t, list, 1)
	})

	t.Run("a lifetime that is not one of the choices is not created", func(t *testing.T) {
		for _, days := range []string{"", "0", "-5", "abc", "45", "99999999999"} {
			w := postForm(r, "/api/profile/tokens", user, url.Values{"name": {"x"}, "scope": {"notes:read"}, "days": {days}})
			assert.Equal(t, http.StatusFound, w.Code, days)
		}
		list, _ := auth.ListTokens(t.Context(), db, user.ID)
		assert.Len(t, list, 1)
	})

	t.Run("a lifetime over 365 days is not created", func(t *testing.T) {
		w := postForm(r, "/api/profile/tokens", user, url.Values{"name": {"x"}, "scope": {"notes:read"}, "days": {"400"}})
		assert.Equal(t, http.StatusFound, w.Code)
		list, _ := auth.ListTokens(t.Context(), db, user.ID)
		assert.Len(t, list, 1)
	})

	t.Run("creating needs the CSRF token", func(t *testing.T) {
		form := url.Values{"name": {"x"}, "scope": {"notes:read"}}
		req := httptest.NewRequest(http.MethodPost, "/api/profile/tokens", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		assert.Equal(t, http.StatusForbidden, w.Code)
	})

	t.Run("another user cannot revoke it", func(t *testing.T) {
		other, err := users.CreateUser(t.Context(), db, "other@atria.local", "Other", "a-long-password-1", core.RoleUser)
		require.NoError(t, err)
		asUser(t, other)
		w := postForm(r, "/api/profile/tokens/"+tok.ID.String()+"/revoke", other, url.Values{})
		assert.Equal(t, http.StatusFound, w.Code)
		asUser(t, user)

		_, err = auth.Authenticate(t.Context(), db, secret)
		assert.NoError(t, err, "the token still works")
	})

	t.Run("revoke", func(t *testing.T) {
		w := postForm(r, "/api/profile/tokens/"+tok.ID.String()+"/revoke", user, url.Values{})
		assert.Equal(t, http.StatusFound, w.Code)
		_, err := auth.Authenticate(t.Context(), db, secret)
		assert.ErrorIs(t, err, auth.ErrTokenInvalid)

		body := getWithCookie(r, "/profile", nil).Body.String()
		assert.Contains(t, body, "revoked")
		assert.NotContains(t, body, "/api/profile/tokens/"+tok.ID.String()+"/revoke", "a revoked token has no revoke button")
	})

	t.Run("a bad ID is not found", func(t *testing.T) {
		w := postForm(r, "/api/profile/tokens/not-a-uuid/revoke", user, url.Values{})
		assert.Equal(t, http.StatusFound, w.Code)
	})
}

// Every page warns about a token that expires within 14 days, also after an
// HTMX navigation, but not inside a smaller HTMX swap.
func TestTokenExpiryNotice(t *testing.T) {
	db, user := testutil.SetupTestDB(t)
	r := newTestRouter(t, NewServer(db))
	asUser(t, user)

	const notice = "token-expiry-notice"
	assert.NotContains(t, getWithCookie(r, "/notes", nil).Body.String(), notice)

	_, _, err := auth.CreateToken(t.Context(), db, user.ID, "far", []auth.Scope{auth.ScopeNotesRead}, 60*24*time.Hour)
	require.NoError(t, err)
	assert.NotContains(t, getWithCookie(r, "/notes", nil).Body.String(), notice, "60 days is not soon")

	_, soon, err := auth.CreateToken(t.Context(), db, user.ID, "soon", []auth.Scope{auth.ScopeNotesRead}, 10*24*time.Hour)
	require.NoError(t, err)

	body := getWithCookie(r, "/notes", nil).Body.String()
	assert.Contains(t, body, notice)
	assert.Contains(t, body, "An API token expires within 14 days")
	assert.Contains(t, body, `href="/profile#api-tokens"`)

	htmx := func(target string) string {
		req := httptest.NewRequest(http.MethodGet, "/notes", nil)
		req.Header.Set("HX-Request", "true")
		req.Header.Set("HX-Target", target)
		req.Header.Set("X-Atria-Build", uiBuild())
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code)
		return w.Body.String()
	}
	assert.Contains(t, htmx("main-content"), notice)
	assert.NotContains(t, htmx("search-results"), notice)

	require.NoError(t, auth.RevokeToken(t.Context(), db, user.ID, soon.ID))
	assert.NotContains(t, getWithCookie(r, "/notes", nil).Body.String(), notice, "a revoked token needs no warning")
}

func TestScopeKindsCoverTheCatalog(t *testing.T) {
	var all []auth.Scope
	for _, k := range scopeKinds() {
		assert.NotEmpty(t, k.Read, k.Title)
		assert.NotEqual(t, strings.ToLower(k.Title), k.Title, "%s has a title", k.Title)
		all = append(all, k.Read)
		if k.Write != "" {
			all = append(all, k.Write)
		}
	}
	assert.ElementsMatch(t, auth.AllScopes, all)
}
