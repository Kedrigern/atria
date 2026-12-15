package web

import (
	"atria/internal/articles"
	"atria/internal/auth"
	"atria/internal/core"
	"atria/internal/games"
	"atria/internal/manuscripts"
	"atria/internal/notes"
	"atria/internal/rss"
	"atria/internal/search"
	"atria/internal/users"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"html"
	"html/template"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"
)

//go:embed templates/*
var TemplatesFS embed.FS

//go:embed static/*
var StaticFS embed.FS

type Server struct {
	db           *sql.DB
	loginLimiter *loginLimiter
	tokenLimiter *loginLimiter
	tokenReveals *tokenReveals
	templates    templateCache
}

// templateCache keeps parsed template sets. Templates are embedded in the
// binary, so parsing them once per process is enough; parsed templates are
// safe for concurrent execution.
type templateCache struct {
	mu   sync.Mutex
	sets map[string]*template.Template
}

// get returns the cached set for key, parsing it on first use. Parse errors
// are not cached.
func (tc *templateCache) get(key string, parse func() (*template.Template, error)) (*template.Template, error) {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	if t, ok := tc.sets[key]; ok {
		return t, nil
	}
	t, err := parse()
	if err != nil {
		return nil, err
	}
	if tc.sets == nil {
		tc.sets = map[string]*template.Template{}
	}
	tc.sets[key] = t
	return t, nil
}

var htmlTagRe = regexp.MustCompile(`<[^>]*>`)

type FlashMessage struct {
	Type     string
	Message  string
	LinkURL  string
	LinkText string
}

func isSecureContext() bool {
	return os.Getenv("ATRIA_ENV") != "development"
}

func debugLog(format string, args ...any) {
	if os.Getenv("DEBUG") == "true" {
		log.Printf("[DEBUG] "+format, args...)
	}
}

func NewServer(db *sql.DB) *Server {
	return &Server{
		db:           db,
		loginLimiter: newLoginLimiter(10, 15*time.Minute),
		// Failed API token attempts per client IP.
		tokenLimiter: newLoginLimiter(20, 15*time.Minute),
		tokenReveals: newTokenReveals(),
	}
}

// isProxyAllowed checks whether the direct TCP connection (RemoteAddr) is in the PROXY_ALLOWLIST.
// We intentionally use RemoteAddr instead of c.ClientIP() because ClientIP() unwraps
// X-Forwarded-For — giving us the end-user's IP, not the proxy's IP.
func isProxyAllowed(c *gin.Context) bool {
	allowlistRaw := os.Getenv("PROXY_ALLOWLIST")
	if allowlistRaw == "" {
		debugLog("isProxyAllowed: PROXY_ALLOWLIST not set, rejecting proxy auth")
		return false
	}
	// Strip the port from host:port
	remoteIP, _, err := net.SplitHostPort(c.Request.RemoteAddr)
	if err != nil {
		remoteIP = c.Request.RemoteAddr
	}
	debugLog("isProxyAllowed: remoteIP=%q allowlist=%q", remoteIP, allowlistRaw)
	for _, allowed := range strings.Split(allowlistRaw, ",") {
		if strings.TrimSpace(allowed) == remoteIP {
			return true
		}
	}
	debugLog("isProxyAllowed: remoteIP %q not in allowlist, rejecting proxy auth", remoteIP)
	return false
}

// hasExactGroup checks whether groupHeader (a comma-separated list of group names)
// contains the given group as an exact match.
func hasExactGroup(groupHeader, group string) bool {
	for _, g := range strings.Split(groupHeader, ",") {
		if strings.TrimSpace(g) == group {
			return true
		}
	}
	return false
}

