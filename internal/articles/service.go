package articles

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"

	"atria/internal/acl"
	"atria/internal/core"
	"atria/internal/netutil"

	htmltomarkdown "github.com/JohannesKaufmann/html-to-markdown"
	"github.com/PuerkitoBio/goquery"
	"github.com/go-shiori/go-readability"
	"github.com/gofrs/uuid/v5"
	"github.com/lib/pq"
)

// DuplicateArticleError is returned when saving an article would violate the
// unique (owner, type, title, parent) constraint on entities - typically
// because the source page's title could not be parsed correctly and
// collided with an already-saved entity of the same title.
type DuplicateArticleError struct {
	ExistingID    uuid.UUID
	ExistingTitle string
}

// ErrArticleNotFound is returned when an active article is not owned by the requested user.
var ErrArticleNotFound = core.NewUserError("article not found")

func (e *DuplicateArticleError) Error() string {
	return fmt.Sprintf("an entity titled %q already exists", e.ExistingTitle)
}

// ArticleSummary is a lightweight struct for listing articles.
type ArticleSummary struct {
	ID        uuid.UUID
	Title     string
	Domain    string
	CreatedAt time.Time
	CharCount int
	Tags      []string
}

// commentSectionTokens are exact id/class-name tokens (case-insensitive,
// after splitting on non-alphanumeric characters like "-"/"_") that
// identify elements wrapping reader comments/discussion threads (e.g. Czech
// "diskuze"/"diskuse", Disqus embeds, WordPress-style #comments). These
// elements are stripped before running readability, since a long discussion
// thread can otherwise out-score the actual article body and get extracted
// instead of it.
//
// Matching is done on whole tokens rather than substrings so that unrelated
// words merely containing one of these as a fragment (e.g. a "commentary"
// class for an opinion-piece article) aren't accidentally swept away too.
var commentSectionTokens = map[string]bool{
	"diskuze":  true,
	"diskuse":  true,
	"diskuzni": true,
	"diskusni": true,
	"disqus":   true,
	"comment":  true,
	"comments": true,
	"respond":  true, // WordPress' reply form, always adjacent to its comments
}

// tokenSplitter splits id/class attribute values into individual words,
// e.g. "clanky_diskuse" -> ["clanky", "diskuse"] or "js-comments" ->
// ["js", "comments"].
var tokenSplitter = regexp.MustCompile(`[^\p{L}\p{N}]+`)

// commentSectionHeadingLabels are common label texts for a lone heading
// element (e.g. <h2>Diskuze:</h2> or <div><h2>Comments</h2></div>) that
// typically introduces a comment/discussion container. When found
// immediately before an element removed by stripCommentSections, they're
// removed too, so a dangling "Diskuze:" label doesn't leak into the
// extracted article body.
var commentSectionHeadingLabels = map[string]bool{
	"diskuze":    true,
	"diskuse":    true,
	"komentare":  true,
	"comments":   true,
	"discussion": true,
}

// stripCommentSections removes elements that look like comment/discussion
// containers from the document, in place.
func stripCommentSections(doc *goquery.Document) {
	doc.Find("*").Each(func(i int, s *goquery.Selection) {
		id, _ := s.Attr("id")
		class, _ := s.Attr("class")
		combined := strings.ToLower(id + " " + class)
		for _, token := range tokenSplitter.Split(combined, -1) {
			if commentSectionTokens[token] {
				if prev := s.Prev(); prev.Length() > 0 {
					label := strings.ToLower(strings.TrimSpace(prev.Text()))
					label = strings.TrimRight(label, ": \t\n")
					if commentSectionHeadingLabels[label] {
						prev.Remove()
					}
				}
				s.Remove()
				return
			}
		}
	})
}

