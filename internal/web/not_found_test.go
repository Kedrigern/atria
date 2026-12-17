package web

import (
	"bytes"
	"context"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"atria/internal/core"
	"atria/internal/ebooks"
	"atria/internal/netutil"
	"atria/internal/notes"
	"atria/internal/rss"
	"atria/internal/testutil"
	"atria/internal/users"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A record of another user answers 404, as if it did not exist, and not 500
// (AGENTS.md, "Not found"). Martin opens or changes Jana's e-book, her RSS
// feed and its items, and the visibility of her book.
func TestRecordsOfAnotherUserAnswerNotFound(t *testing.T) {
	db, jana := testutil.SetupTestDB(t)
	ctx := context.WithValue(context.Background(), netutil.AllowLocalKey, true)
	t.Setenv("STORAGE_PATH", t.TempDir())
	martin, err := users.CreateUser(ctx, db, "martin@atria.local", "Martin Profant", "heslo", core.RoleUser)
	require.NoError(t, err)

	epub := filepath.Join(t.TempDir(), "mlyn.epub")
	writeSmallEPUB(t, epub)
	book, err := ebooks.Import(ctx, db, jana.ID, ebooks.ImportInput{Title: "Paměti mlynáře", Path: epub, Filename: "mlyn.epub"})
	require.NoError(t, err)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml")
		fmt.Fprintf(w, `<?xml version="1.0"?><rss version="2.0"><channel><title>Mlynářské zprávy</title>
			<item><title>Nový kámen</title><link>http://%s/kamen</link><guid>kamen</guid></item>
			</channel></rss>`, r.Host)
	}))
	defer server.Close()
	feed, err := rss.CreateFeed(ctx, db, jana.ID, "Mlynářské zprávy", server.URL+"/feed")
	require.NoError(t, err)
	require.NoError(t, rss.FetchActiveFeedsForOwner(ctx, db, jana.ID))
	items, err := rss.ListItemsToRead(ctx, db, jana.ID, 10, 0)
	require.NoError(t, err)
	require.Len(t, items, 1)

	r := newTestRouter(t, NewServer(db))
	asUser(t, martin)

	t.Run("e-book", func(t *testing.T) {
		page := "/ebooks/" + book.ID.String()
		assert.Equal(t, http.StatusNotFound, getWithCookie(r, page, nil).Code, "another user cannot open the book")
		assert.Equal(t, http.StatusNotFound, getWithCookie(r, page+"/edit", nil).Code, "another user cannot open the edit page")
		assert.Equal(t, http.StatusNotFound, getWithCookie(r, page+"/download", nil).Code, "another user cannot download the book")
		w := postForm(r, "/api"+page+"/update", martin, url.Values{"title": {"Přepsáno"}})
		assert.Equal(t, http.StatusNotFound, w.Code, "another user cannot change the book")

		data, err := os.ReadFile(epub)
		require.NoError(t, err)
		var body bytes.Buffer
		form := multipart.NewWriter(&body)
		require.NoError(t, form.WriteField("_csrf", csrfTokenFor(martin.Email)))
		part, err := form.CreateFormFile("epub", "jiny.epub")
		require.NoError(t, err)
		_, err = part.Write(data)
		require.NoError(t, err)
		require.NoError(t, form.Close())
		req := httptest.NewRequest(http.MethodPost, "/api"+page+"/file", &body)
		req.Header.Set("Content-Type", form.FormDataContentType())
		w = httptest.NewRecorder()
		r.ServeHTTP(w, req)
		assert.Equal(t, http.StatusNotFound, w.Code, "another user cannot replace the file of the book")

		w = postForm(r, "/api"+page+"/delete", martin, url.Values{})
		assert.Equal(t, http.StatusNotFound, w.Code, "another user cannot delete the book")
		detail, err := ebooks.GetDetail(ctx, db, jana.ID, book.ID)
		require.NoError(t, err, "the book of the owner stays")
		assert.Equal(t, "Paměti mlynáře", detail.Title, "the title of the owner stays")
	})

	t.Run("RSS feed and item", func(t *testing.T) {
		assert.Equal(t, http.StatusNotFound, getWithCookie(r, "/rss/"+feed.ID.String(), nil).Code, "another user cannot open the feed")
		item := "/api/rss/" + items[0].ID.String()
		assert.Equal(t, http.StatusNotFound, postForm(r, item+"/update", martin, url.Values{}).Code, "another user cannot save the item")
		assert.Equal(t, http.StatusNotFound, postForm(r, item+"/archive", martin, url.Values{}).Code, "another user cannot archive the item")
		feedAPI := "/api/rss/" + feed.ID.String()
		assert.Equal(t, http.StatusNotFound, postForm(r, feedAPI+"/archive-all", martin, url.Values{}).Code, "another user cannot mark the feed as read")
		assert.Equal(t, http.StatusNotFound, postForm(r, feedAPI+"/fetch", martin, url.Values{}).Code, "another user cannot fetch the feed")
		assert.Equal(t, http.StatusNotFound, postForm(r, feedAPI+"/delete", martin, url.Values{}).Code,
			"another user cannot move the feed to the trash")
		left, err := rss.CountItemsToRead(ctx, db, jana.ID)
		require.NoError(t, err)
		assert.Equal(t, 1, left, "the item of the owner stays unread")
	})

	t.Run("visibility", func(t *testing.T) {
		form := url.Values{"visibility": {string(core.VisibilityPublic)}, "_csrf": {csrfTokenFor(martin.Email)}}
		req := httptest.NewRequest(http.MethodPut, "/api/entity/"+book.ID.String()+"/visibility", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		assert.Equal(t, http.StatusNotFound, w.Code, "another user cannot share the book")
		var visibility string
		require.NoError(t, db.QueryRowContext(ctx, `SELECT visibility FROM entities WHERE id = $1`, book.ID).Scan(&visibility))
		assert.Equal(t, string(core.VisibilityPrivate), visibility, "the book stays private")
	})
}