func (s *Server) AuthMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		// Proxy headers are trusted only from allowlisted IPs; see resolveRequestUser.
		user, authSource, identity := s.resolveRequestUser(c)

		if identity == "" {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
			return
		}

		if user == nil {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "Forbidden: User not registered in Atria"})
			return
		}

		if authSource == core.AuthSourceProxy {
			groups := c.GetHeader("Remote-Groups")
			newRole := core.RoleUser
			if hasExactGroup(groups, "admins") {
				newRole = core.RoleAdmin
			}

			if user.Role != newRole {
				if err := users.UpdateUserRole(c.Request.Context(), s.db, user.Email, newRole); err != nil {
					log.Printf("ERROR: failed to update role for user %s: %v", user.Email, err)
				}
				user.Role = newRole
			}

			// A session login records last_login_at itself; with the proxy,
			// Atria never sees the login, so it records the request.
			if err := users.TouchLastLogin(c.Request.Context(), s.db, user.ID, user.LastLoginAt); err != nil {
				log.Printf("ERROR: failed to record last login of %s: %v", user.Email, err)
			}
		}

		auth.SetPrincipal(c, auth.NewPersonPrincipal(user, authSource))
		c.Next()
	}
}

// getUser returns the user of the request's principal, or nil when the
// request is not authenticated.
func (s *Server) getUser(c *gin.Context) *core.User {
	if p := auth.FromContext(c); p != nil {
		return p.User
	}
	return nil
}

