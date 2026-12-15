package web_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"atria/internal/auth"
	"atria/internal/core"
	"atria/internal/testutil"
	"atria/internal/web"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type authResponse struct {
	Email     string          `json:"email"`
	Role      core.Role       `json:"role"`
	Source    core.AuthSource `json:"source"`
	AllScopes bool            `json:"all_scopes"`
}

// proxyClientIP is the RemoteAddr used in tests so it matches PROXY_ALLOWLIST.
const proxyClientIP = "10.0.0.1:1234"

// runAuthTest builds an HTTP request and runs it through the auth middleware.
func runAuthTest(t *testing.T, srv *web.Server, env, atriaUser, headerEmail, headerGroups string) *httptest.ResponseRecorder {
	t.Helper()

	// Isolate environment variables per test.
	t.Setenv("ATRIA_ENV", env)
	t.Setenv("ATRIA_USER", atriaUser)
	t.Setenv("PROXY_AUTH_HEADER", "Remote-Email")
	// Allowlist the IP used by test requests so proxy headers are trusted.
	t.Setenv("PROXY_ALLOWLIST", "10.0.0.1")

	gin.SetMode(gin.TestMode)
	r := gin.New()

	// Apply middleware under test.
	r.Use(srv.AuthMiddleware())

	// Test route returns the principal from context.
	r.GET("/test", func(c *gin.Context) {
		p := auth.FromContext(c)
		if p == nil || p.User == nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Principal missing in context"})
			return
		}
		c.JSON(http.StatusOK, gin.H{
			"email":      p.User.Email,
			"role":       p.User.Role,
			"source":     p.Source,
			"all_scopes": p.Scopes.IsAll(),
		})
	})

	req, err := http.NewRequest(http.MethodGet, "/test", nil)
	require.NoError(t, err)

	// Set RemoteAddr so c.ClientIP() returns an IP that matches the allowlist.
	req.RemoteAddr = proxyClientIP

	if headerEmail != "" {
		req.Header.Set("Remote-Email", headerEmail)
	}
	if headerGroups != "" {
		req.Header.Set("Remote-Groups", headerGroups)
	}

	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func decodeAuthResponse(t *testing.T, w *httptest.ResponseRecorder) authResponse {
	t.Helper()

	var resp authResponse
	err := json.Unmarshal(w.Body.Bytes(), &resp)
	require.NoError(t, err)
	return resp
}

func TestAuthMiddleware(t *testing.T) {
	// Connect to real test database prepared by test helpers.
	db, testUser := testutil.SetupTestDB(t)
	defer db.Close()

	srv := web.NewServer(db)

	t.Run("Production: Valid header allows access", func(t *testing.T) {
		w := runAuthTest(t, srv, "production", "hacker@atria.local", testUser.Email, "")
		require.Equal(t, http.StatusOK, w.Code)

		resp := decodeAuthResponse(t, w)
		assert.Equal(t, testUser.Email, resp.Email)
		assert.Equal(t, core.AuthSourceProxy, resp.Source)
		assert.True(t, resp.AllScopes, "a person behind the proxy has every scope")

		// The proxy has no login event in Atria; the request is the login.
		user, err := core.FindUser(t.Context(), db, testUser.Email)
		require.NoError(t, err)
		require.NotNil(t, user.LastLoginAt, "a user who signed in at the proxy has a last login")
		assert.WithinDuration(t, time.Now(), *user.LastLoginAt, time.Minute, "last login is the time of the request")
	})

	t.Run("Production: Missing header blocks access (ignores ATRIA_USER)", func(t *testing.T) {
		// Even if ATRIA_USER is valid, production middleware must ignore it.
		w := runAuthTest(t, srv, "production", testUser.Email, "", "")
		assert.Equal(t, http.StatusUnauthorized, w.Code)
	})

	t.Run("Production: Unknown user in header blocks access", func(t *testing.T) {
		w := runAuthTest(t, srv, "production", "", "unknown_person@atria.local", "")
		assert.Equal(t, http.StatusForbidden, w.Code)
	})

	t.Run("Development: Missing header falls back to ATRIA_USER", func(t *testing.T) {
		// In dev mode, ATRIA_USER fallback should allow access when header is absent.
		w := runAuthTest(t, srv, "development", testUser.Email, "", "")
		require.Equal(t, http.StatusOK, w.Code)

		resp := decodeAuthResponse(t, w)
		assert.Equal(t, testUser.Email, resp.Email)
		assert.Equal(t, core.AuthSourceLocal, resp.Source)
		assert.True(t, resp.AllScopes, "a local user has every scope")
	})

	t.Run("Development: Header takes precedence over ATRIA_USER", func(t *testing.T) {
		// A real proxy header should win even in development.
		w := runAuthTest(t, srv, "development", "hacker@atria.local", testUser.Email, "")
		require.Equal(t, http.StatusOK, w.Code)

		resp := decodeAuthResponse(t, w)
		assert.Equal(t, testUser.Email, resp.Email) // Must be testUser, not hacker.
	})

	t.Run("Role synchronization: Adds admin role based on groups", func(t *testing.T) {
		// Verify initial role.
		assert.Equal(t, core.RoleUser, testUser.Role)

		// Send admin group membership via proxy header.
		w := runAuthTest(t, srv, "production", "", testUser.Email, "editors,admins,family")
		require.Equal(t, http.StatusOK, w.Code)

		resp := decodeAuthResponse(t, w)
		assert.Equal(t, core.RoleAdmin, resp.Role)

		// Verify role was persisted to database.
		updatedUser, err := core.FindUser(t.Context(), db, testUser.Email)
		require.NoError(t, err)
		assert.Equal(t, core.RoleAdmin, updatedUser.Role)
	})
}

func TestLogoutRedirectDependsOnAuthSource(t *testing.T) {
	db, testUser := testutil.SetupTestDB(t)
	defer db.Close()

	t.Setenv("PROXY_AUTH_HEADER", "Remote-Email")
	t.Setenv("PROXY_ALLOWLIST", "10.0.0.1")
	t.Setenv("SSO_LOGOUT_URL", "https://sso.example.com/logout")

	router := web.NewServer(db).SetupRouter()

	logout := func(proxyEmail string) *httptest.ResponseRecorder {
		req, err := http.NewRequest(http.MethodGet, "/logout", nil)
		require.NoError(t, err)
		req.RemoteAddr = proxyClientIP
		if proxyEmail != "" {
			req.Header.Set("Remote-Email", proxyEmail)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}

	t.Run("proxy user goes to the SSO logout", func(t *testing.T) {
		t.Setenv("ATRIA_ENV", "production")
		w := logout(testUser.Email)
		require.Equal(t, http.StatusFound, w.Code)
		assert.Equal(t, "https://sso.example.com/logout", w.Header().Get("Location"))
	})

	t.Run("local user goes to the login page", func(t *testing.T) {
		t.Setenv("ATRIA_ENV", "development")
		t.Setenv("ATRIA_USER", testUser.Email)
		w := logout("")
		require.Equal(t, http.StatusFound, w.Code)
		assert.Equal(t, "/login", w.Header().Get("Location"))
	})
}
