package web

import (
	"atria/internal/attachments"
	"atria/internal/core"
	"atria/internal/export"
	"atria/internal/links"
	"atria/internal/mdcheck"
	"atria/internal/notes"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"os"
	"strings"

	"github.com/gin-gonic/gin"
	"gopkg.in/yaml.v3"
)

// TreeNode represents a single folder in the notes tree structure
type TreeNode struct {
	Name     string
	Level    int
	Notes    []notes.NoteSummary
	Children map[string]*TreeNode
}

func (s *Server) handleNoteList(c *gin.Context) {
	user := s.getUser(c)
	if user == nil {
		return
	}

	// Fetch flat list of notes optimized for tree building
	list, err := notes.ListNotes(c.Request.Context(), s.db, user.ID)
	if err != nil {
		s.respondError(c, http.StatusInternalServerError, "Failed to load notes", err)
		return
	}

	root := &TreeNode{
		Name:     "Root",
		Level:    0,
		Children: make(map[string]*TreeNode),
	}

	for _, n := range list {
		current := root
		cleanPath := strings.Trim(n.Path, "/")

		if cleanPath != "" {
			parts := strings.Split(cleanPath, "/")
			for _, part := range parts {
				if _, exists := current.Children[part]; !exists {
					current.Children[part] = &TreeNode{
						Name:     part,
						Level:    current.Level + 1,
						Children: make(map[string]*TreeNode),
					}
				}
				current = current.Children[part]
			}
		}
		// Append note to the final resolved folder
		current.Notes = append(current.Notes, n)
	}

	s.render(c, "note_list.html", gin.H{
		"TreeRoot": root,
	})
}

func (s *Server) handleNoteDetail(c *gin.Context) {
	user := s.getUser(c)
	if user == nil {
		return
	}

	id, err := core.ParseUUID(c.Param("id"))
	if err != nil {
		s.renderError(c, http.StatusBadRequest, "Invalid ID")
		return
	}

	// Load the full note model (includes all fields).
	note, err := notes.GetNote(c.Request.Context(), s.db, id, user.ID)
	if err != nil {
		// A note of another user that is visible to all users opens read-only.
		shared, sharedErr := notes.GetSharedNote(c.Request.Context(), s.db, id, user.ID)
		if sharedErr != nil {
			s.renderError(c, http.StatusNotFound, "Note not found")
			return
		}
		html, _, err := core.RenderMarkdown([]byte(shared.MarkdownContent))
		if err != nil {
			s.renderError(c, http.StatusInternalServerError, "Failed to render markdown")
			return
		}
		s.renderShared(c, shared.OwnerID, shared.Title, template.HTML(html), "", true)
		return
	}

	// 2. Vyrenderujeme Markdown
	htmlStr, _, err := core.RenderMarkdown([]byte(note.MarkdownContent))
	if err != nil {
		s.renderError(c, http.StatusInternalServerError, "Failed to render markdown")
		return
	}

	tags, _ := core.GetEntityTags(c.Request.Context(), s.db, user.ID, id)
	atts, _ := attachments.GetEntityAttachments(c.Request.Context(), s.db, user.ID, id)
	outgoingLinks, incomingLinks, _ := links.GetEntityLinks(c.Request.Context(), s.db, user.ID, id)

	// Only a note with page markers of a printed original gets the book check;
	// for ordinary notes most warnings (no # heading, ...) would be noise.
	var bookCheck *mdcheck.Report
	if report := mdcheck.Check([]byte(note.MarkdownContent)); report.OriginalPages > 0 {
		bookCheck = &report
	}

	s.render(c, "note_detail.html", gin.H{
		"Note":          note,
		"ID":            note.ID.String(),
		"BookCheck":     bookCheck,
		"Content":       template.HTML(htmlStr),
		"Tags":          tags,
		"Attachments":   atts,
		"OutgoingLinks": outgoingLinks,
		"IncomingLinks": incomingLinks,
	})
}

func (s *Server) handleNoteUpdate(c *gin.Context) {
	user := s.getUser(c)
	if user == nil {
		return
	}

	id, err := core.ParseUUID(c.Param("id"))
	if err != nil {
		s.renderError(c, http.StatusBadRequest, "Invalid ID")
		return
	}

	title := strings.TrimSpace(c.PostForm("title"))
	if title == "" {
		s.renderError(c, http.StatusBadRequest, "Title is required")
		return
	}
	path := strings.TrimSpace(c.PostForm("path"))
	if path == "" {
		path = "/"
	}
	content := c.PostForm("markdown_content")
	if err := notes.UpdateNote(c.Request.Context(), s.db, user.ID, id, title, path, content); err != nil {
		s.respondNoteError(c, "Failed to save note", err)
		return
	}

	if c.GetHeader("HX-Request") == "true" {
		c.Header("HX-Refresh", "true")
		c.Status(http.StatusOK)
		return
	}
	c.Redirect(http.StatusSeeOther, "/notes/"+id.String())
}

func (s *Server) handleNoteAdd(c *gin.Context) {
	s.render(c, "note_form.html", gin.H{})
}

func (s *Server) handleNoteCreate(c *gin.Context) {
	user := s.getUser(c)
	if user == nil {
		return
	}

	title := c.PostForm("title")
	path := c.PostForm("path")
	content := c.PostForm("content")

	if title == "" {
		s.renderError(c, http.StatusBadRequest, "Title is required")
		return
	}

	note, err := notes.CreateNote(c.Request.Context(), s.db, user.ID, title, path, content)
	if err != nil {
		s.respondError(c, http.StatusInternalServerError, "Failed to create note", err)
		return
	}

	if c.GetHeader("HX-Request") == "true" {
		c.Header("HX-Redirect", "/notes/"+note.ID.String())
		c.Status(http.StatusOK)
		return
	}

	c.Redirect(http.StatusSeeOther, "/notes/"+note.ID.String())
}