func (s *Server) SetupRouter() *gin.Engine {
	gin.SetMode(ginMode())
	r := gin.Default()
	r.Use(SecurityHeadersMiddleware())
	r.Use(BodyLimitMiddleware(maxUploadBytes()))

	// On error gin keeps trusting every proxy, which would let any client
	// spoof its IP via X-Forwarded-For; fall back to trusting none.
	// ValidateSecurityConfig rejects an invalid TRUSTED_PROXIES at startup.
	if err := r.SetTrustedProxies(trustedProxies()); err != nil {
		log.Printf("ERROR: invalid TRUSTED_PROXIES, trusting no proxies: %v", err)
		_ = r.SetTrustedProxies(nil)
	}

	subFS, err := fs.Sub(StaticFS, "static")
	if err != nil {
		panic(err)
	}
	r.StaticFS("/static", http.FS(subFS))
	r.GET("/manifest.webmanifest", s.handleWebAppManifest)
	r.GET("/sw.js", s.handleServiceWorker)
	r.GET("/healthz", s.handleHealth)

	r.GET("/data/attachments/:year/:month/:filename", s.handleProtectedAttachment)
	r.GET("/public/articles/:id", s.handlePublicArticle)
	r.GET("/public/notes/:id", s.handlePublicNote)

	// API for agents and scripts: tokens only, outside the auth group.
	s.registerAPIV1(r)

	auth := r.Group("/")
	auth.Use(s.AuthMiddleware())
	auth.Use(s.CSRFMiddleware())

	// ==========================================
	// 1. BASIC PAGES
	// ==========================================
	auth.GET("/", s.handleHome)
	auth.GET("/tables", s.handleTableList)
	auth.GET("/tables/:id", s.handleTableDetail)
	auth.GET("/tables/:id/export.csv", s.handleTableExportCSV)
	auth.GET("/settings", func(c *gin.Context) { c.Redirect(http.StatusSeeOther, "/settings/rss") })
	auth.GET("/settings/users", s.handleUserList)
	auth.GET("/settings/tokens", s.handleAdminTokenList)
	auth.GET("/settings/rss", s.handleRSSFeedList)
	auth.GET("/settings/attachments", s.handleAttachments)
	auth.GET("/settings/storage", s.handleStorage)
	auth.GET("/profile", s.handleProfile)
	auth.GET("/search", s.handleSearch)

	// Login / logout are outside the auth+CSRF group:
	// - /login has no authenticated user yet, so CSRF middleware cannot derive a token
	r.GET("/login", s.handleLoginGet)
	r.POST("/login", s.handleLoginPost)
	// Logout stays in the auth group so AuthMiddleware populates the user context
	// (needed for the Authelia SSO logout redirect).
	auth.GET("/logout", s.handleLogout)

	// RSS
	rss := auth.Group("/rss")
	{
		rss.GET("", s.handleRSSItemList)
		rss.GET("/feeds", s.handleRSSFeedList)
		rss.GET("/:id", s.handleRSSFeedDetail)
	}

	// Read (Articles)
	read := auth.Group("/read")
	{
		read.GET("", s.handleArticleList)
		read.GET("/:id", s.handleArticleDetail)
		read.GET("/:id/export/md", s.handleArticleExportMD)
		read.GET("/:id/export/epub", s.handleArticleExportEPUB)
	}

	// Notes
	notes := auth.Group("/notes")
	{
		notes.GET("", s.handleNoteList)
		notes.GET("/new", s.handleNoteAdd)
		notes.GET("/:id", s.handleNoteDetail)
		notes.GET("/:id/export/md", s.handleNoteExportMD)
		notes.GET("/:id/export/epub", s.handleNoteExportEPUB)
	}

	// Games
	games := auth.Group("/games")
	{
		games.GET("", s.handleGameList)
		games.GET("/cryptograms/:id", s.handleCryptogramPlay)
		games.GET("/campaigns/:id", s.handleCampaign)
		games.GET("/books/:slug", s.handleBook)
	}

	// E-books
	ebooks := auth.Group("/ebooks")
	{
		ebooks.GET("", s.handleEbookList)
		ebooks.GET("/new", s.handleEbookNew)
		ebooks.GET("/import", s.handleEbookImportForm)
		ebooks.GET("/:id", s.handleEbookDetail)
		ebooks.GET("/:id/edit", s.handleEbookEdit)
		ebooks.GET("/:id/download", s.handleEbookDownload)
	}

	// Collections
	auth.GET("/collections", s.handleCollectionList)
	auth.GET("/collections/:id", s.handleCollectionDetail)

	// Manuscripts
	manuscriptPages := auth.Group("/manuscripts")
	{
		manuscriptPages.GET("", s.handleManuscriptList)
		manuscriptPages.GET("/:id", s.handleManuscriptDetail)
		manuscriptPages.GET("/:id/edit", s.handleManuscriptEdit)
		manuscriptPages.GET("/:id/download", s.handleManuscriptDownload)
		manuscriptPages.GET("/:id/export/:format", s.handleManuscriptExport)
	}

	// Tag details are content navigation, not settings.
	auth.GET("/tags/:name", s.handleTagDetail)

	// Tag management settings.
	tags := auth.Group("/settings/tags")
	{
		tags.GET("", s.handleTagList)
		tags.GET("/:name", func(c *gin.Context) {
			c.Redirect(http.StatusPermanentRedirect, "/tags/"+c.Param("name"))
		})
	}

	// ==========================================
	// 2. API ENDPOINTS (HTMX & Form submits)
	// ==========================================
	api := auth.Group("/api")
	{
		// Cross-Entity
		entity := api.Group("/entity/:id")
		{
			entity.PUT("/visibility", s.handleUpdateVisibility)
			entity.POST("/tags", s.handleTagAttach)
			entity.POST("/attachments", s.handleEntityAttachmentUpload)
			entity.POST("/links", s.handleEntityLinkAdd)
			entity.POST("/rename", s.handleEntityRename)
		}

		// API: RSS
		apiRSS := api.Group("/rss")
		{
			apiRSS.POST("/add", s.handleRSSFeedAdd)
			apiRSS.POST("/fetch", s.handleRSSFetchAll)
			apiRSS.POST("/:id/fetch", s.handleRSSFeedFetch)
			apiRSS.POST("/:id/update", s.handleRSSFeedUpdate)
			apiRSS.POST("/:id/delete", s.handleRSSFeedDelete)
			apiRSS.POST("/:id/archive", s.handleRSSItemArchive)
			apiRSS.POST("/:id/archive-all", s.handleRSSFeedArchiveAll)
			apiRSS.POST("/archive-batch", s.handleRSSItemArchiveBatch)
		}

		// API: Articles
		apiArticles := api.Group("/articles")
		{
			apiArticles.POST("/add", s.handleArticleAdd)
			apiArticles.POST("/:id/archive", s.handleArticleArchive)
			apiArticles.POST("/:id/delete", s.handleArticleDelete)
			apiArticles.POST("/:id/refetch", s.handleArticleRefetch)
			apiArticles.POST("/:id/note", s.handleArticleNoteUpdate)
		}

		// API: Games
		apiGames := api.Group("/games/cryptograms/:id")
		{
			apiGames.POST("/guesses", s.handleCryptogramGuess)
			apiGames.POST("/hint", s.handleCryptogramHint)
			apiGames.POST("/reset", s.handleCryptogramReset)
		}

		// API: Tables (JSON for static/tables.js; forms for create/import/delete)
		apiTables := api.Group("/tables")
		{
			apiTables.POST("/create", s.handleTableCreate)
			apiTables.POST("/import", s.handleTableImport)
			apiTables.GET("/:id", s.handleTableData)
			apiTables.POST("/:id/delete", s.handleTableDelete)
			apiTables.POST("/:id/move", s.handleTableMove)
			apiTables.POST("/:id/rows", s.handleTableRowCreate)
			apiTables.PATCH("/:id/rows/:row", s.handleTableRowUpdate)
			apiTables.DELETE("/:id/rows/:row", s.handleTableRowDelete)
			apiTables.PUT("/:id/columns", s.handleTableColumnsUpdate)
		}

		// API: E-books
		apiEbooks := api.Group("/ebooks")
		{
			apiEbooks.POST("/create", s.handleEbookCreate)
			apiEbooks.POST("/import", s.handleEbookImport)
			apiEbooks.POST("/:id/update", s.handleEbookUpdate)
			apiEbooks.POST("/:id/cover", s.handleEbookReplace("cover"))
			apiEbooks.POST("/:id/file", s.handleEbookReplace("epub"))
			apiEbooks.POST("/:id/delete", s.handleEbookDelete)
		}

		// API: Collections
		apiCollections := api.Group("/collections")
		{
			apiCollections.POST("/create", s.handleCollectionCreate)
			apiCollections.POST("/add-item", s.handleCollectionAddItem)
			apiCollections.POST("/:id/update", s.handleCollectionUpdate)
			apiCollections.POST("/:id/delete", s.handleCollectionDelete)
			apiCollections.POST("/:id/items/:item/remove", s.handleCollectionRemoveItem)
			apiCollections.POST("/:id/items/:item/move", s.handleCollectionMoveItem)
		}

		// API: Manuscripts
		apiManuscripts := api.Group("/manuscripts")
		{
			apiManuscripts.POST("/import", s.handleManuscriptImport)
			apiManuscripts.POST("/:id/update", s.handleManuscriptUpdate)
			apiManuscripts.POST("/:id/delete", s.handleManuscriptDelete)
			apiManuscripts.POST("/:id/publish", s.handleManuscriptPublish)
		}

		// API: Notes
		apiNotes := api.Group("/notes")
		{
			apiNotes.POST("/create", s.handleNoteCreate)
			apiNotes.POST("/:id/update", s.handleNoteUpdate)
			apiNotes.POST("/:id/delete", s.handleNoteDelete)
		}

		// API: Tags
		apiTags := api.Group("/tags")
		{
			apiTags.POST("/create", s.handleTagCreate)
			apiTags.POST("/attach", s.handleTagAttachUniversal)
			apiTags.POST("/merge", s.handleTagMerge)
			apiTags.GET("/options", s.handleTagOptions)
		}

		// API: Attachments
		apiAttachments := api.Group("/attachments")
		{
			apiAttachments.POST("/:id/rename", s.handleAttachmentRename)
			apiAttachments.POST("/:id/delete", s.handleAttachmentDelete)
		}

		// API: Users
		apiUsers := api.Group("/users")
		{
			apiUsers.POST("/create", s.handleUserCreate)
			apiUsers.POST("/role", s.handleUserRoleUpdate)
			apiUsers.POST("/delete", s.handleUserDelete)
		}
		api.POST("/settings/tokens/:id/revoke", s.handleAdminTokenRevoke)

		// API: Profile
		api.POST("/profile/preferences", s.handleProfilePreferencesUpdate)
		api.POST("/profile/font-size", s.handleFontSizeAdjust)
		api.POST("/profile/tokens", s.handleTokenCreate)
		api.POST("/profile/tokens/:id/revoke", s.handleTokenRevoke)
	}

	return r
}

