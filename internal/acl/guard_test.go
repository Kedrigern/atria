package acl_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// notMovedYet lists the files that still write the access rule in their own
// SQL. Each PR that moves a service to package acl removes its files here
// (docs/architecture/permissions.md, section 8).
var notMovedYet = map[string]bool{
	"internal/attachments/service.go":      true,
	"internal/collections/service.go":      true,
	"internal/core/entity.go":              true,
	"internal/core/folders.go":             true,
	"internal/core/resolver.go":            true,
	"internal/core/tags.go":                true,
	"internal/ebooks/replace.go":           true,
	"internal/ebooks/service.go":           true,
	"internal/links/service.go":            true,
	"internal/manuscripts/service.go":      true,
	"internal/notes/service.go":            true,
	"internal/rss/service.go":              true,
	"internal/rss/worker.go":               true,
	"internal/search/service.go":           true,
	"internal/tables/service.go":           true,
	"internal/web/handlers_attachments.go": true,
	"internal/web/handlers_tokens.go":      true,
}

// accessRule matches an access check written by hand in SQL: a comparison of
// owner_id with a query parameter (in either order), or a comparison of
// visibility with a value or a list in a condition. A join such as
// owner_id = u.id and an assignment such as SET visibility = $1 are not access
// checks.
var accessRule = regexp.MustCompile(`(?i)owner_id\s*(=|<>|!=)\s*(ANY\s*\(\s*)?\$\d|\$\d+\s*(=|<>|!=)\s*\w*\.?owner_id|owner_id\s+(NOT\s+)?IN\s*\(|(WHERE|AND|OR|\()\s*(\w+\.)?visibility\s*(=|<>|!=|NOT\s+IN|IN)\s*[\$'(]`)

// A change of the access model must touch only package acl. A file outside it
// that compares owner_id with the user or lists visibility values would keep
// the old rule after such a change.
func TestAccessRulesLiveOnlyInPackageACL(t *testing.T) {
	root := filepath.Join("..", "..")
	for _, dir := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == "acl" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			content, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			loc := accessRule.FindIndex(content)
			switch {
			case loc != nil && !notMovedYet[rel]:
				line := strings.Count(string(content[:loc[0]]), "\n") + 1
				t.Errorf("%s:%d: access rule in SQL (%q); use package acl", rel, line, content[loc[0]:loc[1]])
			case loc == nil && notMovedYet[rel]:
				t.Errorf("%s has no access rule in SQL any more; remove it from notMovedYet", rel)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	for file := range notMovedYet {
		if _, err := os.Stat(filepath.Join(root, file)); err != nil {
			t.Errorf("%s is in notMovedYet but does not exist; remove it from the list", file)
		}
	}
}
