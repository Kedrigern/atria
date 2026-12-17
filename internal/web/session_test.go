package web

import (
	"bytes"
	"context"
	"database/sql"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"atria/internal/core"
	"atria/internal/notes"
	"atria/internal/testutil"
	"atria/internal/users"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testSecret = "0123456789abcdef0123456789abcdef"

func newTestRouter(t *testing.T, srv *Server) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	return srv.SetupRouter()
}

func postLogin(r http.Handler, email, password string, headers map[string]string) *httptest.ResponseRecorder {
	form := url.Values{"email": {email}, "password": {password}}
	req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func sessionCookieFrom(w *httptest.ResponseRecorder) *http.Cookie {
	for _, c := range w.Result().Cookies() {
		if c.Name == sessionCookieName && c.Value != "" {
			return c
		}
	}
	return nil
}

func getWithCookie(r http.Handler, path string, cookie *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestSessionLifecycle(t *testing.T) {
	db, user := testutil.SetupTestDB(t)
	t.Setenv("ATRIA_ENV", "production")
	t.Setenv("SESSION_SECRET", testSecret)
	t.Setenv("PROXY_ALLOWLIST", "")

	srv := NewServer(db)
	r := newTestRouter(t, srv)

	login := func(t *testing.T) *http.Cookie {
		t.Helper()
		w := postLogin(r, user.Email, "pass", nil)
		require.Equal(t, http.StatusFound, w.Code)
		cookie := sessionCookieFrom(w)
		require.NotNil(t, cookie, "login must set a session cookie")
		return cookie
	}

	cookie := login(t)
	assert.True(t, cookie.HttpOnly)
	assert.True(t, cookie.Secure)

	t.Run("valid cookie authenticates", func(t *testing.T) {
		assert.Equal(t, http.StatusOK, getWithCookie(r, "/profile", cookie).Code)
	})

	t.Run("unknown token is rejected", func(t *testing.T) {
		forged := &http.Cookie{Name: sessionCookieName, Value: sessionCookiePrefix + "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}
		assert.Equal(t, http.StatusUnauthorized, getWithCookie(r, "/profile", forged).Code)
	})

	t.Run("old signed cookie formats are rejected", func(t *testing.T) {
		for _, value := range []string{user.Email + "|deadbeef", "v1.YWRtaW4.9999999999.deadbeef"} {
			legacy := &http.Cookie{Name: sessionCookieName, Value: value}
			assert.Equal(t, http.StatusUnauthorized, getWithCookie(r, "/profile", legacy).Code, value)
		}
	})

	t.Run("only a hash of the token is stored", func(t *testing.T) {
		token := strings.TrimPrefix(cookie.Value, sessionCookiePrefix)
		var plain int
		require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM sessions WHERE token_hash = $1`, []byte(token)).Scan(&plain))
		assert.Zero(t, plain)
	})

	t.Run("expired session is rejected", func(t *testing.T) {
		c := login(t)
		_, err := db.Exec(`UPDATE sessions SET expires_at = NOW() - INTERVAL '1 minute'
			WHERE created_at = (SELECT MAX(created_at) FROM sessions)`)
		require.NoError(t, err)
		assert.Equal(t, http.StatusUnauthorized, getWithCookie(r, "/profile", c).Code)
	})

	t.Run("logout revokes the session on the server", func(t *testing.T) {
		c := login(t)
		require.Equal(t, http.StatusOK, getWithCookie(r, "/profile", c).Code)

		w := getWithCookie(r, "/logout", c)
		require.Equal(t, http.StatusFound, w.Code)

		// Replaying the cookie captured before logout must not work.
		assert.Equal(t, http.StatusUnauthorized, getWithCookie(r, "/profile", c).Code)
		// Other sessions of the same user stay valid.
		assert.Equal(t, http.StatusOK, getWithCookie(r, "/profile", cookie).Code)
	})

	t.Run("login records last_login_at", func(t *testing.T) {
		var lastLogin sql.NullTime
		require.NoError(t, db.QueryRow(`SELECT last_login_at FROM users WHERE id = $1`, user.ID).Scan(&lastLogin))
		assert.True(t, lastLogin.Valid)
		// Times are stored in UTC, whatever the time zone of the database.
		assert.WithinDuration(t, time.Now(), lastLogin.Time, time.Minute, "last login is the time of the login")
	})

	t.Run("deleting the user ends their sessions", func(t *testing.T) {
		require.NoError(t, users.DeleteUser(context.Background(), db, user.Email))
		assert.Equal(t, http.StatusUnauthorized, getWithCookie(r, "/profile", cookie).Code)
	})
}

func TestEmailsAreCaseInsensitive(t *testing.T) {
	db, user := testutil.SetupTestDB(t)
	t.Setenv("ATRIA_ENV", "production")
	t.Setenv("SESSION_SECRET", testSecret)

	r := newTestRouter(t, NewServer(db))

	w := postLogin(r, "  "+strings.ToUpper(user.Email)+" ", "pass", nil)
	assert.NotNil(t, sessionCookieFrom(w), "login with differently cased email must work")

	created, err := users.CreateUser(context.Background(), db, "Mixed.Case@Atria.Local", "Mixed", "pass", core.RoleUser)
	require.NoError(t, err)
	assert.Equal(t, "mixed.case@atria.local", created.Email, "emails are stored normalized")

	_, err = users.CreateUser(context.Background(), db, "MIXED.case@atria.local", "Dup", "pass", core.RoleUser)
	assert.Error(t, err, "an email differing only in case is a duplicate")

	_, err = db.Exec(`INSERT INTO users (id, email, display_name, password_hash, role) VALUES ($1, 'Raw@X.cz', 'x', 'x', 'user')`, core.NewUUID())
	assert.Error(t, err, "the database rejects non-normalized emails")
}

func TestValidateSecurityConfig(t *testing.T) {
	cases := []struct {
		env, secret string
		wantErr     bool
	}{
		{"development", "", false},
		{"test", "", false},
		{"production", "", true},
		{"", "", true},
		{"production", exampleSessionSecret, true},
		{"production", testSecret, false},
	}
	for _, c := range cases {
		t.Setenv("ATRIA_ENV", c.env)
		t.Setenv("SESSION_SECRET", c.secret)
		err := ValidateSecurityConfig()
		assert.Equal(t, c.wantErr, err != nil, "env=%q secret=%q err=%v", c.env, c.secret, err)
	}
}

func TestLoginHardening(t *testing.T) {
	db, user := testutil.SetupTestDB(t)
	t.Setenv("ATRIA_ENV", "production")
	t.Setenv("SESSION_SECRET", testSecret)

	srv := NewServer(db)
	r := newTestRouter(t, srv)

	t.Run("cross-site login is refused", func(t *testing.T) {
		w := postLogin(r, user.Email, "pass", map[string]string{"Sec-Fetch-Site": "cross-site"})
		assert.Equal(t, http.StatusForbidden, w.Code)
		assert.Nil(t, sessionCookieFrom(w))
	})

	t.Run("repeated failures lock out the client", func(t *testing.T) {
		for i := 0; i < 10; i++ {
			w := postLogin(r, user.Email, "wrong", nil)
			require.Nil(t, sessionCookieFrom(w))
		}
		w := postLogin(r, user.Email, "pass", nil)
		assert.Nil(t, sessionCookieFrom(w), "correct password must be refused while locked out")
	})
}

func TestSecurityHeaders(t *testing.T) {
	db, _ := testutil.SetupTestDB(t)
	t.Setenv("ATRIA_ENV", "production")
	t.Setenv("SESSION_SECRET", testSecret)

	r := newTestRouter(t, NewServer(db))
	w := getWithCookie(r, "/login", nil)

	assert.Equal(t, "nosniff", w.Header().Get("X-Content-Type-Options"))
	assert.Equal(t, "DENY", w.Header().Get("X-Frame-Options"))
	assert.Contains(t, w.Header().Get("Content-Security-Policy"), "object-src 'none'")
}

func TestLocalRedirectTarget(t *testing.T) {
	cases := map[string]string{
		"":                                  "/fallback",
		"https://evil.example/phish":        "/phish",
		"https://atria.local/notes/1?x=2":   "/notes/1?x=2",
		"//evil.example/x":                  "/x",
		"javascript:alert(1)":               "/fallback",
		"https://atria.local//evil.example": "/fallback",
	}
	gin.SetMode(gin.TestMode)
	for referer, want := range cases {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
		c.Request.Header.Set("Referer", referer)
		assert.Equal(t, want, localRedirectTarget(c, "/fallback"), "referer %q", referer)
	}
}

func TestIsInlineAttachmentType(t *testing.T) {
	assert.True(t, isInlineAttachmentType("image/png"))
	assert.True(t, isInlineAttachmentType("text/plain; charset=utf-8"))
	assert.True(t, isInlineAttachmentType("application/pdf"))
	assert.False(t, isInlineAttachmentType("image/svg+xml"))
	assert.False(t, isInlineAttachmentType("text/html; charset=utf-8"))
	assert.False(t, isInlineAttachmentType("application/javascript"))
	assert.False(t, isInlineAttachmentType(""))
}

// asUser routes requests through the development auto-login as the given user.
func asUser(t *testing.T, user *core.User) {
	t.Setenv("ATRIA_ENV", "development")
	t.Setenv("SESSION_SECRET", testSecret)
	t.Setenv("ATRIA_USER", user.Email)
}

func postForm(r http.Handler, path string, user *core.User, form url.Values) *httptest.ResponseRecorder {
	form.Set("_csrf", csrfTokenFor(user.Email))
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestCrossUserWritesAreRejected(t *testing.T) {
	db, owner := testutil.SetupTestDB(t)
	ctx := context.Background()
	t.Setenv("STORAGE_PATH", t.TempDir())

	attacker, err := users.CreateUser(ctx, db, "attacker@atria.local", "Attacker", "pass", core.RoleUser)
	require.NoError(t, err)
	note, err := notes.CreateNote(ctx, db, owner.ID, "Owner note", "", "secret")
	require.NoError(t, err)
	other, err := notes.CreateNote(ctx, db, attacker.ID, "Attacker note", "", "x")
	require.NoError(t, err)

	r := newTestRouter(t, NewServer(db))
	asUser(t, attacker)
	noteURL := "/api/entity/" + note.ID.String()

	t.Run("tag attach", func(t *testing.T) {
		w := postForm(r, noteURL+"/tags", attacker, url.Values{"tag_name": {"pwned"}})
		assert.Equal(t, http.StatusNotFound, w.Code)
		tags, err := core.GetEntityTags(ctx, db, owner.ID, note.ID)
		require.NoError(t, err)
		assert.Empty(t, tags)
	})

	t.Run("link add", func(t *testing.T) {
		w := postForm(r, noteURL+"/links", attacker, url.Values{"target_identifier": {other.ID.String()}})
		assert.Equal(t, http.StatusNotFound, w.Code)
		var count int
		require.NoError(t, db.QueryRowContext(ctx, `SELECT COUNT(*) FROM rel_entity_links WHERE source_id = $1`, note.ID).Scan(&count))
		assert.Zero(t, count)
	})

	t.Run("attachment upload", func(t *testing.T) {
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		require.NoError(t, mw.WriteField("_csrf", csrfTokenFor(attacker.Email)))
		fw, err := mw.CreateFormFile("file", "x.txt")
		require.NoError(t, err)
		_, _ = fw.Write([]byte("hello"))
		require.NoError(t, mw.Close())

		req := httptest.NewRequest(http.MethodPost, noteURL+"/attachments", &body)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		assert.Equal(t, http.StatusNotFound, w.Code)
	})

	t.Run("note update and delete", func(t *testing.T) {
		// The note of another user answers 404, as if it did not exist. The
		// update goes through notes.UpdateNote, the delete through
		// core.SoftDeleteEntity.
		w := postForm(r, "/api/notes/"+note.ID.String()+"/update", attacker,
			url.Values{"title": {"Přepsáno"}, "path": {"/"}, "markdown_content": {"pwned"}})
		assert.Equal(t, http.StatusNotFound, w.Code, "another user cannot change the note")
		w = postForm(r, "/api/notes/"+note.ID.String()+"/delete", attacker, url.Values{})
		assert.Equal(t, http.StatusNotFound, w.Code, "another user cannot delete the note")

		missing := "/api/notes/" + core.NewUUID().String()
		assert.Equal(t, http.StatusNotFound, postForm(r, missing+"/update", attacker, url.Values{"title": {"Nic"}}).Code,
			"updating a note that does not exist answers 404")
		assert.Equal(t, http.StatusNotFound, postForm(r, missing+"/delete", attacker, url.Values{}).Code,
			"deleting a note that does not exist answers 404")

		trashed, err := notes.CreateNote(ctx, db, owner.ID, "Starý seznam", "/", "Mouka, sůl.")
		require.NoError(t, err)
		require.NoError(t, core.SoftDeleteEntity(ctx, db, owner.ID, trashed.ID, core.TypeNote))
		asUser(t, owner)
		defer asUser(t, attacker)
		assert.Equal(t, http.StatusNotFound, postForm(r, "/api/notes/"+trashed.ID.String()+"/update", owner, url.Values{"title": {"Nový seznam"}}).Code,
			"the owner cannot update a note in the trash")
		assert.Equal(t, http.StatusNotFound, postForm(r, "/api/notes/"+trashed.ID.String()+"/delete", owner, url.Values{}).Code,
			"deleting a note that is already in the trash answers 404")

		got, err := notes.GetNote(ctx, db, note.ID, owner.ID)
		require.NoError(t, err)
		assert.Equal(t, "Owner note", got.Title, "the title of the owner stays")
		assert.Equal(t, "secret", got.MarkdownContent, "the content of the owner stays")
		assert.Nil(t, got.DeletedAt, "the note is not in the trash")
	})

	// The article is visible to all users, so the attacker can read it, but
	// only its owner can change it (docs/architecture/permissions.md, section 3).
	articleID := core.NewUUID()
	_, err = db.ExecContext(ctx, `INSERT INTO entities (id, owner_id, type, visibility, title, slug) VALUES ($1, $2, 'article', 'users', 'Jak se mele mouka', 'jak-se-mele-mouka')`, articleID, owner.ID)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO articles (id, original_url, domain, html_content, text_content, user_note)
		VALUES ($1, 'https://example.com/mouka', 'example.com', '<p>Zrno se drtí mezi kameny.</p>', 'Zrno se drtí mezi kameny.', 'Poslat tátovi.')`, articleID)
	require.NoError(t, err)
	articleURL := "/api/articles/" + articleID.String()
	articleState := func() (title, userNote string, archived, deleted bool) {
		require.NoError(t, db.QueryRowContext(ctx, `SELECT e.title, a.user_note, a.is_archived, e.deleted_at IS NOT NULL
			FROM entities e JOIN articles a ON a.id = e.id WHERE e.id = $1`, articleID).Scan(&title, &userNote, &archived, &deleted))
		return
	}

	t.Run("article archive, delete, refetch and note", func(t *testing.T) {
		require.Equal(t, http.StatusOK, getWithCookie(r, "/read/"+articleID.String(), nil).Code,
			"another user can read the article visible to all users")
		// The article of another user answers 404, as if it did not exist.
		for _, action := range []string{"/archive", "/delete", "/refetch"} {
			assert.Equal(t, http.StatusNotFound, postForm(r, articleURL+action, attacker, url.Values{}).Code,
				"another user cannot call %s on the article", action)
		}
		w := postForm(r, articleURL+"/note", attacker, url.Values{"user_note": {"Přepsáno útočníkem"}})
		assert.Equal(t, http.StatusNotFound, w.Code, "another user cannot change the note on the article")

		missing := "/api/articles/" + core.NewUUID().String()
		for _, action := range []string{"/archive", "/delete", "/refetch", "/note"} {
			assert.Equal(t, http.StatusNotFound, postForm(r, missing+action, attacker, url.Values{"user_note": {"x"}}).Code,
				"%s on an article that does not exist answers 404", action)
		}

		title, userNote, archived, deleted := articleState()
		assert.Equal(t, "Jak se mele mouka", title, "the title of the owner stays")
		assert.Equal(t, "Poslat tátovi.", userNote, "the note of the owner stays")
		assert.False(t, archived, "the article stays in the inbox of the owner")
		assert.False(t, deleted, "the article is not deleted")
	})

	t.Run("article owner still changes the article", func(t *testing.T) {
		asUser(t, owner)
		assert.Equal(t, http.StatusSeeOther, postForm(r, articleURL+"/note", owner, url.Values{"user_note": {"Přečíst v neděli."}}).Code)
		assert.Equal(t, http.StatusSeeOther, postForm(r, articleURL+"/archive", owner, url.Values{}).Code)
		assert.Equal(t, http.StatusSeeOther, postForm(r, articleURL+"/delete", owner, url.Values{}).Code)

		_, userNote, archived, deleted := articleState()
		assert.Equal(t, "Přečíst v neděli.", userNote, "the owner can change the note")
		assert.True(t, archived, "the owner can archive the article")
		assert.True(t, deleted, "the owner can delete the article")
	})
}

func TestAttachmentServing(t *testing.T) {
	db, owner := testutil.SetupTestDB(t)
	ctx := context.Background()
	t.Setenv("STORAGE_PATH", t.TempDir())

	note, err := notes.CreateNote(ctx, db, owner.ID, "With attachment", "", "x")
	require.NoError(t, err)

	r := newTestRouter(t, NewServer(db))
	asUser(t, owner)

	upload := func(filename, content string) {
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		require.NoError(t, mw.WriteField("_csrf", csrfTokenFor(owner.Email)))
		fw, err := mw.CreateFormFile("file", filename)
		require.NoError(t, err)
		_, _ = fw.Write([]byte(content))
		require.NoError(t, mw.Close())
		req := httptest.NewRequest(http.MethodPost, "/api/entity/"+note.ID.String()+"/attachments", &body)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.Header.Set("HX-Request", "true")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	}
	upload("evil.html", "<html><body><script>alert(1)</script></body></html>")

	var diskPath string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT disk_path FROM attachments WHERE owner_id = $1`, owner.ID).Scan(&diskPath))

	t.Run("html is forced to download in a sandbox", func(t *testing.T) {
		w := getWithCookie(r, "/data/attachments/"+diskPath, nil)
		require.Equal(t, http.StatusOK, w.Code)
		assert.Contains(t, w.Header().Get("Content-Disposition"), "attachment")
		assert.Contains(t, w.Header().Get("Content-Security-Policy"), "sandbox")
		assert.Equal(t, "nosniff", w.Header().Get("X-Content-Type-Options"))
	})

	t.Run("private attachment is hidden from other users", func(t *testing.T) {
		intruder, err := users.CreateUser(ctx, db, "intruder@atria.local", "Intruder", "pass", core.RoleUser)
		require.NoError(t, err)
		asUser(t, intruder)
		assert.Equal(t, http.StatusNotFound, getWithCookie(r, "/data/attachments/"+diskPath, nil).Code)
	})

	t.Run("private attachment is hidden from anonymous visitors", func(t *testing.T) {
		t.Setenv("ATRIA_ENV", "production")
		assert.Equal(t, http.StatusNotFound, getWithCookie(r, "/data/attachments/"+diskPath, nil).Code)
	})

	// A file is readable through the note it is attached to
	// (docs/architecture/permissions.md, section 3).
	t.Run("attachment follows the visibility of its note", func(t *testing.T) {
		reader, err := users.CreateUser(ctx, db, "reader@atria.local", "Věra Čtenářová", "pass", core.RoleUser)
		require.NoError(t, err)
		asReader := func() { asUser(t, reader) }
		asAnonymous := func() { t.Setenv("ATRIA_ENV", "production") }

		require.NoError(t, core.UpdateVisibility(ctx, db, owner.ID, note.ID, core.VisibilityUsers))
		asReader()
		assert.Equal(t, http.StatusOK, getWithCookie(r, "/data/attachments/"+diskPath, nil).Code,
			"another user opens the file of a note visible to users")
		asAnonymous()
		assert.Equal(t, http.StatusNotFound, getWithCookie(r, "/data/attachments/"+diskPath, nil).Code,
			"an anonymous visitor does not open the file of a note visible only to users")

		require.NoError(t, core.UpdateVisibility(ctx, db, owner.ID, note.ID, core.VisibilityPublic))
		assert.Equal(t, http.StatusOK, getWithCookie(r, "/data/attachments/"+diskPath, nil).Code,
			"an anonymous visitor opens the file of a public note")

		require.NoError(t, core.SoftDeleteEntity(ctx, db, owner.ID, note.ID, core.TypeNote))
		assert.Equal(t, http.StatusNotFound, getWithCookie(r, "/data/attachments/"+diskPath, nil).Code,
			"a public note in the trash does not share its file")
		asReader()
		assert.Equal(t, http.StatusNotFound, getWithCookie(r, "/data/attachments/"+diskPath, nil).Code,
			"nor does it for another user")
	})
}