// handleEntityLinkAdd
func (s *Server) handleEntityLinkAdd(c *gin.Context) {
	user := s.getUser(c)
	if user == nil {
		return
	}

	sourceID, err := core.ParseUUID(c.Param("id"))
	if err != nil {
		s.renderError(c, http.StatusBadRequest, "Invalid source ID")
		return
	}
	if !s.requireOwnedEntity(c, user, sourceID) {
		return
	}

	targetStr := c.PostForm("target_identifier")
	if targetStr == "" {
		s.renderError(c, http.StatusBadRequest, "Target is required")
		return
	}

	results, err := core.FindEntities(c.Request.Context(), s.db, user.ID, "", targetStr, false)
	if err != nil || len(results) == 0 {
		s.renderError(c, http.StatusNotFound, "No item found. Use the title, the short ID or the UUID.")
		return
	}
	targetID := results[0].ID

	if sourceID == targetID {
		s.renderError(c, http.StatusBadRequest, "An item cannot link to itself.")
		return
	}

	if err := links.AddLink(c.Request.Context(), s.db, sourceID, targetID, "user_defined"); err != nil {
		s.renderError(c, http.StatusInternalServerError, "Failed to create link")
		return
	}

	if c.GetHeader("HX-Request") == "true" {
		c.Header("HX-Refresh", "true")
		c.Status(http.StatusOK)
		return
	}
	c.Redirect(http.StatusSeeOther, localRedirectTarget(c, "/"))
}

func (s *Server) handleNoteDelete(c *gin.Context) {
	user := s.getUser(c)
	if user == nil {
		return
	}

	id, err := core.ParseUUID(c.Param("id"))
	if err != nil {
		s.renderError(c, http.StatusBadRequest, "Invalid ID")
		return
	}

	if err := core.SoftDeleteEntity(c.Request.Context(), s.db, user.ID, id, core.TypeNote); err != nil {
		s.respondNoteError(c, "Failed to delete note", err)
		return
	}

	if c.GetHeader("HX-Request") == "true" {
		c.Header("HX-Redirect", "/notes")
		c.Status(http.StatusOK)
		return
	}
	c.Redirect(http.StatusSeeOther, "/notes")
}

func (s *Server) handleNoteExportMD(c *gin.Context) {
	user := s.getUser(c)
	if user == nil {
		return
	}

	id, err := core.ParseUUID(c.Param("id"))
	if err != nil {
		s.renderError(c, http.StatusBadRequest, "Invalid ID")
		return
	}

	note, err := notes.GetNote(c.Request.Context(), s.db, id, user.ID)
	if err != nil {
		s.renderError(c, http.StatusNotFound, "Note not found")
		return
	}

	tags, _ := core.GetEntityTags(c.Request.Context(), s.db, user.ID, id)
	tagValues := make([]string, 0, len(tags))
	for _, t := range tags {
		tagValues = append(tagValues, t.Name)
	}

	frontMatterData := map[string]interface{}{
		"id":    id.String(),
		"title": note.Title,
		"path":  note.Path,
		"tags":  tagValues,
	}
	frontMatterBytes, err := yaml.Marshal(frontMatterData)
	if err != nil {
		s.renderError(c, http.StatusInternalServerError, "Failed to generate export metadata")
		return
	}

	finalOutput := "---\n" + string(frontMatterBytes) + "---\n\n" + note.MarkdownContent

	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s.md\"", note.Slug))
	c.Data(http.StatusOK, "text/markdown", []byte(finalOutput))
}

func (s *Server) handleNoteExportEPUB(c *gin.Context) {
	user := s.getUser(c)
	if user == nil {
		return
	}

	id, err := core.ParseUUID(c.Param("id"))
	if err != nil {
		s.renderError(c, http.StatusBadRequest, "Invalid ID")
		return
	}

	note, err := notes.GetNote(c.Request.Context(), s.db, id, user.ID)
	if err != nil {
		s.renderError(c, http.StatusNotFound, "Note not found")
		return
	}

	// Create temporaly file for EPUB
	tempFile, err := os.CreateTemp("", "atria-note-*.epub")
	if err != nil {
		s.renderError(c, http.StatusInternalServerError, "Failed to create temp file")
		return
	}
	tempPath := tempFile.Name()
	tempFile.Close()
	defer os.Remove(tempPath) // Delete after request is closed

	items := []core.EntitySummary{{ID: id, Title: note.Title, Type: core.TypeNote}}
	if err := export.ExportEPUB(c.Request.Context(), s.db, user.ID, items, tempPath); err != nil {
		s.renderError(c, http.StatusInternalServerError, "EPUB generation failed")
		return
	}

	c.FileAttachment(tempPath, note.Slug+".epub")
}

// respondNoteError answers 404 when the note does not exist, is deleted or
// belongs to another user, and 500 for any other error.
func (s *Server) respondNoteError(c *gin.Context, message string, err error) {
	if errors.Is(err, core.ErrNotFound) {
		s.renderError(c, http.StatusNotFound, "Note not found")
		return
	}
	s.respondError(c, http.StatusInternalServerError, message, err)
}