func (s *Server) getTemplateFuncs() template.FuncMap {
	return template.FuncMap{
		"formatDate": func(t time.Time) string {
			return t.Format("02.01.2006 15:04")
		},
		"formatDateOnly": func(t time.Time) string {
			return t.Format("02.01.2006")
		},
		"formatDatePtr": func(t *time.Time) string {
			if t == nil {
				return "Never"
			}
			return t.Format("02.01.2006 15:04")
		},
		"stripHTML": func(s string) string {
			stripped := htmlTagRe.ReplaceAllString(s, "")

			return html.UnescapeString(stripped)
		},
		"truncate": func(s string, l int) string {
			runes := []rune(s)
			if len(runes) > l {
				return string(runes[:l]) + "..."
			}
			return s
		},
		// sanitizeHTML renders untrusted third-party HTML (e.g. RSS content)
		// through the allowlist sanitizer. There is deliberately no raw
		// "safeHTML" helper: trusted HTML must be produced in Go code.
		"sanitizeHTML": func(s string) template.HTML {
			return template.HTML(core.SanitizeHTML(s))
		},
		"searchHeadline": search.HeadlineHTML,

		"normoPages": func(charCount int) string {
			// 1 normopage = 1800 characters (Czech standard ČSN).
			if charCount <= 0 {
				return ""
			}
			pages := float64(charCount) / 1800.0
			if pages < 0.1 {
				return ""
			}
			// Decimal comma, as everywhere a number is shown to a person.
			if pages < 1.0 {
				return strings.Replace(fmt.Sprintf("%.1f pages", pages), ".", ",", 1)
			}
			if pages < 1.5 {
				return "1 page"
			}
			return fmt.Sprintf("%.0f pages", pages)
		},
		// initial returns the first letter, uppercased, for the avatar.
		// Slicing the string would cut a multi-byte letter such as "Š".
		"initial": func(s string) string {
			for _, r := range s {
				return strings.ToUpper(string(r))
			}
			return ""
		},
		"topicLabel": games.TopicLabel,
		"divide": func(a, b int) int {
			if b == 0 {
				return 0
			}
			return a / b
		},
		"formatBytes": core.FormatBytes,
		"isImage": func(mimeType string) bool {
			return strings.HasPrefix(mimeType, "image/")
		},
	}
}

