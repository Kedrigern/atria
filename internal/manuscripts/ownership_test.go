package manuscripts_test

import (
	"context"
	"testing"

	"atria/internal/core"
	"atria/internal/manuscripts"
	"atria/internal/testutil"
	"atria/internal/users"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Martin calls the manuscript service with the ID of Jana's manuscript, as a
// caller that skips the check of the web page would. The update must not
// change her book (docs/architecture/permissions.md, section 3).
func TestUpdateOfAnotherUsersManuscriptChangesNothing(t *testing.T) {
	db, jana := testutil.SetupTestDB(t)
	defer db.Close()
	ctx := context.Background()
	martin, err := users.CreateUser(ctx, db, "martin@atria.local", "Martin Profant", "heslo", core.RoleUser)
	require.NoError(t, err)

	book, err := manuscripts.Create(ctx, db, jana.ID, "/knihy", manuscripts.Input{
		Title: "Paměti mlynáře", Author: "Jana Nováková", Markdown: "# Paměti mlynáře\n\nMlýn stál u Úslavy.\n",
	})
	require.NoError(t, err)

	err = manuscripts.Update(ctx, db, martin.ID, book.ID, "/knihy", manuscripts.Input{
		Title: "Přepsáno", Author: "Martin", Markdown: "# Přepsáno\n",
	})
	assert.ErrorIs(t, err, core.ErrNotFound, "another user gets not found")

	got, err := manuscripts.Get(ctx, db, jana.ID, book.ID)
	require.NoError(t, err)
	assert.Equal(t, "Paměti mlynáře", got.Title, "the title of the owner stays")
	assert.Equal(t, "# Paměti mlynáře\n\nMlýn stál u Úslavy.\n", got.Markdown, "the text of the owner stays")
}
