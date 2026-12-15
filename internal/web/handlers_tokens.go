package web

import (
	"errors"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"atria/internal/auth"
	"atria/internal/core"

	"github.com/gin-gonic/gin"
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
		return false
	}
	return true
}

// handleTokenCreate makes a token and shows the profile page with the
// secret. The secret is in this response only: not in a redirect, a flash
// cookie or a log.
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
	if err != nil || days < 1 {
		days = int(auth.DefaultTokenTTL.Hours() / 24)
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

	data, err := s.profileData(c, user)
	if err != nil {
		s.respondError(c, http.StatusInternalServerError, "Failed to load the profile", err)
		return
	}
	data["NewTokenSecret"] = secret
	data["NewTokenName"] = tok.Name
	c.Header("Cache-Control", "no-store")
	s.render(c, "profile.html", data)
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