func (s *Server) renderSnippet(c *gin.Context, snippetName string, data any) {
	c.Header("Content-Type", "text/html; charset=utf-8")

	t, err := s.templates.get("partials", func() (*template.Template, error) {
		return template.New("").Funcs(s.getTemplateFuncs()).ParseFS(TemplatesFS, "templates/partials.html")
	})
	if err != nil {
		s.respondError(c, http.StatusInternalServerError, "Failed to render page", err)
		return
	}

	if err := t.ExecuteTemplate(c.Writer, snippetName, data); err != nil {
		s.respondError(c, http.StatusInternalServerError, "Failed to render page", err)
	}
}

// render wrap parsing HTMX and adding useful functions (eg formatDate)
func (s *Server) render(c *gin.Context, tmplName string, data gin.H) {
	var t *template.Template
	var err error

	if data == nil {
		data = gin.H{}
	}

	user := s.getUser(c)
	if user == nil && tmplName != "login.html" && tmplName != "public_detail.html" {
		return
	}

	if user != nil {
		data["User"] = user
		data["Theme"] = user.Preferences.Theme
		data["Hidden"] = user.Preferences.HiddenSectionSet()
		areas := core.VisibleAreas(user.Preferences.HiddenSectionSet())
		data["Areas"] = areas
		// The list page of a section shows the tabs of its area.
		if area, ok := core.AreaOf(areas, c.Request.URL.Path); ok && len(area.Sections) > 1 {
			data["AreaTabs"] = area.Sections
			data["CurrentPath"] = c.Request.URL.Path
		}

		fontSize := user.Preferences.FontSize
		if fontSize == 0 {
			fontSize = 100
		}
		data["FontSize"] = fontSize
		// ContentFontScale is a multiplier (e.g. "1.30") applied via CSS calc()
		// only to the article/note title and body, so the rest of the UI
		// (toolbar, sidebar, nav) keeps its fixed sizing.
		data["ContentFontScale"] = strconv.FormatFloat(float64(fontSize)/100, 'f', 2, 64)

		cryptogramFontSize := user.Preferences.CryptogramFontSize
		if cryptogramFontSize == 0 {
			cryptogramFontSize = 100
		}
		data["CryptogramFontScale"] = strconv.FormatFloat(float64(cryptogramFontSize)/100, 'f', 2, 64)

		// Warn about API tokens that expire soon (permissions.md, 6.1), on
		// the pages that show the notice: full pages and #main-content swaps.
		if c.GetHeader("HX-Request") != "true" || c.GetHeader("HX-Target") == "main-content" {
			if n, err := auth.CountExpiringTokens(c.Request.Context(), s.db, user.ID); err == nil {
				data["ExpiringTokens"] = n
			}
		}
	}

	data["Flash"] = s.getFlash(c)
	data["CSRFToken"] = s.GetCSRFToken(c)
	data["UIBuild"] = uiBuild()

	if c.GetHeader("HX-Request") == "true" {
		if staleHTMXPage(c) {
			return
		}
		t, err = s.templates.get("hx:"+tmplName, func() (*template.Template, error) {
			return template.New(tmplName).Funcs(s.getTemplateFuncs()).
				ParseFS(TemplatesFS, "templates/partials.html", "templates/pages/"+tmplName)
		})
		if err == nil && c.GetHeader("HX-Target") == "main-content" {
			// A page swapped into #main-content carries the notices that the
			// full page shows above its content.
			err = t.ExecuteTemplate(c.Writer, "page_notices", data)
		}
		if err == nil {
			err = t.ExecuteTemplate(c.Writer, "content", data)
		}
	} else {
		t, err = s.templates.get("page:"+tmplName, func() (*template.Template, error) {
			return template.New("base.html").Funcs(s.getTemplateFuncs()).
				ParseFS(TemplatesFS, "templates/base.html", "templates/partials.html", "templates/pages/"+tmplName)
		})
		if err == nil {
			err = t.ExecuteTemplate(c.Writer, "base.html", data)
		}
	}

	if err != nil {
		s.respondError(c, http.StatusInternalServerError, "Failed to render page", err)
	}
}

