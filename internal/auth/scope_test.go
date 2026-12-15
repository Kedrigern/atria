package auth

import (
	"testing"

	"atria/internal/core"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
)

func TestWriteScopeIncludesRead(t *testing.T) {
	set := NewScopeSet(ScopeNotesWrite, ScopeTagsWrite)

	assert.True(t, set.Has(ScopeNotesWrite))
	assert.True(t, set.Has(ScopeNotesRead))
	assert.True(t, set.Has(ScopeTagsRead))
	assert.False(t, set.Has(ScopeArticlesRead))
	assert.Equal(t, []Scope{ScopeNotesRead, ScopeNotesWrite, ScopeTagsRead, ScopeTagsWrite}, set.List())
}

func TestReadScopeDoesNotIncludeWrite(t *testing.T) {
	set := NewScopeSet(ScopeArticlesRead)

	assert.True(t, set.Has(ScopeArticlesRead))
	assert.False(t, set.Has(ScopeArticlesWrite))
}

func TestAllScopeSet(t *testing.T) {
	set := AllScopeSet()

	assert.True(t, set.IsAll())
	for _, s := range AllScopes {
		assert.True(t, set.Has(s), s)
	}
	assert.Equal(t, AllScopes, set.List())
}

func TestEmptyScopeSet(t *testing.T) {
	var set ScopeSet

	assert.False(t, set.Has(ScopeArticlesRead))
	assert.Empty(t, set.List())
}

func TestScopeCatalogIsConsistent(t *testing.T) {
	for _, s := range AllScopes {
		assert.True(t, s.Valid())
		if r := s.readOf(); r != "" {
			assert.True(t, r.Valid(), "%s has no read scope in the catalog", s)
		}
	}
	assert.False(t, Scope("admin:write").Valid())
}

func TestPrincipalContext(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(nil)

	assert.Nil(t, FromContext(c))
	assert.False(t, FromContext(c).Can(ScopeArticlesRead))

	p := NewPersonPrincipal(&core.User{Email: "a@example.com"}, core.AuthSourceLocal)
	SetPrincipal(c, p)

	assert.Same(t, p, FromContext(c))
	assert.True(t, FromContext(c).Can(ScopeTagsWrite))
}
