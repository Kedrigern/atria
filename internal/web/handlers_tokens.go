package web

import (
	"errors"
	"log"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"atria/internal/auth"
	"atria/internal/core"

	"github.com/gin-gonic/gin"
	"github.com/gofrs/uuid/v5"
)

// tokenLifetimes are the choices of the token form, in days.
var tokenLifetimes = []int{30, 90, 180, 365}

// scopeKind is one row of the scope checkboxes: the read and the write scope
// of one kind of data. Write is empty for a kind with only a read scope.
type scopeKind struct {
	Title string
	Read  auth.Scope
	Write auth.Scope
}

var scopeKindTitles = map[string]string{
	"articles": "Articles", "notes": "Notes", "manuscripts": "Manuscripts",
	"ebooks": "E-books", "rss": "RSS", "tables": "Tables",
	"collections": "Collections", "tags": "Tags",
}

// scopeKinds groups the scope catalog by kind, in catalog order.
func scopeKinds() []scopeKind {
	var kinds []scopeKind
	index := map[string]int{}
	for _, s := range auth.AllScopes {
		kind, action, _ := strings.Cut(string(s), ":")
		i, ok := index[kind]
		if !ok {
			title := scopeKindTitles[kind]
			if title == "" {
				title = kind
			}
			kinds = append(kinds, scopeKind{Title: title})
			i = len(kinds) - 1
			index[kind] = i
		}
		if action == "write" {
			kinds[i].Write = s
		} else {
			kinds[i].Read = s
		}
	}
	return kinds
}

// tokenRow is a token as the profile page lists it.
type tokenRow struct {
	auth.Token
	StatusText  string
	ExpiresSoon bool
	Active      bool
	ScopeText   string
}

func tokenRows(tokens []auth.Token, now time.Time) []tokenRow {
	rows := make([]tokenRow, 0, len(tokens))
	for _, t := range tokens {
		names := make([]string, len(t.Scopes))
		for i, s := range t.Scopes {
			names[i] = string(s)
		}
		rows = append(rows, tokenRow{
			Token:       t,
			StatusText:  t.Status(now),
			ExpiresSoon: t.ExpiresSoon(now),
			Active:      t.Status(now) == "active",
			ScopeText:   strings.Join(names, ", "),
		})
	}
	return rows
}