func (s *Server) setFlash(c *gin.Context, flashType, message string) {
	s.setFlashLink(c, flashType, message, "", "")
}

// setFlashLink stores a flash message along with an optional link (e.g. to
// point the user at an existing entity that caused a conflict).
func (s *Server) setFlashLink(c *gin.Context, flashType, message, linkURL, linkText string) {
	value := flashType + "|" + url.QueryEscape(message) + "|" + url.QueryEscape(linkURL) + "|" + url.QueryEscape(linkText)
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     "atria_flash",
		Value:    value,
		Path:     "/",
		HttpOnly: true,
		MaxAge:   10,
	})
}

func (s *Server) getFlash(c *gin.Context) *FlashMessage {
	cookie, err := c.Request.Cookie("atria_flash")
	if err != nil || cookie.Value == "" {
		return nil
	}

	http.SetCookie(c.Writer, &http.Cookie{
		Name:     "atria_flash",
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		MaxAge:   -1,
	})

	parts := strings.SplitN(cookie.Value, "|", 4)
	if len(parts) < 2 {
		return nil
	}

	message, err := url.QueryUnescape(parts[1])
	if err != nil {
		message = parts[1]
	}

	flash := &FlashMessage{
		Type:    parts[0],
		Message: message,
	}

	if len(parts) == 4 {
		if linkURL, err := url.QueryUnescape(parts[2]); err == nil {
			flash.LinkURL = linkURL
		}
		if linkText, err := url.QueryUnescape(parts[3]); err == nil {
			flash.LinkText = linkText
		}
	}

	return flash
}

