package ebooks

import (
	"context"
	"path/filepath"
	"testing"

	"atria/internal/core"
	"atria/internal/notes"
	"atria/internal/testutil"
	"atria/internal/users"

	"github.com/gofrs/uuid/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Jana keeps an e-book. Martin calls the e-book service with the IDs of her
// book, her EPUB file and her note, as a caller that skips the check of the
// web page would. He must not see, change or delete the book, and must not
// use her file or note in his own book (docs/architecture/permissions.md,
// section 3).
func TestAnotherUserCannotReadChangeOrUseAnEbook(t *testing.T) {
	db, jana := testutil.SetupTestDB(t)
	ctx := context.Background()
	t.Setenv("STORAGE_PATH", t.TempDir())
	martin, err := users.CreateUser(ctx, db, "martin@atria.local", "Martin Profant", "heslo", core.RoleUser)
	require.NoError(t, err)

	epub := filepath.Join(t.TempDir(), "mlyn.epub")
	writeTestEPUB(t, epub, true)
	book, err := Import(ctx, db, jana.ID, ImportInput{Title: "Paměti mlynáře", Author: "Jana Nováková", Path: epub, Filename: "mlyn.epub"})
	require.NoError(t, err)
	note, err := notes.CreateNote(ctx, db, jana.ID, "Poznámky k mlýnu", "/", "Mlýn stál u Úslavy.")
	require.NoError(t, err)

	_, err = GetDetail(ctx, db, martin.ID, book.ID)
	assert.Error(t, err, "another user cannot open the book")
	_, err = GetDownload(ctx, db, martin.ID, book.ID)
	assert.Error(t, err, "another user cannot download the book")
	list, err := List(ctx, db, martin.ID, "")
	require.NoError(t, err)
	assert.Empty(t, list, "another user does not see the book in the list")
	authors, err := Authors(ctx, db, martin.ID)
	require.NoError(t, err)
	assert.Empty(t, authors, "another user does not see the author of the book")

	assert.Error(t, UpdateMetadata(ctx, db, martin.ID, book.ID, "Přepsáno", "", "Martin", "cs"), "another user cannot change the book")
	assert.Error(t, Delete(ctx, db, martin.ID, book.ID), "another user cannot delete the book")
	detail, err := GetDetail(ctx, db, jana.ID, book.ID)
	require.NoError(t, err, "the book of the owner stays")
	assert.Equal(t, "Paměti mlynáře", detail.Title, "the title of the owner stays")

	_, err = Create(ctx, db, martin.ID, CreateInput{Title: "Cizí soubor", EPUBAttachmentID: book.EPUBAttachmentID})
	assert.ErrorContains(t, err, "attachment not found", "another user cannot make a book from the owner's EPUB file")

	own := filepath.Join(t.TempDir(), "vlastni.epub")
	writeTestEPUB(t, own, false)
	martinsBook, err := Import(ctx, db, martin.ID, ImportInput{Title: "Vlastní kniha", Path: own, Filename: "vlastni.epub", SourceEntityIDs: []uuid.UUID{note.ID}})
	require.NoError(t, err)
	martinsDetail, err := GetDetail(ctx, db, martin.ID, martinsBook.ID)
	require.NoError(t, err)
	assert.Empty(t, martinsDetail.Sources, "the note of another user does not become a source")
}
