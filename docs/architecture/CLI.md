# Atria - Command Line Interface (CLI)

The Atria CLI is a unified tool for managing the database, administering users, and interacting with the personal knowledge base directly from the terminal.

## Design Pattern
The CLI uses a standard `<resource> <action>` pattern:
`atria <resource> <action> [arguments] [flags]`

## Global Flags
For commands that manipulate personal data (articles, notes, tags), a user context is required. This is provided via a global flag:
* `-u, --user <email|uuid>` : Specifies the owner of the content.
*(Note: Can be omitted if the `ATRIA_USER` environment variable is set).*

---

## 1. System & Database Administration (`db`)
Used for infrastructure operations. No user context required.

* `atria db ping`
  Verifies the connection to the PostgreSQL database.
* `atria db migrate`
  Applies all pending database migrations (Goose).
* `atria db dump`
  Exports the current database state (useful for backups).
* `atria db drop --force`
  Drops all tables and resets the database (used heavily in dev/test environments).

## 2. User Administration (`user`)
Used to manage instance accounts and access. No user context required.

* `atria user add <email> --name="John Doe" --role=admin`
  Creates a new user account and prompts for a password.
* `atria user list`
  Outputs a tabular list of all users on the instance.
* `atria user show <email|uuid>`
  Displays detailed information about a specific user.
* `atria user role <email|uuid> <user|admin>`
  Changes the permission role of an existing user.

### API tokens (`token`)
Tokens for agents and scripts. They work on the user given by `--user` or `ATRIA_USER`. See `docs/architecture/permissions.md`.

* `atria token create <name> --scope=SCOPE... [--days=90]`
  Creates a token and prints it once; Atria stores only its hash. Repeat `--scope` or separate the scopes with commas. A token expires after at most 365 days. `atria token create --help` lists the scopes.
* `atria token list [--format=table|csv|json]`
  Lists the tokens with their prefix, scopes, status (active, expires soon, expired, revoked), expiry and last use. It never shows the token itself.
* `atria token revoke <id|short id|name>`
  Revokes a token. The row stays, so the list still shows it.

---

## 3. Content Management (Domain Specific)
*These commands require the `-u` flag or `ATRIA_USER` env variable.*

### Articles & Read-it-Later (`article`)
* `atria article list [--format=table|csv|json]`
  Lists saved articles (Inbox). Supports different output formats for easy scripting.
* `atria article add <url>`
  Fetches the URL, runs Readability extraction, and saves it to the Inbox.
* `atria article show <uuid>`
  Displays the extracted text and metadata of the article.

### Knowledge Base (`note`)
* `atria note list [--format=table|csv|json]`
  Lists existing notes in the knowledge base.
* `atria note add <"Title"> [--path="/virtual/path"] [--tags="..."] [--file=<local_path>]`
  Creates a new note with the specified title. Missing parent folders in `--path` are created automatically.
  Examples:
  - Inline content: `echo "My quick thought" | atria note add "Quick thought" --path="/inbox"`
  - From file: `atria note add "Solar setup" --path="/home/solar" --file=./draft.md`
* `atria note show <uuid|short-uuid|"Title"> [--path="/virtual/path"]`
  Displays the raw markdown content of a specific note. 
  Resolution order:
  1. Exact UUID match.
  2. Prefix UUID match (Git-style short UUID, e.g., `550e840`).
  3. Title match across the ENTIRE knowledge base (Option II). If `--path` is provided, it narrows down the search.
  4. If multiple notes share the same title (or short UUID), the command fails safely and outputs a disambiguation list (UUID + Path) so the user can re-run the command with a specific identifier.
* `atria note export <uuid|short-uuid|"Title"> [--path="/virtual/path"] --out=<local_directory>`
  Exports a note or an entire folder hierarchy to the local filesystem.
  - Generates `.md` files containing the raw markdown content.
  - Recreates the virtual folder structure as physical directories inside the specified `--out` directory.
* `atria note rm <uuid|short-uuid|"Title"> [--path="/virtual/path"] [--recursive]`
  Deletes a note or folder. 
  - If the target is a single note, it deletes it.
  - If the target is a folder, the command will fail safely UNLESS the `--recursive` (or `-r`) flag is provided. This prevents accidental mass deletion.

