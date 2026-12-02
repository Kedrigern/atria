package core

import (
	"strings"
	"time"

	"github.com/gofrs/uuid/v5"
)

// ==========================================
// ENUMS
// ==========================================

type Role string

const (
	RoleUser  Role = "user"
	RoleAdmin Role = "admin"
)

type Visibility string

const (
	VisibilityPrivate Visibility = "private"
	VisibilityUsers   Visibility = "users"
	VisibilityPublic  Visibility = "public"
)

type EntityType string

const (
	TypeNote        EntityType = "note"
	TypeArticle     EntityType = "article"
	TypeRSS         EntityType = "rss"
	TypeSpreadsheet EntityType = "spreadsheet"
	TypeFolder      EntityType = "folder"
	TypeEbook       EntityType = "ebook"
	TypeManuscript  EntityType = "manuscript"
	TypeCollection  EntityType = "collection"
)

type AuthSource string

const (
	AuthSourceProxy AuthSource = "proxy"
	AuthSourceLocal AuthSource = "local"
)

// ==========================================
// DOMAIN MODELS
// ==========================================

// USER

type User struct {
	ID           uuid.UUID  `json:"id" db:"id"`
	DisplayName  string     `json:"display_name" db:"display_name"`
	Email        string     `json:"email" db:"email"`
	PasswordHash string     `json:"-" db:"password_hash"` // JSON tag "-" guard that password is never showed
	Role         Role       `json:"role" db:"role"`
	AuthSource   AuthSource `json:"-" db:"-"`
	Preferences  UserPreferences
	LastLoginAt  *time.Time `json:"last_login_at,omitempty" db:"last_login_at"`
	CreatedAt    time.Time  `json:"created_at" db:"created_at"`
}

// UserPreferences
type UserPreferences struct {
	Theme              string                 `json:"theme"`
	PaginationSize     int                    `json:"pagination_size"`
	RSSInlineDetails   bool                   `json:"rss_inline_details"`
	ArticleImages      string                 `json:"article_images"`
	FontSize           int                    `json:"font_size"`            // Percentage scale applied to html root font-size (e.g. 100 = default, 130 = 30% larger).
	CryptogramFontSize int                    `json:"cryptogram_font_size"` // Percentage scale of the cryptogram board, separate from FontSize.
	DomainOverrides    map[string]DomainPrefs `json:"domain_overrides"`
	DefaultDashboard   *uuid.UUID             `json:"default_dashboard_id,omitempty"`
	HiddenSections     []string               `json:"hidden_sections,omitempty"` // Keys from Sections that the menu and the home page leave out.
}

// Section is a part of Atria that a user can leave out of the menu and the home page.
// A hidden section still works by its address.
type Section struct {
	Key   string
	Title string
	// Path is the address of the list page of the section.
	Path string
}

// Area groups sections in the menu: one menu item, with the sections as tabs.
// See docs/architecture/navigation.md.
type Area struct {
	Key   string
	Title string
	Icon  string // the name after "icon-" in style.css
	// BottomBar puts the area into the bottom bar on phones.
	BottomBar bool
	Sections  []Section
}

// Areas lists the areas of the menu in menu order, with their sections in tab order.
var Areas = []Area{
	{Key: "reading", Title: "Reading", Icon: "book-open", BottomBar: true, Sections: []Section{
		{Key: "rss", Title: "RSS", Path: "/rss"},
		{Key: "read", Title: "Read-it-later", Path: "/read"},
	}},
	{Key: "library", Title: "Library", Icon: "book", BottomBar: true, Sections: []Section{
		{Key: "ebooks", Title: "E-books", Path: "/ebooks"},
		{Key: "collections", Title: "Collections", Path: "/collections"},
		{Key: "manuscripts", Title: "Manuscripts", Path: "/manuscripts"},
	}},
	{Key: "knowledge", Title: "Knowledge", Icon: "edit", BottomBar: true, Sections: []Section{
		{Key: "notes", Title: "Notes", Path: "/notes"},
		{Key: "tables", Title: "Tables", Path: "/tables"},
	}},
	{Key: "games", Title: "Games", Icon: "dice", Sections: []Section{
		{Key: "games", Title: "Games", Path: "/games"},
	}},
}

// Sections lists the sections a user can hide, in menu order.
var Sections = func() []Section {
	var all []Section
	for _, a := range Areas {
		all = append(all, a.Sections...)
	}
	return all
}()