// profileData returns the data of the profile page for user.
func (s *Server) profileData(c *gin.Context, user *core.User) (gin.H, error) {
	ctx := c.Request.Context()

	var noteCount, articleCount, tagCount int
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM notes WHERE owner_id = $1`, user.ID).Scan(&noteCount)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM articles WHERE owner_id = $1`, user.ID).Scan(&articleCount)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM tags WHERE owner_id = $1`, user.ID).Scan(&tagCount)

	tokens, err := auth.ListTokens(ctx, s.db, user.ID)
	if err != nil {
		return nil, err
	}

	return gin.H{
		"User":                 user,
		"SSOManagementURL":     os.Getenv("SSO_MANAGEMENT_URL"),
		"NoteCount":            noteCount,
		"ArticleCount":         articleCount,
		"TagCount":             tagCount,
		"AllAreas":             core.Areas,
		"SettingsTab":          "profile",
		"Tokens":               tokenRows(tokens, time.Now()),
		"ScopeKinds":           scopeKinds(),
		"TokenLifetimes":       tokenLifetimes,
		"DefaultTokenLifetime": int(auth.DefaultTokenTTL.Hours() / 24),
	}, nil
}

// requirePerson stops a request whose principal is not a person in the
// browser. Managing tokens stays with a person (permissions.md, 7.2).
func requirePerson(c *gin.Context) bool {
	p := auth.FromContext(c)
	if p == nil || p.Source == core.AuthSourceToken {
		c.String(http.StatusForbidden, "Forbidden")
		c.Abort()
		return false
	}
	return true
}

// handleTokenCreate makes a token and redirects to the profile page, which
// shows the secret once (Post/Redirect/Get, see tokenReveals). The secret is
// never in a URL, a cookie or a log.
func (s *Server) handleTokenCreate(c *gin.Context) {
	user := s.getUser(c)
	if user == nil || !requirePerson(c) {
		return
	}

	scopes, err := auth.ParseScopes(c.PostFormArray("scope"))
	if err != nil {
		s.setFlash(c, "error", "Choose at least one permission for the token.")
		c.Redirect(http.StatusFound, "/profile#api-tokens")
		return
	}
	days, err := strconv.Atoi(c.PostForm("days"))
	if err != nil || !slices.Contains(tokenLifetimes, days) {
		s.setFlash(c, "error", "Choose how long the token is valid.")
		c.Redirect(http.StatusFound, "/profile#api-tokens")
		return
	}

	secret, tok, err := auth.CreateToken(c.Request.Context(), s.db, user.ID, c.PostForm("name"), scopes, time.Duration(days)*24*time.Hour)
	var inputErr *auth.InputError
	if errors.As(err, &inputErr) {
		s.setFlash(c, "error", "The token was not created: "+inputErr.Error()+".")
		c.Redirect(http.StatusFound, "/profile#api-tokens")
		return
	}
	if err != nil {
		s.respondError(c, http.StatusInternalServerError, "Failed to create the token", err)
		return
	}

	key, err := s.tokenReveals.put(user.ID, tok.Name, secret)
	if err != nil {
		s.respondError(c, http.StatusInternalServerError, "Failed to show the token", err)
		return
	}
	c.Redirect(http.StatusSeeOther, "/profile?new_token="+key+"#api-tokens")
}

// handleTokenRevoke revokes one token of the user.
func (s *Server) handleTokenRevoke(c *gin.Context) {
	user := s.getUser(c)
	if user == nil || !requirePerson(c) {
		return
	}

	err := auth.ErrTokenNotFound
	if id, parseErr := core.ParseUUID(c.Param("id")); parseErr == nil {
		err = auth.RevokeToken(c.Request.Context(), s.db, user.ID, id)
	}
	switch {
	case errors.Is(err, auth.ErrTokenNotFound):
		s.setFlash(c, "error", "The token was not found.")
	case err != nil:
		s.respondError(c, http.StatusInternalServerError, "Failed to revoke the token", err)
		return
	default:
		s.setFlash(c, "success", "The token is revoked. Programs that use it get no access.")
	}
	c.Redirect(http.StatusFound, "/profile#api-tokens")
}

// adminTokenRow is a token with its user as the admin page lists it.
type adminTokenRow struct {
	tokenRow
	UserEmail string
	UserName  string
}

// requireAdminPerson lets through an admin who is a person in the browser.
// Others get a flash and go to the settings.
func (s *Server) requireAdminPerson(c *gin.Context) *core.User {
	user := s.getUser(c)
	if user == nil {
		return nil
	}
	if user.Role != core.RoleAdmin || !requirePerson(c) {
		if !c.IsAborted() {
			s.setFlash(c, "error", "Access denied.")
			c.Redirect(http.StatusSeeOther, "/settings/rss")
		}
		return nil
	}
	return user
}

// handleAdminTokenList shows the tokens of all users to the admin: name,
// prefix, scopes, expiry and last use. Never the secret, and no access to
// the users' entities (permissions.md, section 12).
func (s *Server) handleAdminTokenList(c *gin.Context) {
	admin := s.requireAdminPerson(c)
	if admin == nil {
		return
	}

	tokens, err := auth.ListAllTokens(c.Request.Context(), s.db)
	if err != nil {
		s.respondError(c, http.StatusInternalServerError, "Failed to list tokens", err)
		return
	}

	now := time.Now()
	rows := make([]adminTokenRow, 0, len(tokens))
	active := 0
	for _, t := range tokens {
		row := tokenRows([]auth.Token{t.Token}, now)[0]
		if row.Active {
			active++
		}
		rows = append(rows, adminTokenRow{tokenRow: row, UserEmail: t.UserEmail, UserName: t.UserName})
	}

	s.render(c, "settings_tokens.html", gin.H{
		"Tokens":       rows,
		"ActiveTokens": active,
		"SettingsTab":  "tokens",
	})
}

// handleAdminTokenRevoke lets the admin revoke a token of any user, for
// example a leaked one.
func (s *Server) handleAdminTokenRevoke(c *gin.Context) {
	admin := s.requireAdminPerson(c)
	if admin == nil {
		return
	}

	err := auth.ErrTokenNotFound
	var ownerID, tokenID uuid.UUID
	if id, parseErr := core.ParseUUID(c.Param("id")); parseErr == nil {
		tokenID = id
		ownerID, err = auth.RevokeAnyToken(c.Request.Context(), s.db, id)
	}
	switch {
	case errors.Is(err, auth.ErrTokenNotFound):
		s.setFlash(c, "error", "The token was not found.")
	case err != nil:
		s.respondError(c, http.StatusInternalServerError, "Failed to revoke the token", err)
		return
	default:
		log.Printf("admin: %s revoked API token %s of user %s", admin.Email, tokenID, ownerID)
		s.setFlash(c, "success", "The token is revoked.")
	}
	c.Redirect(http.StatusSeeOther, "/settings/tokens")
}
