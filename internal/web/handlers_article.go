package web

import (
	"atria/internal/articles"
	"atria/internal/attachments"
	"atria/internal/core"
	"atria/internal/export"
	"atria/internal/links"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"os"
	"strconv"

	"github.com/gin-gonic/gin"
	"gopkg.in/yaml.v3"
)

func (s *Server) handleArticleList(c *gin.Context) {
	user := s.getUser(c)
	if user == nil {
		return
	}

	page := 1
	if p, err := strconv.Atoi(c.Query("page")); err == nil && p > 0 {
		page = p
	}
	limit := user.Preferences.PaginationSize
	if limit <= 0 {
		limit = 30
	}
	offset := (page - 1) * limit

	list, err := articles.ListArticles(c.Request.Context(), s.db, user.ID, limit+1, offset)
	if err != nil {
		s.respondError(c, http.StatusInternalServerError, "Failed to load articles", err)
		return
	}

	hasNext := false
	if len(list) > limit {
		hasNext = true
		list = list[:limit]
	}

	s.render(c, "read_list.html", gin.H{
		"Articles":        list,
		"Page":            page,
		"HasNext":         hasNext,
		"NextPage":        page + 1,
		"PrevPage":        page - 1,
		"PaginationURL":   "/read",
		"PaginationExtra": "",
	})
}

func (s *Server) handleArticleDetail(c *gin.Context) {
	user := s.getUser(c)
	if user == nil {
		return
	}

	id, err := core.ParseUUID(c.Param("id"))
	if err != nil {
		s.renderError(c, http.StatusBadRequest, "Invalid ID")
		return
	}

	article, err := articles.GetArticle(c.Request.Context(), s.db, id, user.ID)
	if err != nil {
		// An article of another user that is visible to all users opens read-only.
		shared, sharedErr := articles.GetSharedArticle(c.Request.Context(), s.db, id, user.ID)
		if sharedErr != nil {
			s.renderError(c, http.StatusNotFound, "Article not found")
			return
		}
		var content template.HTML
		if shared.HTMLContent != nil {
			content = template.HTML(core.SanitizeHTML(*shared.HTMLContent))
		}
		s.renderShared(c, shared.OwnerID, shared.Title, content, shared.OriginalURL, false)
		return
	}

	tags, _ := core.GetEntityTags(c.Request.Context(), s.db, user.ID, id)
	atts, _ := attachments.GetEntityAttachments(c.Request.Context(), s.db, user.ID, id)
	outgoingLinks, incomingLinks, _ := links.GetEntityLinks(c.Request.Context(), s.db, user.ID, id)

	var htmlContent template.HTML
	if article.HTMLContent != nil {
		htmlContent = template.HTML(core.SanitizeHTML(*article.HTMLContent))
	}

	var userNote string
	if article.UserNote != nil {
		userNote = *article.UserNote
	}

	charCount := 0
	if article.TextContent != nil {
		charCount = len([]rune(*article.TextContent))
	}

	s.render(c, "read_detail.html", gin.H{
		"Article":       article,
		"ID":            article.ID.String(),
		"Content":       htmlContent,
		"UserNote":      userNote,
		"CharCount":     charCount,
		"Tags":          tags,
		"Attachments":   atts,
		"OutgoingLinks": outgoingLinks,
		"IncomingLinks": incomingLinks,
	})
}
func (s *Server) handleArticleDelete(c *gin.Context) {
	user := s.getUser(c)
	if user == nil {
		return
	}

	id, err := core.ParseUUID(c.Param("id"))
	if err != nil {
		s.renderError(c, http.StatusBadRequest, "Invalid ID")
		return
	}

	if err := articles.DeleteArticle(c.Request.Context(), s.db, user.ID, id); err != nil {
		s.respondArticleError(c, "Failed to delete article", err)
		return
	}

	if c.GetHeader("HX-Request") == "true" {
		c.Header("HX-Redirect", "/read")
		c.Status(http.StatusOK)
		return
	}
	c.Redirect(http.StatusSeeOther, "/read")
}

func (s *Server) handleArticleArchive(c *gin.Context) {
	user := s.getUser(c)
	if user == nil {
		return
	}

	id, err := core.ParseUUID(c.Param("id"))
	if err != nil {
		s.renderError(c, http.StatusBadRequest, "Invalid ID")
		return
	}

	err = articles.ArchiveArticle(c.Request.Context(), s.db, user.ID, id)
	if err != nil {
		s.respondArticleError(c, "Failed to archive article", err)
		return
	}

	page := 1
	if p, err := strconv.Atoi(c.DefaultQuery("page", "1")); err == nil && p > 0 {
		page = p
	}

	limit := user.Preferences.PaginationSize
	if limit <= 0 {
		limit = 30
	}
	offset := (page - 1) * limit
	list, err := articles.ListArticles(c.Request.Context(), s.db, user.ID, limit+1, offset)
	if err != nil {
		s.respondError(c, http.StatusInternalServerError, "Failed to refresh article list", err)
		return
	}
	if len(list) == 0 && page > 1 {
		page--
	}

	if c.GetHeader("HX-Request") == "true" {
		s.renderSnippet(c, "badge_archived", nil)
		return
	}

	s.setFlash(c, "success", "Article archived.")
	c.Redirect(http.StatusSeeOther, "/read?page="+strconv.Itoa(page))
}