// flattenCodeBlocks fixes syntax-highlighted code blocks whose markup wraps
// every source line in its own block-level element (e.g. <pre><code><div>
// <p>...</p></div><div><p>...</p></div></code></pre>) instead of separating
// lines with a literal newline character. Some sites' syntax highlighters
// (and/or readability's own DOM cleanup) produce this shape. Left as-is, it
// loses all line breaks both in the plain-text extraction used for
// full-text search, and when the reader re-highlights the block client-side
// via `.textContent` (which, per spec, inserts no whitespace at block-
// element boundaries) - the whole snippet then collapses onto a single,
// unreadable line. Detected blocks are rewritten as plain text with real
// newlines between the original lines, which is exactly what a
// re-highlighting library expects anyway.
//
// Ordinary code blocks (plain text, or inline <span> tokens with no
// block-level line wrapping) have no <div>/<p> children and are left
// untouched, so this only ever affects the specific pattern it targets.
func flattenCodeBlocks(doc *goquery.Document) {
	doc.Find("pre").Each(func(i int, pre *goquery.Selection) {
		target := pre
		if code := pre.ChildrenFiltered("code"); code.Length() > 0 {
			target = code.First()
		}

		lines := target.ChildrenFiltered("div, p")
		if lines.Length() == 0 {
			return
		}

		var b strings.Builder
		lines.Each(func(j int, line *goquery.Selection) {
			if j > 0 {
				b.WriteString("\n")
			}
			b.WriteString(line.Text())
		})
		target.SetText(b.String())
	})
}

// normalizeForCompare lowercases s and strips everything but letters/digits,
// so titles like "OSEL.CZ" and domains like "osel.cz" can be compared
// regardless of punctuation and casing.
func normalizeForCompare(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// looksLikeSiteName reports whether title is empty or effectively just the
// site's domain/name (e.g. readability falling back to "OSEL.CZ" because the
// page's <title> tag has no recognizable headline segment). Such titles are
// unhelpful and prone to collide across different articles from the same
// domain, triggering the duplicate-title constraint.
func looksLikeSiteName(title, domain string) bool {
	nt := normalizeForCompare(title)
	if nt == "" {
		return true
	}
	if nt == normalizeForCompare(domain) {
		return true
	}
	if label := strings.SplitN(domain, ".", 2)[0]; nt == normalizeForCompare(label) {
		return true
	}
	return false
}

// fetchAndParseArticle fetches urlStr and runs processArticleHTML on it.
func fetchAndParseArticle(ctx context.Context, urlStr string) (*readability.Article, string, error) {
	body, parsedURL, err := fetchPage(ctx, urlStr)
	if err != nil {
		return nil, "", err
	}
	return processArticleHTML(body, parsedURL)
}

// maxPageBytes caps how much of a page is downloaded for extraction.
const maxPageBytes = 6 * 1024 * 1024

// fetchPage downloads urlStr through the SSRF-safe client. Non-2xx responses
// are errors, so an error page is never stored as the article.
func fetchPage(ctx context.Context, urlStr string) (string, *url.URL, error) {
	parsedURL, err := url.Parse(urlStr)
	if err != nil {
		return "", nil, core.NewUserError("invalid URL: %v", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, urlStr, nil)
	if err != nil {
		return "", nil, core.NewUserError("invalid URL: %v", err)
	}

	client := netutil.SafeHTTPClient()
	resp, err := client.Do(req)
	if err != nil && ctx.Err() == nil && !errors.Is(err, netutil.ErrBlockedAddress) {
		// The client poses as a browser, which bypasses some bot protection.
		// Other sites close the connection for exactly that reason, so try
		// once more as Atria itself.
		honest := req.Clone(ctx)
		honest.Header.Set("User-Agent", netutil.HonestUserAgent)
		resp, err = client.Do(honest)
	}
	if err != nil {
		return "", nil, core.NewUserError("failed to fetch URL: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return "", nil, core.NewUserError("failed to fetch URL: server responded %s", resp.Status)
	}

	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, maxPageBytes))
	if err != nil {
		return "", nil, fmt.Errorf("failed to read response body: %w", err)
	}
	return string(bodyBytes), parsedURL, nil
}

// processArticleHTML strips known lazy-loaded image and comment-section
// markup from htmlStr, then extracts the article with readability. If
// readability's title looks like just the site name (a common failure mode
// on pages whose <title> tag is "SiteName - Headline" but lack a matching
// <h1>), it falls back to the page's Open Graph / Twitter Card title.
//
// It's split out from fetchAndParseArticle so the parsing logic can be
// exercised directly in tests against saved HTML fixtures, without needing
// a live HTTP fetch.
func processArticleHTML(htmlStr string, parsedURL *url.URL) (*readability.Article, string, error) {
	domain := strings.TrimPrefix(parsedURL.Host, "www.")

	var ogTitle, twitterTitle string
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(htmlStr))
	if err == nil {
		doc.Find("img[src^='data:image/']").Each(func(i int, s *goquery.Selection) {
			s.RemoveAttr("src")
		})

		doc.Find("img").Each(func(i int, s *goquery.Selection) {
			if dataSrc, exists := s.Attr("data-src"); exists {
				s.SetAttr("src", dataSrc)
			} else if dataLazySrc, exists := s.Attr("data-lazy-src"); exists {
				s.SetAttr("src", dataLazySrc)
			}
		})

		stripCommentSections(doc)
		flattenCodeBlocks(doc)

		ogTitle, _ = doc.Find(`meta[property="og:title"]`).First().Attr("content")
		twitterTitle, _ = doc.Find(`meta[name="twitter:title"]`).First().Attr("content")

		if fixedHTML, err := doc.Html(); err == nil {
			htmlStr = fixedHTML
		}
	}

	parsedArticle, err := readability.FromReader(strings.NewReader(htmlStr), parsedURL)
	if err != nil {
		return nil, "", fmt.Errorf("failed to parse article: %w", err)
	}

	title := parsedArticle.Title
	if looksLikeSiteName(title, domain) {
		if ogTitle = strings.TrimSpace(ogTitle); ogTitle != "" && !looksLikeSiteName(ogTitle, domain) {
			title = ogTitle
		} else if twitterTitle = strings.TrimSpace(twitterTitle); twitterTitle != "" && !looksLikeSiteName(twitterTitle, domain) {
			title = twitterTitle
		}
	}
	if title == "" {
		title = "Untitled Article"
	}
	title = core.LimitRunes(title, core.MaxTitleLength)

	return &parsedArticle, title, nil
}

