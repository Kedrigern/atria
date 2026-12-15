package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"atria/internal/auth"
	"atria/internal/testutil"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func apiGet(r http.Handler, path, authorization string, setup ...func(*http.Request)) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	for _, f := range setup {
		f(req)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestAPIV1Me(t *testing.T) {
	db, user := testutil.SetupTestDB(t)
	t.Setenv("ATRIA_ENV", "production")
	t.Setenv("SESSION_SECRET", testSecret)
	t.Setenv("PROXY_AUTH_HEADER", "Remote-Email")
	t.Setenv("PROXY_ALLOWLIST", "192.0.2.1")
	r := newTestRouter(t, NewServer(db))

	secret, tok, err := auth.CreateToken(t.Context(), db, user.ID, "agent", []auth.Scope{auth.ScopeArticlesWrite}, 10*24*time.Hour)
	require.NoError(t, err)

	t.Run("a valid token gets the user and the scopes", func(t *testing.T) {
		w := apiGet(r, "/api/v1/me", "Bearer "+secret)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.Contains(t, w.Header().Get("Content-Type"), "application/json")

		var resp apiMeResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		assert.Equal(t, user.Email, resp.User.Email)
		assert.Equal(t, tok.ID.String(), resp.Token.ID)
		assert.Equal(t, "agent", resp.Token.Name)
		assert.Equal(t, []auth.Scope{auth.ScopeArticlesRead, auth.ScopeArticlesWrite}, resp.Token.Scopes)
		assert.True(t, resp.Token.ExpiresSoon, "10 days is within the warning")
		assert.NotContains(t, w.Body.String(), secret)
	})

	t.Run("the scheme is case-insensitive", func(t *testing.T) {
		assert.Equal(t, http.StatusOK, apiGet(r, "/api/v1/me", "bearer "+secret).Code)
	})

	t.Run("missing or wrong credentials get 401", func(t *testing.T) {
		for _, header := range []string{"", "Bearer", "Bearer ", "Basic " + secret, secret, "Bearer atria_nope", "Bearer " + secret + "x"} {
			w := apiGet(r, "/api/v1/me", header)
			assert.Equal(t, http.StatusUnauthorized, w.Code, header)
			assert.Contains(t, w.Header().Get("WWW-Authenticate"), "Bearer", header)
		}
	})

	t.Run("the session cookie is not accepted", func(t *testing.T) {
		w := postLogin(r, user.Email, "pass", nil)
		cookie := sessionCookieFrom(w)
		require.NotNil(t, cookie)
		require.Equal(t, http.StatusOK, getWithCookie(r, "/profile", cookie).Code, "the cookie works on the web")

		assert.Equal(t, http.StatusUnauthorized, getWithCookie(r, "/api/v1/me", cookie).Code)
	})

	t.Run("the proxy header is not accepted", func(t *testing.T) {
		w := apiGet(r, "/api/v1/me", "", func(req *http.Request) {
			req.RemoteAddr = "192.0.2.1:1234"
			req.Header.Set("Remote-Email", user.Email)
		})
		assert.Equal(t, http.StatusUnauthorized, w.Code)
	})

	t.Run("a token does not open the web pages or the HTMX API", func(t *testing.T) {
		require.Equal(t, http.StatusOK, getWithCookie(r, "/api/tags/options", sessionCookieFrom(postLogin(r, user.Email, "pass", nil))).Code, "the route exists")
		for _, path := range []string{"/profile", "/notes", "/api/tags/options"} {
			w := apiGet(r, path, "Bearer "+secret)
			assert.Equal(t, http.StatusUnauthorized, w.Code, path)
		}
	})

	t.Run("an expired token gets 401", func(t *testing.T) {
		old, oldTok, err := auth.CreateToken(t.Context(), db, user.ID, "old", []auth.Scope{auth.ScopeNotesRead}, time.Hour)
		require.NoError(t, err)
		_, err = db.Exec(`UPDATE api_tokens SET created_at = NOW() - interval '2 hours', expires_at = NOW() - interval '1 second' WHERE id = $1`, oldTok.ID)
		require.NoError(t, err)
		w := apiGet(r, "/api/v1/me", "Bearer "+old)
		assert.Equal(t, http.StatusUnauthorized, w.Code)
		assert.Contains(t, w.Header().Get("WWW-Authenticate"), "invalid_token")
	})

	t.Run("a revoked token gets 401", func(t *testing.T) {
		require.NoError(t, auth.RevokeToken(t.Context(), db, user.ID, tok.ID))
		assert.Equal(t, http.StatusUnauthorized, apiGet(r, "/api/v1/me", "Bearer "+secret).Code)
	})
}

func TestAPIV1FailedAttemptsAreLimited(t *testing.T) {
	db, user := testutil.SetupTestDB(t)
	srv := NewServer(db)
	srv.tokenLimiter = newLoginLimiter(3, time.Minute)
	r := newTestRouter(t, srv)

	secret, _, err := auth.CreateToken(t.Context(), db, user.ID, "agent", []auth.Scope{auth.ScopeNotesRead}, time.Hour)
	require.NoError(t, err)

	// A request without a token is not a guess and does not count.
	for range 5 {
		assert.Equal(t, http.StatusUnauthorized, apiGet(r, "/api/v1/me", "").Code)
	}
	assert.Equal(t, http.StatusOK, apiGet(r, "/api/v1/me", "Bearer "+secret).Code)

	for range 3 {
		assert.Equal(t, http.StatusUnauthorized, apiGet(r, "/api/v1/me", "Bearer atria_wrong").Code)
	}
	assert.Equal(t, http.StatusTooManyRequests, apiGet(r, "/api/v1/me", "Bearer atria_wrong").Code, "more invalid tokens are slowed down")
	assert.Equal(t, http.StatusOK, apiGet(r, "/api/v1/me", "Bearer "+secret).Code, "a valid token from the same address still works")
	assert.Equal(t, http.StatusTooManyRequests, apiGet(r, "/api/v1/me", "Bearer atria_wrong").Code, "a valid request does not reset the limit")
}

// Behind a proxy, the limit applies to the client address from
// X-Forwarded-For, so one client's failures do not block another client.
func TestAPIV1LimiterUsesClientIPBehindProxy(t *testing.T) {
	db, _ := testutil.SetupTestDB(t)
	t.Setenv("TRUSTED_PROXIES", "10.0.0.1")
	srv := NewServer(db)
	srv.tokenLimiter = newLoginLimiter(2, time.Minute)
	r := newTestRouter(t, srv)

	from := func(client string) func(*http.Request) {
		return func(req *http.Request) {
			req.RemoteAddr = "10.0.0.1:4000"
			req.Header.Set("X-Forwarded-For", client)
		}
	}
	for range 2 {
		apiGet(r, "/api/v1/me", "Bearer atria_wrong", from("203.0.113.5"))
	}
	assert.Equal(t, http.StatusTooManyRequests, apiGet(r, "/api/v1/me", "Bearer atria_wrong", from("203.0.113.5")).Code)
	assert.Equal(t, http.StatusUnauthorized, apiGet(r, "/api/v1/me", "Bearer atria_wrong", from("198.51.100.7")).Code, "another client is not blocked")
}

func TestAPIV1RequireScope(t *testing.T) {
	db, user := testutil.SetupTestDB(t)

	saved := apiV1Routes
	t.Cleanup(func() { apiV1Routes = saved })
	apiV1Routes = append(append([]apiV1Route{}, saved...), apiV1Route{
		http.MethodGet, "/scope-test", auth.ScopeNotesRead,
		func(_ *Server, c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": true}) },
	})
	r := newTestRouter(t, NewServer(db))

	withNotes, _, err := auth.CreateToken(t.Context(), db, user.ID, "notes", []auth.Scope{auth.ScopeNotesWrite}, time.Hour)
	require.NoError(t, err)
	withArticles, _, err := auth.CreateToken(t.Context(), db, user.ID, "articles", []auth.Scope{auth.ScopeArticlesRead}, time.Hour)
	require.NoError(t, err)

	assert.Equal(t, http.StatusOK, apiGet(r, "/api/v1/scope-test", "Bearer "+withNotes).Code, "notes:write includes notes:read")

	w := apiGet(r, "/api/v1/scope-test", "Bearer "+withArticles)
	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.Contains(t, w.Body.String(), "insufficient_scope")
	assert.Contains(t, w.Header().Get("WWW-Authenticate"), `scope="notes:read"`)
}

// Every route of the /api/v1/ group must come from apiV1Routes, where it
// declares its scope. A route added to the group in another way fails here.
func TestAPIV1RoutesDeclareScope(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := NewServer(nil).SetupRouter()

	declared := map[string]bool{}
	for _, rt := range apiV1Routes {
		assert.True(t, rt.scope == scopeAnyToken || rt.scope.Valid(), "%s %s has an unknown scope %q", rt.method, rt.path, rt.scope)
		declared[rt.method+" /api/v1"+rt.path] = true
	}

	found := 0
	for _, route := range r.Routes() {
		if !strings.HasPrefix(route.Path, "/api/v1/") && route.Path != "/api/v1" {
			continue
		}
		found++
		assert.True(t, declared[route.Method+" "+route.Path], "%s %s is not in apiV1Routes and declares no scope", route.Method, route.Path)
	}
	assert.Equal(t, len(apiV1Routes), found)
}

func TestBearerToken(t *testing.T) {
	cases := map[string]string{
		"Bearer abc":   "abc",
		"bearer abc":   "abc",
		"  Bearer abc": "abc",
		"Bearer  abc ": "abc",
	}
	for header, want := range cases {
		got, ok := bearerToken(header)
		assert.True(t, ok, header)
		assert.Equal(t, want, got, header)
	}
	for _, header := range []string{"", "Bearer", "Bearer ", "Basic abc", "abc"} {
		_, ok := bearerToken(header)
		assert.False(t, ok, header)
	}
}
