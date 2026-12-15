// Package auth holds the caller of a request (the principal) and the scopes
// that limit what kind of action the caller can do. See
// docs/architecture/permissions.md.
package auth

import (
	"slices"
	"strings"
)

// Scope is one permitted kind of action on one kind of data.
type Scope string

const (
	ScopeArticlesRead     Scope = "articles:read"
	ScopeArticlesWrite    Scope = "articles:write"
	ScopeNotesRead        Scope = "notes:read"
	ScopeNotesWrite       Scope = "notes:write"
	ScopeManuscriptsRead  Scope = "manuscripts:read"
	ScopeManuscriptsWrite Scope = "manuscripts:write"
	ScopeEbooksRead       Scope = "ebooks:read"
	ScopeEbooksWrite      Scope = "ebooks:write"
	ScopeRSSRead          Scope = "rss:read"
	ScopeRSSWrite         Scope = "rss:write"
	ScopeTablesRead       Scope = "tables:read"
	ScopeTablesWrite      Scope = "tables:write"
	ScopeCollectionsRead  Scope = "collections:read"
	ScopeCollectionsWrite Scope = "collections:write"
	ScopeTagsRead         Scope = "tags:read"
	ScopeTagsWrite        Scope = "tags:write"
)

// AllScopes is the catalog of scopes, in the order the UI lists them.
var AllScopes = []Scope{
	ScopeArticlesRead, ScopeArticlesWrite,
	ScopeNotesRead, ScopeNotesWrite,
	ScopeManuscriptsRead, ScopeManuscriptsWrite,
	ScopeEbooksRead, ScopeEbooksWrite,
	ScopeRSSRead, ScopeRSSWrite,
	ScopeTablesRead, ScopeTablesWrite,
	ScopeCollectionsRead, ScopeCollectionsWrite,
	ScopeTagsRead, ScopeTagsWrite,
}

// Valid reports whether s is in the catalog.
func (s Scope) Valid() bool {
	return slices.Contains(AllScopes, s)
}

// readOf returns the read scope that a write scope includes, or "" when s is
// not a write scope.
func (s Scope) readOf() Scope {
	if kind, ok := strings.CutSuffix(string(s), ":write"); ok {
		return Scope(kind + ":read")
	}
	return ""
}

// ScopeSet is the set of scopes of one principal.
type ScopeSet struct {
	all    bool
	scopes map[Scope]struct{}
}

// AllScopeSet has every scope, now and in the future. A person in the browser
// or in the CLI gets it.
func AllScopeSet() ScopeSet {
	return ScopeSet{all: true}
}

// NewScopeSet returns a set with the given scopes. A write scope includes
// the read scope of the same kind.
func NewScopeSet(scopes ...Scope) ScopeSet {
	set := ScopeSet{scopes: make(map[Scope]struct{}, len(scopes))}
	for _, s := range scopes {
		set.scopes[s] = struct{}{}
		if r := s.readOf(); r != "" {
			set.scopes[r] = struct{}{}
		}
	}
	return set
}

// Has reports whether the set permits s.
func (set ScopeSet) Has(s Scope) bool {
	if set.all {
		return true
	}
	_, ok := set.scopes[s]
	return ok
}

// IsAll reports whether the set has every scope.
func (set ScopeSet) IsAll() bool {
	return set.all
}

// List returns the scopes of the set in catalog order. For a set with every
// scope it returns the whole catalog.
func (set ScopeSet) List() []Scope {
	out := make([]Scope, 0, len(AllScopes))
	for _, s := range AllScopes {
		if set.Has(s) {
			out = append(out, s)
		}
	}
	return out
}