// CreateArticle fetches the URL, extracts content using readability, and saves it to the database.
func CreateArticle(ctx context.Context, db *sql.DB, ownerID uuid.UUID, urlStr string, userNote string) (*core.Entity, error) {
	// 1. Extract domain from URL (for clean display and filtering)
	parsedURL, err := url.Parse(urlStr)
	if err != nil {
		return nil, fmt.Errorf("invalid URL: %w", err)
	}
	domain := parsedURL.Host
	domain = strings.TrimPrefix(domain, "www.")

	// 2. Fetch and parse the article
	parsedArticle, title, err := fetchAndParseArticle(ctx, urlStr)
	if err != nil {
		return nil, err
	}

	// 3. Prepare data for the Entity table

	// Sanitize title for a safe slug
	slug := strings.ToLower(strings.ReplaceAll(title, " ", "-"))
	slug = strings.ReplaceAll(slug, "/", "-")
	slug = strings.ReplaceAll(slug, "\\", "-")
	slug = core.LimitRunes(slug, core.MaxSlugLength)

	entityID := core.NewUUID()
	now := time.Now().UTC()

	// 4. Save to database (Transaction)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to begin transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// ParentID is intentionally NULL - the article goes directly to the "Inbox"
	queryEntity := `
		INSERT INTO entities (id, owner_id, type, visibility, title, slug, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
	`
	_, err = tx.ExecContext(ctx, queryEntity,
		entityID, ownerID, core.TypeArticle, core.VisibilityPrivate, title, slug, now, now,
	)
	if err != nil {
		var pqErr *pq.Error
		if errors.As(err, &pqErr) && pqErr.Code == "23505" && pqErr.Constraint == "idx_unique_active_entity" {
			if existingID, findErr := findActiveEntityByTitle(ctx, db, ownerID, core.TypeArticle, title); findErr == nil {
				return nil, &DuplicateArticleError{ExistingID: existingID, ExistingTitle: title}
			}
		}
		return nil, fmt.Errorf("failed to insert entity: %w", err)
	}

	// Save article-specific data
	queryArticle := `
        INSERT INTO articles (id, original_url, domain, html_content, text_content, user_note)
        VALUES ($1, $2, $3, $4, $5, $6)
    `
	_, err = tx.ExecContext(ctx, queryArticle,
		entityID, urlStr, domain, parsedArticle.Content, parsedArticle.TextContent, userNote)
	if err != nil {
		return nil, fmt.Errorf("failed to insert article data: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("failed to commit transaction: %w", err)
	}

	return &core.Entity{
		ID:        entityID,
		OwnerID:   ownerID,
		Type:      core.TypeArticle,
		Title:     title,
		Slug:      slug,
		CreatedAt: now,
	}, nil
}

// findActiveEntityByTitle looks up the still-active entity that collides with
// the given owner/type/title/parent combination.
func findActiveEntityByTitle(ctx context.Context, db *sql.DB, ownerID uuid.UUID, entityType core.EntityType, title string) (uuid.UUID, error) {
	var id uuid.UUID
	query := `
		SELECT id FROM entities
		WHERE ` + acl.OwnedSQL("", 1) + ` AND type = $2 AND title = $3 AND parent_id IS NULL AND deleted_at IS NULL
		LIMIT 1
	`
	err := db.QueryRowContext(ctx, query, ownerID, entityType, title).Scan(&id)
	return id, err
}

// FindArticleByURL returns the entity for an existing article saved from the given URL.
func FindArticleByURL(ctx context.Context, db *sql.DB, ownerID uuid.UUID, urlStr string) (*core.Entity, error) {
	var e core.Entity
	query := `
		SELECT e.id, e.owner_id, e.type, e.title, e.slug, e.created_at
		FROM entities e
		JOIN articles a ON a.id = e.id
		WHERE ` + acl.OwnedSQL("e", 1) + `
		  AND a.original_url = $2
		  AND e.deleted_at IS NULL
		LIMIT 1
	`
	err := db.QueryRowContext(ctx, query, ownerID, urlStr).Scan(
		&e.ID, &e.OwnerID, &e.Type, &e.Title, &e.Slug, &e.CreatedAt,
	)
	if err == sql.ErrNoRows {
		return nil, core.NewUserError("article not found for url: %s", urlStr)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to find article by url: %w", err)
	}
	return &e, nil
}

// GetPublicArticle loads an active article that is available through a public link.
func GetPublicArticle(ctx context.Context, db *sql.DB, id uuid.UUID) (*core.Article, error) {
	query := `
		SELECT id, short_id, parent_id, owner_id, type, visibility, title, slug, path, created_at, updated_at, deleted_at,
		       original_url, domain, is_archived, user_note, html_content, text_content
		FROM articles_full_view
		WHERE id = $1 AND ` + acl.PublicSQL("") + `
	`
	var a core.Article
	err := db.QueryRowContext(ctx, query, id).Scan(
		&a.ID, &a.ShortID, &a.ParentID, &a.OwnerID, &a.Type, &a.Visibility, &a.Title, &a.Slug, &a.Path, &a.CreatedAt, &a.UpdatedAt, &a.DeletedAt,
		&a.OriginalURL, &a.Domain, &a.IsArchived, &a.UserNote, &a.HTMLContent, &a.TextContent,
	)
	if err == sql.ErrNoRows {
		return nil, core.NewUserError("public article not found")
	}
	if err != nil {
		return nil, fmt.Errorf("failed to fetch public article: %w", err)
	}
	return &a, nil
}

// GetSharedArticle loads an article of another user that is visible to all
// users of this Atria (visibility users or public), for a read-only view.
func GetSharedArticle(ctx context.Context, db *sql.DB, id, viewerID uuid.UUID) (*core.Article, error) {
	query := `
		SELECT id, short_id, parent_id, owner_id, type, visibility, title, slug, path, created_at, updated_at, deleted_at,
		       original_url, domain, is_archived, user_note, html_content, text_content
		FROM articles_full_view
		WHERE id = $1 AND ` + acl.SharedSQL("", 2) + `
	`
	var a core.Article
	err := db.QueryRowContext(ctx, query, id, viewerID).Scan(
		&a.ID, &a.ShortID, &a.ParentID, &a.OwnerID, &a.Type, &a.Visibility, &a.Title, &a.Slug, &a.Path, &a.CreatedAt, &a.UpdatedAt, &a.DeletedAt,
		&a.OriginalURL, &a.Domain, &a.IsArchived, &a.UserNote, &a.HTMLContent, &a.TextContent,
	)
	if err == sql.ErrNoRows {
		return nil, core.NewUserError("article not found")
	}
	if err != nil {
		return nil, fmt.Errorf("failed to fetch shared article: %w", err)
	}
	return &a, nil
}

// GetArticle loads the full article entity including content and metadata.
func GetArticle(ctx context.Context, db *sql.DB, id, ownerID uuid.UUID) (*core.Article, error) {
	query := `
		SELECT id, short_id, parent_id, owner_id, type, visibility, title, slug, path, created_at, updated_at, deleted_at,
		       original_url, domain, is_archived, user_note, html_content, text_content
		FROM articles_full_view
		WHERE id = $1 AND ` + acl.OwnedSQL("", 2) + `
	`
	var a core.Article
	err := db.QueryRowContext(ctx, query, id, ownerID).Scan(
		&a.ID, &a.ShortID, &a.ParentID, &a.OwnerID, &a.Type, &a.Visibility, &a.Title, &a.Slug, &a.Path, &a.CreatedAt, &a.UpdatedAt, &a.DeletedAt,
		&a.OriginalURL, &a.Domain, &a.IsArchived, &a.UserNote, &a.HTMLContent, &a.TextContent,
	)
	if err == sql.ErrNoRows {
		return nil, core.NewUserError("article not found")
	}
	if err != nil {
		return nil, fmt.Errorf("failed to fetch article: %w", err)
	}
	return &a, nil
}

// GetArticleText retrieves the plain text content of a saved article.
func GetArticleText(ctx context.Context, db *sql.DB, ownerID, articleID uuid.UUID) (string, error) {
	var content sql.NullString
	query := `SELECT a.text_content FROM articles a JOIN entities e ON e.id = a.id WHERE a.id = $1 AND ` + acl.OwnedSQL("e", 2)
	err := db.QueryRowContext(ctx, query, articleID, ownerID).Scan(&content)
	if err == sql.ErrNoRows {
		return "", core.NewUserError("article content not found")
	}
	if err != nil {
		return "", fmt.Errorf("failed to fetch article content: %w", err)
	}
	return content.String, nil
}

// GetArticleHTML retrieves the raw HTML content of a saved article.
func GetArticleHTML(ctx context.Context, db *sql.DB, ownerID, articleID uuid.UUID) (string, error) {
	var htmlContent sql.NullString
	query := `SELECT a.html_content FROM articles a JOIN entities e ON e.id = a.id WHERE a.id = $1 AND ` + acl.OwnedSQL("e", 2)
	err := db.QueryRowContext(ctx, query, articleID, ownerID).Scan(&htmlContent)
	if err == sql.ErrNoRows {
		return "", core.NewUserError("article content not found")
	}
	if err != nil {
		return "", fmt.Errorf("failed to fetch article HTML: %w", err)
	}
	return htmlContent.String, nil
}

// GetArticleMarkdown retrieves the HTML content and converts it to beautiful Markdown.
func GetArticleMarkdown(ctx context.Context, db *sql.DB, ownerID, articleID uuid.UUID) (string, error) {
	var htmlContent sql.NullString
	query := `SELECT a.html_content FROM articles a JOIN entities e ON e.id = a.id WHERE a.id = $1 AND ` + acl.OwnedSQL("e", 2)
	err := db.QueryRowContext(ctx, query, articleID, ownerID).Scan(&htmlContent)
	if err == sql.ErrNoRows {
		return "", core.NewUserError("article content not found")
	}
	if err != nil {
		return "", fmt.Errorf("failed to fetch article content: %w", err)
	}

	return HTMLToMarkdown(htmlContent.String)
}

// HTMLToMarkdown converts extracted article HTML to Markdown.
func HTMLToMarkdown(htmlContent string) (string, error) {
	converter := htmltomarkdown.NewConverter("", true, nil)
	markdown, err := converter.ConvertString(htmlContent)
	if err != nil {
		return "", fmt.Errorf("failed to convert HTML to Markdown: %w", err)
	}
	return markdown, nil
}

// ListArticles retrieves paginated, unarchived articles for the inbox.
func ListArticles(ctx context.Context, db *sql.DB, ownerID uuid.UUID, limit, offset int) ([]ArticleSummary, error) {
	query := `
			SELECT id, title, domain, created_at, char_count, tags
			FROM articles_inbox_view
			WHERE ` + acl.OwnedSQL("", 1) + `
			ORDER BY created_at DESC
			LIMIT $2 OFFSET $3
		`

	rows, err := db.QueryContext(ctx, query, ownerID, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("failed to list articles: %w", err)
	}
	defer rows.Close()

	var articlesList []ArticleSummary
	for rows.Next() {
		var a ArticleSummary
		if err := rows.Scan(&a.ID, &a.Title, &a.Domain, &a.CreatedAt, &a.CharCount, pq.Array(&a.Tags)); err != nil {
			return nil, fmt.Errorf("failed to scan article: %w", err)
		}
		articlesList = append(articlesList, a)
	}
	return articlesList, rows.Err()
}

// CountArticles returns the number of articles in the read-it-later inbox of the owner.
func CountArticles(ctx context.Context, db *sql.DB, ownerID uuid.UUID) (int, error) {
	var count int
	err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM articles_inbox_view WHERE `+acl.OwnedSQL("", 1), ownerID).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("failed to count articles: %w", err)
	}
	return count, nil
}

// DeleteArticle marks an active article as deleted without removing it from the database.
func DeleteArticle(ctx context.Context, db *sql.DB, ownerID, articleID uuid.UUID) error {
	result, err := db.ExecContext(ctx, `
		UPDATE entities
		SET deleted_at = CURRENT_TIMESTAMP
		WHERE id = $1 AND `+acl.WritableSQL("", 2)+` AND type = $3 AND deleted_at IS NULL
	`, articleID, ownerID, core.TypeArticle)
	if err != nil {
		return fmt.Errorf("failed to delete article: %w", err)
	}
	return requireArticle(result)
}

// requireArticle turns a change that matched no row into ErrArticleNotFound:
// the article does not exist, is deleted, or belongs to another user.
func requireArticle(result sql.Result) error {
	rows, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to confirm the article change: %w", err)
	}
	if rows == 0 {
		return ErrArticleNotFound
	}
	return nil
}

// ArchiveArticle marks an article as archived.
func ArchiveArticle(ctx context.Context, db *sql.DB, ownerID, articleID uuid.UUID) error {
	query := `
		UPDATE articles
		SET is_archived = TRUE
		WHERE id IN (
			SELECT id
			FROM entities
			WHERE id = $1 AND ` + acl.WritableSQL("", 2) + ` AND type = $3 AND deleted_at IS NULL
		)
	`
	result, err := db.ExecContext(ctx, query, articleID, ownerID, core.TypeArticle)
	if err != nil {
		return fmt.Errorf("failed to archive article: %w", err)
	}
	return requireArticle(result)
}

// RefetchArticle re-fetches the article content from its original URL and updates the database.
func RefetchArticle(ctx context.Context, db *sql.DB, ownerID, articleID uuid.UUID) error {
	var originalURL string
	err := db.QueryRowContext(ctx, `
		SELECT a.original_url
		FROM articles a
		JOIN entities e ON e.id = a.id
		WHERE a.id = $1 AND `+acl.WritableSQL("e", 2)+` AND e.deleted_at IS NULL`,
		articleID, ownerID).Scan(&originalURL)
	if err == sql.ErrNoRows {
		return ErrArticleNotFound
	}
	if err != nil {
		return fmt.Errorf("failed to find original URL: %w", err)
	}

	parsedArticle, title, err := fetchAndParseArticle(ctx, originalURL)
	if err != nil {
		return err
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	_, err = tx.ExecContext(ctx, "UPDATE entities SET title = $1, updated_at = NOW() WHERE id = $2 AND "+acl.WritableSQL("", 3), title, articleID, ownerID)
	if err != nil {
		return err
	}

	_, err = tx.ExecContext(ctx, "UPDATE articles SET html_content = $1, text_content = $2 WHERE id = $3",
		parsedArticle.Content, parsedArticle.TextContent, articleID)
	if err != nil {
		return err
	}

	return tx.Commit()
}

// UpdateUserNote update user note for the given article
func UpdateUserNote(ctx context.Context, db *sql.DB, ownerID, articleID uuid.UUID, userNote string) error {
	query := `
		UPDATE articles
		SET user_note = $1
		WHERE id IN (
			SELECT id FROM entities WHERE id = $2 AND ` + acl.WritableSQL("", 3) + ` AND type = $4 AND deleted_at IS NULL
		)
	`
	result, err := db.ExecContext(ctx, query, userNote, articleID, ownerID, core.TypeArticle)
	if err != nil {
		return fmt.Errorf("failed to update user note: %w", err)
	}
	return requireArticle(result)
}