// VisibleAreas returns the areas with only the sections that are not hidden.
// An area without visible sections is left out.
func VisibleAreas(hidden map[string]bool) []Area {
	var areas []Area
	for _, a := range Areas {
		var sections []Section
		for _, s := range a.Sections {
			if !hidden[s.Key] {
				sections = append(sections, s)
			}
		}
		if len(sections) > 0 {
			a.Sections = sections
			areas = append(areas, a)
		}
	}
	return areas
}

// Href is the address of the menu item: the first visible section.
func (a Area) Href() string { return a.Sections[0].Path }

// Paths lists the section addresses of the area, separated by spaces, for
// the script that marks the active menu item.
func (a Area) Paths() string {
	paths := make([]string, len(a.Sections))
	for i, s := range a.Sections {
		paths[i] = s.Path
	}
	return strings.Join(paths, " ")
}

// AreaOf returns the visible area whose section has the given list path.
func AreaOf(areas []Area, path string) (Area, bool) {
	for _, a := range areas {
		for _, s := range a.Sections {
			if s.Path == path {
				return a, true
			}
		}
	}
	return Area{}, false
}

// HiddenSectionSet returns the hidden sections as a set, for templates.
func (p UserPreferences) HiddenSectionSet() map[string]bool {
	set := make(map[string]bool, len(p.HiddenSections))
	for _, key := range p.HiddenSections {
		set[key] = true
	}
	return set
}

// DefaultPreferences returns the baseline user preferences.
func DefaultPreferences() UserPreferences {
	return UserPreferences{
		Theme:              "system",  // Follow OS theme.
		PaginationSize:     30,        // Items per page.
		RSSInlineDetails:   true,      // Show inline RSS content.
		ArticleImages:      "replace", // Enhanced image fetching.
		FontSize:           100,       // 100% = browser default size.
		CryptogramFontSize: 100,       // 100% = the default size of the cryptogram board.
		DomainOverrides:    make(map[string]DomainPrefs),
	}
}

// ENTITY

// Entity represents the core polymorphic record in Atria.
type Entity struct {
	ID         uuid.UUID  `json:"id" db:"id"`
	ShortID    string     `json:"short_id" db:"short_id"`
	ParentID   *uuid.UUID `json:"parent_id,omitempty" db:"parent_id"` // Pointer, because it can be NULL (root)
	OwnerID    uuid.UUID  `json:"owner_id" db:"owner_id"`
	Type       EntityType `json:"type" db:"type"`
	Visibility Visibility `json:"visibility" db:"visibility"`
	Title      string     `json:"title" db:"title"`
	Slug       string     `json:"slug" db:"slug"`
	Path       string     `json:"path"`

	// Pessimistic Locking
	LockedBy *uuid.UUID `json:"locked_by,omitempty" db:"locked_by"`
	LockedAt *time.Time `json:"locked_at,omitempty" db:"locked_at"`

	UpdatedBy *uuid.UUID `json:"updated_by,omitempty" db:"updated_by"`
	CreatedAt time.Time  `json:"created_at" db:"created_at"`
	UpdatedAt time.Time  `json:"updated_at" db:"updated_at"`
	DeletedAt *time.Time `json:"deleted_at,omitempty" db:"deleted_at"` // Soft delete
}

// ARTICLE

type Article struct {
	Entity
	ID          uuid.UUID `json:"id" db:"id"` // Always Entity.ID
	OriginalURL string    `json:"original_url" db:"original_url"`
	Domain      string    `json:"domain" db:"domain"`
	IsArchived  bool      `json:"is_archived" db:"is_archived"`
	UserNote    *string   `json:"user_note,omitempty" db:"user_note"`
	HTMLContent *string   `json:"html_content,omitempty" db:"html_content"`
	TextContent *string   `json:"text_content,omitempty" db:"text_content"`
}

// Article DomainPrefs solves specific settings for domain
type DomainPrefs struct {
	ArticleImages string `json:"article_images"` // "replace", "strip", "link"
}

// EBOOK

type Ebook struct {
	Entity
	ID                uuid.UUID  `json:"id" db:"id"`
	Description       *string    `json:"description,omitempty" db:"description"`
	Author            *string    `json:"author,omitempty" db:"author"`
	Language          *string    `json:"language,omitempty" db:"language"`
	CoverAttachmentID *uuid.UUID `json:"cover_attachment_id,omitempty" db:"cover_attachment_id"`
	EPUBAttachmentID  uuid.UUID  `json:"epub_attachment_id" db:"epub_attachment_id"`
	GeneratedAt       time.Time  `json:"generated_at" db:"generated_at"`
}

