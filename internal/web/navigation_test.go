package web

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"atria/internal/testutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// navItems returns the labels and links of the menu links in one part of the
// page: the sidebar or the bottom bar.
func navItems(page, start, end string) [][2]string {
	part := regexp.MustCompile(`(?s)` + regexp.QuoteMeta(start) + `(.*?)` + regexp.QuoteMeta(end)).FindStringSubmatch(page)
	if part == nil {
		return nil
	}
	var items [][2]string
	for _, m := range regexp.MustCompile(`<a href="([^"]+)"[^>]*class="nav-link"[^>]*>.*?<span class="nav-label">([^<]+)</span></a>`).FindAllStringSubmatch(part[1], -1) {
		items = append(items, [2]string{m[2], m[1]})
	}
	return items
}

// menuItems returns the items of the sidebar menu, in order.
func menuItems(page string) [][2]string { return navItems(page, `<aside id="sidebar">`, `</aside>`) }

// bottomItems returns the items of the bottom bar for phones, in order.
func bottomItems(page string) [][2]string { return navItems(page, `<nav id="bottom-bar"`, `</nav>`) }

// tabs returns the area tabs of a page and the active one.
func tabs(page string) (labels []string, active string) {
	nav := regexp.MustCompile(`(?s)<nav class="tab-nav area-tabs"[^>]*>(.*?)</nav>`).FindStringSubmatch(page)
	if nav == nil {
		return nil, ""
	}
	for _, m := range regexp.MustCompile(`<a ([^>]*)>([^<]+)</a>`).FindAllStringSubmatch(nav[1], -1) {
		labels = append(labels, m[2])
		if strings.Contains(m[1], `class="active"`) {
			active = m[2]
		}
	}
	return labels, active
}

// The menu groups the sections into four areas with labels; the list page of
// a section shows the tabs of its area. A hidden section leaves the tabs, the
// area link moves to the next section, and an area without sections leaves
// the menu (docs/architecture/navigation.md).
func TestMenuGroupsSectionsIntoAreas(t *testing.T) {
	db, user := testutil.SetupTestDB(t)
	r := newTestRouter(t, NewServer(db))
	asUser(t, user)

	home := getWithCookie(r, "/", nil).Body.String()
	assert.Equal(t, [][2]string{
		{"Home", "/"}, {"Reading", "/rss"}, {"Library", "/ebooks"}, {"Knowledge", "/notes"},
		{"Games", "/games"}, {"Search", "/search"}, {"Settings", "/profile"},
	}, menuItems(home), "seven labeled items instead of twelve icons")
	assert.Contains(t, home, `data-paths="/ebooks /collections /manuscripts"`, "the Library item is active on the pages of all its sections")
	assert.Equal(t, [][2]string{
		{"Home", "/"}, {"Reading", "/rss"}, {"Library", "/ebooks"}, {"Knowledge", "/notes"}, {"Search", "/search"},
	}, bottomItems(home), "the bottom bar on phones has the main areas; Games and Settings stay in the menu")

	labels, active := tabs(getWithCookie(r, "/collections", nil).Body.String())
	assert.Equal(t, []string{"E-books", "Collections", "Manuscripts"}, labels, "a section list page shows the tabs of its area")
	assert.Equal(t, "Collections", active)

	save := func(sections ...string) {
		form := url.Values{"theme": {"system"}, "pagination_size": {"30"}, "font_size": {"100"}, "section": sections}
		require.Equal(t, http.StatusFound, postForm(r, "/api/profile/preferences", user, form).Code)
	}
	save("rss", "read", "collections", "manuscripts", "notes", "tables", "games")
	assert.Contains(t, menuItems(getWithCookie(r, "/", nil).Body.String()), [2]string{"Library", "/collections"}, "with E-books hidden, Library opens Collections")
	labels, _ = tabs(getWithCookie(r, "/collections", nil).Body.String())
	assert.Equal(t, []string{"Collections", "Manuscripts"}, labels, "a hidden section is not a tab")

	save("rss", "notes", "tables", "games")
	labels, _ = tabs(getWithCookie(r, "/rss", nil).Body.String())
	assert.Empty(t, labels, "an area with one visible section has no tabs")
	home = getWithCookie(r, "/", nil).Body.String()
	for _, item := range append(menuItems(home), bottomItems(home)...) {
		assert.NotEqual(t, "Library", item[0], "an area with all sections hidden leaves the menu and the bottom bar")
	}
	assert.Equal(t, http.StatusOK, getWithCookie(r, "/ebooks", nil).Code, "a hidden section still opens by its address")

	profile := mainContent(getWithCookie(r, "/profile", nil).Body.String())
	assert.Regexp(t, `<a href="/profile" class="active" aria-current="page">Profile</a>`, profile, "Profile is a tab of Settings")
	assert.Contains(t, profile, `<span class="profile-area-title">Library</span>`, "the section checkboxes are grouped by area")
}
