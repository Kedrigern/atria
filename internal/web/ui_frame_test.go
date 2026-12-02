package web

import (
	"net/http"
	"testing"

	"atria/internal/testutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHomeAndFrameUseComponents(t *testing.T) {
	db, user := testutil.SetupTestDB(t)
	r := newTestRouter(t, NewServer(db))
	asUser(t, user)

	w := getWithCookie(r, "/", nil)
	require.Equal(t, http.StatusOK, w.Code)
	body := w.Body.String()
	assert.NotContains(t, body, "🎲", "the menu uses SVG icons, not emoji")
	// Menu items have a visible label instead of an icon with an aria-label
	// (docs/architecture/navigation.md §4).
	assert.Contains(t, body, `<span class="nav-label">Games</span>`, "the menu item has a visible label")
	assert.Contains(t, body, `<h1 class="home-logo">`)
}