### Markdown check (`check`)
* `atria check <file.md> [<file.md> ...]`
  Checks Markdown files of converted books without a database or a user. It reports headings that skip a level, footnotes without a definition, gaps in the page markers and words broken across lines. A page marker starts its page of the original: `<!-- 15 -->` or `<!-- page 41 (pdf 38) -->`. The marker `<!-- page ? (pdf 12) -->` is a page with an unknown number. It prints the chapters, footnotes, standard pages and original pages, then each warning with its line. YAML front matter is skipped. Warnings do not change the exit status. See `docs/architecture/manuscripts.md` §3 and §3a.

### Manuscripts (`manuscript`)
Books stored as Markdown files, one file per book. See `docs/architecture/manuscripts.md`.

* `atria manuscript import <file.md> [<file.md> ...] [--path=/books] [--replace]`
  Imports the files into the folder and prints the check of each file, as `atria check` does. Atria keeps each file exactly as it is. The title comes from the front matter, then from the first `#` heading, then from the file name. The author and the language come from the front matter (`author`, `lang`). If a manuscript with the same title is in the folder, the file is not imported. With `--replace`, the file replaces the content of that manuscript, and its ID, tags and links stay. A file that fails does not stop the other files.
* `atria manuscript list [--format=table|csv|json]`
  Lists the manuscripts with their folder, author, language and standard pages.
* `atria manuscript show <uuid|short-uuid|"Title">`
  Prints the Markdown file of a manuscript.
* `atria manuscript export <uuid|short-uuid|"Title"> [--format=epub|docx|pdf|md] [--out=FILE]`
  Writes the manuscript to a file. The EPUB has the pages of the original as a page list. DOCX and PDF need pandoc, and PDF also typst. They show the pages of the original in brackets, for example `[15]`.
* `atria manuscript publish <uuid|short-uuid|"Title">`
  Makes a new e-book from the manuscript, with its title, author and language.
* `atria manuscript rename <uuid|short-uuid|"Title"> <new title>` and `atria manuscript rm <uuid|short-uuid|"Title">`
  Renames a manuscript or moves it to the trash.

### Collections (`collection`)
Lists of e-books and manuscripts, for example a book series. See `docs/architecture/collections.md`.

* `atria collection create <title> [--order=manual|title|author|added] [--description=TEXT]`
  Creates an empty collection. A manual order numbers the items.
* `atria collection list [--format=table|csv|json]` and `atria collection show <collection>`
  Lists the collections, or the items of one collection in its order.
* `atria collection add <collection> <item>...`
  Adds e-books or manuscripts to the end of the collection.
* `atria collection move <collection> <item> <up|down>`
  Moves an item of a manual collection one place.
* `atria collection remove <collection> <item>`, `atria collection rename <collection> <new title>`, `atria collection rm <collection>`
  Takes an item out, renames the collection, or moves the collection to the trash. The items stay.

### Spreadsheets (`table` or alias `tab`)
* `atria table list`
  Lists all saved tabular data embedded in the knowledge base.
* `atria table show <uuid> [--format=csv]`
  Displays the table content. Easily exportable to CSV using the format flag.

### RSS Feeds (`rss`)
* `atria rss list`: Lists all subscribed feeds, including their health status (`last_fetch_status`) and last sync time.
* `atria rss fetch`: Manually triggers the background worker to pull updates for all pending feeds.
* `atria rss show [--format=table|json|csv] [-l, --long]`: Displays the **Triage (unread items)**. 
    * Default view shows the 8-char **Item ID suffix**.
    * `--long` flag displays full URLs and Feed IDs.
* `atria rss save <item-id-suffix>`: The core bridge. Converts an RSS item into a permanent `article`, runs readability extraction, and marks the item as read.
* `atria rss rm <feed-id-suffix>`: Removes the feed subscription (and its metadata).
---

## 4. Bulk Exports (`export`)
* `atria export epub <uuid1> <uuid2> ...`
  Bundles the specified articles into an EPUB file for e-ink readers. 
  *(Note: The CLI will automatically validate the entity types and safely skip UUIDs that are not articles or note).*