// Jana sends the ID of her own folder to the delete route of notes, and the
// ID of her own note to the delete route of feeds. Each route trashes only
// its own type, so both answer 404 and nothing goes to the trash. The note
// route would otherwise trash the folder without its notes.
func TestDeleteRouteTrashesOnlyItsOwnType(t *testing.T) {
	db, jana := testutil.SetupTestDB(t)
	ctx := context.Background()
	note, err := notes.CreateNote(ctx, db, jana.ID, "Kváskový chléb", "/recepty", "Mouka, voda, sůl.")
	require.NoError(t, err)
	require.NotNil(t, note.ParentID, "the note lies in the folder /recepty")
	folderID := *note.ParentID

	r := newTestRouter(t, NewServer(db))
	asUser(t, jana)

	w := postForm(r, "/api/notes/"+folderID.String()+"/delete", jana, url.Values{})
	assert.Equal(t, http.StatusNotFound, w.Code, "the note route does not trash a folder")
	w = postForm(r, "/api/rss/"+note.ID.String()+"/delete", jana, url.Values{})
	assert.Equal(t, http.StatusNotFound, w.Code, "the feed route does not trash a note")

	var trashed int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT COUNT(*) FROM entities WHERE id IN ($1, $2) AND deleted_at IS NOT NULL`,
		folderID, note.ID).Scan(&trashed))
	assert.Zero(t, trashed, "the folder and the note stay out of the trash")

	w = postForm(r, "/api/notes/"+note.ID.String()+"/delete", jana, url.Values{})
	assert.Equal(t, http.StatusSeeOther, w.Code, "the note route still trashes a note")
	var deleted bool
	require.NoError(t, db.QueryRowContext(ctx, `SELECT deleted_at IS NOT NULL FROM entities WHERE id = $1`, note.ID).Scan(&deleted))
	assert.True(t, deleted, "the note is in the trash")
}