// RSS

type RSSFilterRules struct {
	IncludeKeywords []string `json:"include_keywords,omitempty"`
	ExcludeKeywords []string `json:"exclude_keywords,omitempty"`
}

type RSSFeed struct {
	ID                 uuid.UUID `json:"id" db:"id"`
	FeedURL            string    `json:"feed_url" db:"feed_url"`
	SiteURL            *string   `json:"site_url,omitempty" db:"site_url"`
	EtagHeader         *string   `json:"etag_header,omitempty" db:"etag_header"`
	LastModifiedHeader *string   `json:"last_modified_header,omitempty" db:"last_modified_header"`
	NextFetchAt        time.Time `json:"next_fetch_at" db:"next_fetch_at"`

	// Add these diagnostic fields to match the V1 schema
	LastFetchedAt   *time.Time `json:"last_fetched_at,omitempty" db:"last_fetched_at"`
	LastFetchStatus *int       `json:"last_fetch_status,omitempty" db:"last_fetch_status"`
	LastFetchError  *string    `json:"last_fetch_error,omitempty" db:"last_fetch_error"`

	HTTPAuthType     *string        `json:"http_auth_type,omitempty" db:"http_auth_type"`
	HTTPAuthUsername *string        `json:"http_auth_username,omitempty" db:"http_auth_username"`
	HTTPAuthToken    *string        `json:"http_auth_token,omitempty" db:"http_auth_token"`
	FilterRules      RSSFilterRules `json:"filter_rules"`
}

type FeedSummary struct {
	ID              uuid.UUID
	Title           string
	FeedURL         string
	SiteURL         *string
	LastFetchedAt   *time.Time
	LastFetchStatus *int
	LastFetchError  *string
}

// RSSItem represents a single entry from a feed for triage.
type RSSItem struct {
	ID          uuid.UUID  `json:"id"`
	FeedID      uuid.UUID  `json:"feed_id"`
	SourceName  string     `json:"source_name"`
	Title       string     `json:"title"`
	Link        string     `json:"link"`
	Description string     `json:"description"`
	Content     string     `json:"content"`
	PublishedAt time.Time  `json:"published_at"`
	CreatedAt   time.Time  `json:"created_at"`
	ReadAt      *time.Time `json:"read_at,omitempty"`
	// ContentPrunedAt is set once the retention job cleared Content and
	// Description of this read item.
	ContentPrunedAt *time.Time `json:"content_pruned_at,omitempty"`
}

// NOTE

type Note struct {
	Entity
	ID              uuid.UUID `json:"id" db:"id"`
	Icon            *string   `json:"icon,omitempty" db:"icon"`
	MarkdownContent string    `json:"markdown_content" db:"markdown_content"`
}

type Tag struct {
	ID          uuid.UUID `json:"id" db:"id"`
	OwnerID     uuid.UUID `json:"owner_id" db:"owner_id"`
	Name        string    `json:"name" db:"name"`
	Description *string   `json:"description,omitempty" db:"description"`
	Color       *string   `json:"color,omitempty" db:"color"`
	Icon        *string   `json:"icon,omitempty" db:"icon"`
	IsSystem    bool      `json:"is_system" db:"is_system"`
	UsageCount  int       `json:"usage_count" db:"usage_count"`
}

type Attachment struct {
	ID         uuid.UUID  `json:"id" db:"id"`
	OwnerID    uuid.UUID  `json:"owner_id" db:"owner_id"`
	Filename   string     `json:"filename" db:"filename"`
	MimeType   string     `json:"mime_type" db:"mime_type"`
	SizeBytes  int        `json:"size_bytes" db:"size_bytes"`
	FileHash   string     `json:"file_hash" db:"file_hash"`
	DiskPath   string     `json:"disk_path" db:"disk_path"`
	Visibility Visibility `json:"visibility" db:"visibility"`
	UpdatedBy  *uuid.UUID `json:"updated_by,omitempty" db:"updated_by"`
	CreatedAt  time.Time  `json:"created_at" db:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at" db:"updated_at"`
	DeletedAt  *time.Time `json:"deleted_at,omitempty" db:"deleted_at"`
	LinkCount  int        `json:"link_count" db:"-"`
}