func (s *Server) handleArticleAdd(c *gin.Context) {
	user := s.getUser(c)
	if user == nil {
		return
	}

	urlStr := c.PostForm("url")
	userNote := c.PostForm("user_note")

	if urlStr == "" {
		s.renderError(c, http.StatusBadRequest, "URL is required")
		return
	}

	_, err := articles.CreateArticle(c.Request.Context(), s.db, user.ID, urlStr, userNote)
	if err != nil {
		var dupErr *articles.DuplicateArticleError
		if errors.As(err, &dupErr) {
			existingURL := "/read/" + dupErr.ExistingID.String()
			msg := fmt.Sprintf("Could not save article: an entity titled %q already exists (the page title may not have been parsed correctly).", dupErr.ExistingTitle)
			s.setFlashLink(c, "error", msg, existingURL, "View existing article")

			if c.GetHeader("HX-Request") == "true" {
				c.Header("HX-Redirect", "/read")
				c.Status(http.StatusOK)
				return
			}

			c.Redirect(http.StatusSeeOther, "/read")
			return
		}

		s.respondError(c, http.StatusInternalServerError, "Failed to save article", err)
		return
	}

	if c.GetHeader("HX-Request") == "true" {
		c.Header("HX-Refresh", "true")
		c.Status(http.StatusOK)
		return
	}

	s.setFlash(c, "success", "Article saved to Inbox.")
	c.Redirect(http.StatusSeeOther, "/read")
}

func (s *Server) handleArticleRefetch(c *gin.Context) {
	user := s.getUser(c)
	if user == nil {
		return
	}

	id, err := core.ParseUUID(c.Param("id"))
	if err != nil {
		s.renderError(c, http.StatusBadRequest, "Invalid ID")
		return
	}

	err = articles.RefetchArticle(c.Request.Context(), s.db, user.ID, id)
	if err != nil {
		s.respondArticleError(c, "Refetch failed", err)
		return
	}

	s.setFlash(c, "success", "Article content refreshed from source.")
	c.Redirect(http.StatusSeeOther, "/read/"+id.String())
}

// handleArticleNoteUpdate processes the update of the user note for the given article
func (s *Server) handleArticleNoteUpdate(c *gin.Context) {
	user := s.getUser(c)
	if user == nil {
		return
	}

	articleID, err := core.ParseUUID(c.Param("id"))
	if err != nil {
		s.renderError(c, http.StatusBadRequest, "Invalid ID")
		return
	}

	newNote := c.PostForm("user_note")

	if err := articles.UpdateUserNote(c.Request.Context(), s.db, user.ID, articleID, newNote); err != nil {
		s.respondArticleError(c, "Failed to update note", err)
		return
	}

	if c.GetHeader("HX-Request") == "true" {
		c.Header("HX-Refresh", "true")
		c.Status(http.StatusOK)
		return
	}

	c.Redirect(http.StatusSeeOther, "/read/"+articleID.String())
}

func (s *Server) handleArticleExportMD(c *gin.Context) {
	user := s.getUser(c)
	if user == nil {
		return
	}

	id, err := core.ParseUUID(c.Param("id"))
	if err != nil {
		s.renderError(c, http.StatusBadRequest, "Invalid ID")
		return
	}

	article, err := articles.GetArticle(c.Request.Context(), s.db, id, user.ID)
	if err != nil {
		s.renderError(c, http.StatusNotFound, "Article not found")
		return
	}

	content, err := articles.GetArticleMarkdown(c.Request.Context(), s.db, user.ID, id)
	if err != nil {
		s.renderError(c, http.StatusInternalServerError, "Failed to process article Markdown")
		return
	}

	fm := map[string]interface{}{
		"id":     id.String(),
		"title":  article.Title,
		"source": article.OriginalURL,
	}
	fmBytes, err := yaml.Marshal(fm)
	if err != nil {
		s.renderError(c, http.StatusInternalServerError, "Failed to build front matter")
		return
	}
	finalOutput := fmt.Sprintf("---\n%s---\n\n%s", string(fmBytes), content)

	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s.md\"", article.Slug))
	c.Data(http.StatusOK, "text/markdown", []byte(finalOutput))
}

func (s *Server) handleArticleExportEPUB(c *gin.Context) {
	user := s.getUser(c)
	if user == nil {
		return
	}

	id, err := core.ParseUUID(c.Param("id"))
	if err != nil {
		s.renderError(c, http.StatusBadRequest, "Invalid ID")
		return
	}

	article, err := articles.GetArticle(c.Request.Context(), s.db, id, user.ID)
	if err != nil {
		s.renderError(c, http.StatusNotFound, "Article not found")
		return
	}

	tempFile, err := os.CreateTemp("", "atria-article-*.epub")
	if err != nil {
		s.renderError(c, http.StatusInternalServerError, "Failed to create temp file")
		return
	}
	tempPath := tempFile.Name()
	tempFile.Close()
	defer os.Remove(tempPath)

	items := []core.EntitySummary{{ID: id, Title: article.Title, Type: core.TypeArticle}}
	if err := export.ExportEPUB(c.Request.Context(), s.db, user.ID, items, tempPath); err != nil {
		s.renderError(c, http.StatusInternalServerError, "EPUB generation failed")
		return
	}

	c.FileAttachment(tempPath, article.Slug+".epub")
}

// respondArticleError answers 404 when the article does not exist, is deleted
// or belongs to another user, and 500 for any other error.
func (s *Server) respondArticleError(c *gin.Context, message string, err error) {
	if errors.Is(err, articles.ErrArticleNotFound) {
		s.renderError(c, http.StatusNotFound, "Article not found")
		return
	}
	s.respondError(c, http.StatusInternalServerError, message, err)
}