// renderError responds with a plain-text message. Callers with an underlying
// error should use respondError, which logs it and keeps details private.
func (s *Server) renderError(c *gin.Context, status int, message string) {
	c.String(status, message)
}

func (s *Server) handleHome(c *gin.Context) {
	user := s.getUser(c)
	if user == nil {
		return
	}

	ctx := c.Request.Context()

	unreadCount, err := rss.CountItemsToRead(ctx, s.db, user.ID)
	if err != nil {
		s.respondError(c, http.StatusInternalServerError, "Failed to load RSS items", err)
		return
	}

	inboxCount, err := articles.CountArticles(ctx, s.db, user.ID)
	if err != nil {
		s.respondError(c, http.StatusInternalServerError, "Failed to load articles", err)
		return
	}

	notesList, err := notes.ListNotes(ctx, s.db, user.ID)
	if err != nil {
		s.respondError(c, http.StatusInternalServerError, "Failed to load notes", err)
		return
	}

	if len(notesList) > 5 {
		notesList = notesList[:5]
	}

	manuscriptCount, err := manuscripts.Count(ctx, s.db, user.ID)
	if err != nil {
		s.respondError(c, http.StatusInternalServerError, "Failed to load manuscripts", err)
		return
	}

	s.render(c, "home.html", gin.H{
		"UnreadCount":     unreadCount,
		"InboxCount":      inboxCount,
		"RecentNotes":     notesList,
		"ManuscriptCount": manuscriptCount,
	})
}

func (s *Server) handleProfile(c *gin.Context) {
	user := s.getUser(c)
	if user == nil {
		return
	}

	data, err := s.profileData(c, user)
	if err != nil {
		s.respondError(c, http.StatusInternalServerError, "Failed to load the profile", err)
		return
	}
	// After the token form, the redirect brings the key of the new token.
	if key := c.Query("new_token"); key != "" {
		c.Header("Cache-Control", "no-store")
		if name, secret, ok := s.tokenReveals.take(key, user.ID); ok {
			data["NewTokenSecret"] = secret
			data["NewTokenName"] = name
		} else {
			data["NewTokenGone"] = true
		}
	}
	s.render(c, "profile.html", data)
}

func (s *Server) handleProfilePreferencesUpdate(c *gin.Context) {
	user := s.getUser(c)
	if user == nil {
		c.String(http.StatusUnauthorized, "Unauthorized")
		return
	}

	prefs := user.Preferences

	newTheme := c.PostForm("theme")
	if newTheme == "light" || newTheme == "dark" || newTheme == "system" {
		prefs.Theme = newTheme
	}

	if sizeStr := c.PostForm("pagination_size"); sizeStr != "" {
		if size, err := strconv.Atoi(sizeStr); err == nil && size >= 10 && size <= 100 {
			prefs.PaginationSize = size
		}
	}

	if fontSizeStr := c.PostForm("font_size"); fontSizeStr != "" {
		if fontSize, err := strconv.Atoi(fontSizeStr); err == nil && fontSize >= 80 && fontSize <= 160 {
			prefs.FontSize = fontSize
		}
	}

	prefs.RSSInlineDetails = c.PostForm("rss_inline_details") == "on"

	// The form has one checkbox per section; an unchecked section is hidden.
	shown := map[string]bool{}
	for _, key := range c.PostFormArray("section") {
		shown[key] = true
	}
	prefs.HiddenSections = nil
	for _, section := range core.Sections {
		if !shown[section.Key] {
			prefs.HiddenSections = append(prefs.HiddenSections, section.Key)
		}
	}

	err := users.UpdatePreferences(c.Request.Context(), s.db, user.ID, prefs)
	if err != nil {
		s.setFlash(c, "error", "Could not save the preferences.")
	} else {
		s.setFlash(c, "success", "Preferences saved.")
	}

	c.Redirect(http.StatusFound, "/profile")
}

