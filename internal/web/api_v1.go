package web

import (
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"atria/internal/auth"
	"atria/internal/core"

	"github.com/gin-gonic/gin"
)

// The /api/v1/ group is the API for agents and scripts. It accepts only API
// tokens (Authorization: Bearer atria_...), never the session cookie or the
// proxy headers, so it needs no CSRF check. Design:
// docs/architecture/permissions.md, sections 6.3 and 7.3.

// scopeAnyToken marks a route that every valid token may call, whatever its
// scopes. A route declares it on purpose; it is not a missing scope.
const scopeAnyToken auth.Scope = "any-token"

// apiV1Route is one route of the /api/v1/ group with the scope it needs.
type apiV1Route struct {
	method  string
	path    string // relative to /api/v1
	scope   auth.Scope
	handler func(*Server, *gin.Context)
}

// apiV1Routes is the only place where /api/v1/ routes are registered.
// TestAPIV1RoutesDeclareScope fails for a route that is not in this list.
var apiV1Routes = []apiV1Route{
	{http.MethodGet, "/me", scopeAnyToken, (*Server).handleAPIMe},
}

// registerAPIV1 adds the /api/v1/ group to r. It must not be inside the auth
// group, whose middleware accepts cookies and proxy headers.
func (s *Server) registerAPIV1(r *gin.Engine) {
	v1 := r.Group("/api/v1")
	v1.Use(s.TokenAuthMiddleware())
	for _, rt := range apiV1Routes {
		h := rt.handler
		v1.Handle(rt.method, rt.path, requireScope(rt.scope), func(c *gin.Context) { h(s, c) })
	}
}

// bearerToken returns the token of an "Authorization: Bearer <token>"
// header. The scheme is case-insensitive.
func bearerToken(header string) (string, bool) {
	scheme, token, ok := strings.Cut(strings.TrimSpace(header), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	token = strings.TrimSpace(token)
	return token, token != ""
}

func abortUnauthorized(c *gin.Context, detail string) {
	challenge := `Bearer realm="atria"`
	if detail == "invalid_token" {
		challenge += `, error="invalid_token"`
	}
	c.Header("WWW-Authenticate", challenge)
	c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
}

// TokenAuthMiddleware authenticates a request of the /api/v1/ group by its
// API token and stores a token principal. It ignores the session cookie and
// the proxy headers.
func (s *Server) TokenAuthMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		secret, ok := bearerToken(c.GetHeader("Authorization"))
		if !ok {
			abortUnauthorized(c, "")
			return
		}

		// The token is checked before the limiter, so that a valid token
		// always works: failures from a shared address (an agent platform,
		// or the proxy when TRUSTED_PROXIES is wrong) must not lock out
		// everyone behind it. The limiter only slows down invalid tokens.
		ctx := c.Request.Context()
		limiterKey := c.ClientIP()
		tok, err := auth.Authenticate(ctx, s.db, secret)
		if errors.Is(err, auth.ErrTokenInvalid) {
			if !s.tokenLimiter.allowed(limiterKey) {
				c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{"error": "too many failed attempts"})
				return
			}
			s.tokenLimiter.fail(limiterKey)
			abortUnauthorized(c, "invalid_token")
			return
		}
		if err != nil {
			log.Printf("ERROR: token authentication: %v", err)
			c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "internal error"})
			return
		}

		user, err := core.FindUser(ctx, s.db, tok.UserID.String())
		var userErr *core.UserError
		if errors.As(err, &userErr) || (err == nil && user == nil) {
			// The user is gone; ON DELETE CASCADE removes the token soon.
			abortUnauthorized(c, "invalid_token")
			return
		}
		if err != nil {
			log.Printf("ERROR: token user lookup: %v", err)
			c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "internal error"})
			return
		}

		tokenID := tok.ID
		auth.SetPrincipal(c, &auth.Principal{
			User:    user,
			Source:  core.AuthSourceToken,
			TokenID: &tokenID,
			Scopes:  tok.ScopeSet(),
		})
		c.Set(apiTokenKey, tok)

		c.Next()

		// One line per token request. It never contains the token.
		log.Printf("api: token=%s method=%s route=%s status=%d", tok.ID, c.Request.Method, c.FullPath(), c.Writer.Status())
	}
}

// apiTokenKey is the Gin context key of the *auth.Token of the request.
const apiTokenKey = "apiToken"

// requireScope lets the request through only when its principal has scope.
func requireScope(scope auth.Scope) gin.HandlerFunc {
	return func(c *gin.Context) {
		p := auth.FromContext(c)
		if p == nil {
			abortUnauthorized(c, "")
			return
		}
		if scope != scopeAnyToken && !p.Can(scope) {
			c.Header("WWW-Authenticate", `Bearer realm="atria", error="insufficient_scope", scope="`+string(scope)+`"`)
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "insufficient_scope", "scope": scope})
			return
		}
		c.Next()
	}
}

type apiMeResponse struct {
	User  apiMeUser  `json:"user"`
	Token apiMeToken `json:"token"`
}

type apiMeUser struct {
	ID          string `json:"id"`
	Email       string `json:"email"`
	DisplayName string `json:"display_name"`
}

type apiMeToken struct {
	ID          string       `json:"id"`
	Name        string       `json:"name"`
	Scopes      []auth.Scope `json:"scopes"`
	ExpiresAt   time.Time    `json:"expires_at"`
	ExpiresSoon bool         `json:"expires_soon"`
}

// handleAPIMe returns the user and the token of the request. Scopes lists
// every scope the token permits, read scopes included by write scopes.
func (s *Server) handleAPIMe(c *gin.Context) {
	p := auth.FromContext(c)
	tok := c.MustGet(apiTokenKey).(*auth.Token)
	c.JSON(http.StatusOK, apiMeResponse{
		User: apiMeUser{
			ID:          p.User.ID.String(),
			Email:       p.User.Email,
			DisplayName: p.User.DisplayName,
		},
		Token: apiMeToken{
			ID:          tok.ID.String(),
			Name:        tok.Name,
			Scopes:      p.Scopes.List(),
			ExpiresAt:   tok.ExpiresAt,
			ExpiresSoon: tok.ExpiresSoon(time.Now()),
		},
	})
}