// handleFontSizeAdjust nudges the user's font-size preference up or down by
// one step (10%), clamped to the 80-160 range, and redirects back to the
// page the request came from. Intended for the quick +/- toolbar buttons.
// With target=cryptogram it changes the size of the cryptogram board instead
// of the size of articles and notes.
func (s *Server) handleFontSizeAdjust(c *gin.Context) {
	user := s.getUser(c)
	if user == nil {
		c.String(http.StatusUnauthorized, "Unauthorized")
		return
	}

	prefs := user.Preferences

	target := &prefs.FontSize
	if c.PostForm("target") == "cryptogram" {
		target = &prefs.CryptogramFontSize
	}

	fontSize := *target
	if fontSize == 0 {
		fontSize = 100
	}

	delta, _ := strconv.Atoi(c.PostForm("delta"))
	fontSize += delta * 10
	if fontSize < 80 {
		fontSize = 80
	}
	if fontSize > 160 {
		fontSize = 160
	}
	*target = fontSize

	if err := users.UpdatePreferences(c.Request.Context(), s.db, user.ID, prefs); err != nil {
		s.setFlash(c, "error", "Could not save the text size.")
	}

	c.Redirect(http.StatusFound, localRedirectTarget(c, "/"))
}

func (s *Server) handleLoginGet(c *gin.Context) {
	if user := s.getUser(c); user != nil {
		c.Redirect(http.StatusFound, "/")
		return
	}
	s.render(c, "login.html", nil)
}

func (s *Server) handleLoginPost(c *gin.Context) {
	if isCrossSiteRequest(c) {
		c.String(http.StatusForbidden, "Cross-site login is not allowed")
		return
	}

	limiterKey := c.ClientIP()
	if !s.loginLimiter.allowed(limiterKey) {
		s.setFlash(c, "error", "Too many failed attempts. Try again later.")
		c.Redirect(http.StatusFound, "/login")
		return
	}

	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxLoginBodyBytes)
	email := c.PostForm("email")
	password := c.PostForm("password")

	user, err := core.FindUser(c.Request.Context(), s.db, email)
	if err == nil && user.PasswordHash != "" {
		err = bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(password))
	} else {
		compareDummyPassword(password)
		if err == nil {
			err = errors.New("user has no local password")
		}
	}
	if err != nil {
		s.loginLimiter.fail(limiterKey)
		s.setFlash(c, "error", "Wrong email or password.")
		c.Redirect(http.StatusFound, "/login")
		return
	}

	s.loginLimiter.reset(limiterKey)
	if !s.setSessionCookie(c, user) {
		s.setFlash(c, "error", "The login failed. Try again.")
		c.Redirect(http.StatusFound, "/login")
		return
	}
	c.Redirect(http.StatusFound, "/")
}

func (s *Server) handleLogout(c *gin.Context) {
	principal := auth.FromContext(c)

	s.endSession(c)

	if principal != nil && principal.Source == core.AuthSourceProxy {
		logoutURL := os.Getenv("SSO_LOGOUT_URL")
		if logoutURL != "" {
			c.Redirect(http.StatusFound, logoutURL)
			return
		}
	}

	c.Redirect(http.StatusFound, "/login")
}

// ginMode is the Gin mode for the server: GIN_MODE if it is set, debug in
// development and test, and release otherwise. Debug mode lists all routes
// at each start and warns about the settings, which is noise in production.
func ginMode() string {
	if mode := os.Getenv("GIN_MODE"); mode != "" {
		return mode
	}
	if isDevelopmentEnv() {
		return gin.DebugMode
	}
	return gin.ReleaseMode
}
