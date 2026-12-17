# Permissions

Status: in progress. The built parts of the plan (section 11) are:

* PR 1: the principal.
* PR 2: API tokens and `atria token`.
* PR 3: the `/api/v1/` group with `GET /api/v1/me`.
* PR 4: token management on `/profile` with the expiry notice, and the admin view of all tokens on `/settings/tokens`.
* Phase 2: the package `internal/acl` with the articles, the notes, the search, the attachments, the tags, the general entity functions in `internal/core`, the links, the collections, the manuscripts, the tables, the e-books and RSS. No service outside `internal/acl` writes an access rule in SQL.

The API itself is described in [api.md](api.md).

This document describes how Atria decides who can do what. It covers the current model, the API tokens for agents and scripts, and the later move of the access rules to one place. MCP and OAuth are a later phase. The design keeps them possible, but this document does not specify them.

## 1. Problem

Users want an AI agent in a web chat (for example claude.ai) to work with their Atria. Two examples:

* "Make a manuscript of this book and upload it to Atria."
* "Look at my articles with the tag `dovolena` and summarize them."

Today a program cannot do this. Atria knows only two kinds of callers: a person behind Authelia and a person with a session cookie. Both have all the rights of the user. There is no way to give a program a part of these rights.

There is a second problem. The access rules are written directly in SQL in many places. Each service has its own `owner_id = $1` or `visibility IN ('users', 'public')` condition. A count on 2026-12-12 found 99 such conditions in 19 files. A change to the access model must find all of them, and one missed condition shows private data.

## 2. Terms

| Term | Meaning |
| --- | --- |
| Principal | The caller of one request: a user, how the user logged in, and the scopes. |
| Scope | One permitted kind of action on one kind of data, for example `articles:read`. |
| API token | A secret string that a program sends instead of a login. It belongs to one user and has a set of scopes. |
| ACL | Access control list. The rules that say which entities a user can read or change. |
| Owner | The user in `entities.owner_id`. |

## 3. Current model

```mermaid
flowchart LR
    Browser -->|HTTPS| Angie
    Angie -->|auth_request| Authelia
    Angie -->|Remote-Email header| Atria
    Browser -.->|atria_session cookie| Atria
    CLI[atria CLI] -->|DATABASE_URL| PG[(PostgreSQL)]
    Atria --> PG
```

The web server finds the user in this order (`internal/web/security.go`, `resolveRequestUser`):

1. The `Remote-Email` header. Atria uses it only from an address in `PROXY_ALLOWLIST`.
2. The `atria_session` cookie.
3. `ATRIA_USER`. Atria uses it only with `ATRIA_ENV=development`.

The CLI goes around the web server. It connects to the database and can act as any user.

The rules for entities are simple:

| Visibility | Owner | Other users of this Atria | Anyone with the link |
| --- | --- | --- | --- |
| `private` | read, write | none | none |
| `users` | read, write | read | none |
| `public` | read, write | read | read through `/public/...` |

Only the owner can change an entity. The role `admin` adds the user administration pages. It does not give access to the entities of other users.

## 4. Target model

Two independent layers decide each request. The result is their intersection.

```mermaid
flowchart TB
    R[Request] --> P[Principal: user + scopes]
    P --> S{Scope layer<br/>what kind of action?}
    P --> A{ACL layer<br/>which entity?}
    S -->|articles:read| OK
    A -->|owner or visibility| OK
    OK[Allowed only if both layers allow]
```

* The scope layer answers "can this caller do this kind of action at all". For example, a token with only `articles:read` cannot create a note.
* The ACL layer answers "can this user touch this entity". It is the current owner and visibility model.

A token can never have more rights than its user. A token only removes rights. The scope layer and the ACL layer do not know about each other. Thus a later change of the ACL, for example sharing with one person, does not change the tokens.

## 5. Principal

Every authenticated request gets one principal in the Gin context. It replaces `currentUser`.

```go
// Principal is the caller of one request.
type Principal struct {
	User    *core.User
	Source  core.AuthSource // proxy, local or token
	TokenID *uuid.UUID      // set only when Source is token
	Scopes  ScopeSet        // all scopes for proxy and local
}
```

A person in the browser gets all scopes. Thus the web UI keeps working without a change. Only a token principal has fewer scopes.

Today the field `core.User.AuthSource` holds how the user logged in. `Principal.Source` replaces it, and the field is removed from `core.User`, so that the source is stored in one place only.

## 6. API tokens

### 6.1 Data

```mermaid
erDiagram
    users ||--o{ api_tokens : owns
    api_tokens {
        uuid id PK
        uuid user_id FK
        text name
        bytea token_hash
        text token_prefix
        text[] scopes
        timestamp expires_at
        timestamp last_used_at
        timestamp revoked_at
        timestamp created_at
    }
```

* The token has the form `atria_` plus 32 random bytes in base64url. The prefix lets secret scanners find a leaked token.
* The database stores only the SHA-256 of the token, the same as the sessions table. A database leak does not give usable tokens.
* `token_prefix` holds the first characters of the token. The profile page shows it, so that the user can tell the tokens apart.
* Each token must have an expiry date. The default is 90 days and the maximum is 365 days. A token without expiry is not possible, not even for a script on the server.
* Atria warns the user before a token expires. From 14 days before the expiry, Atria shows a notice on every page and marks the token on `/profile`. `GET /api/v1/me` returns `expires_at`, so that a script can warn too. Atria has no e-mail sending today. An e-mail warning can come later.
* A revoke sets `revoked_at`. The row stays, so that the log can still name the token.
* When a user is deleted, the tokens are deleted (`ON DELETE CASCADE`).

### 6.2 Life of a token

```mermaid
sequenceDiagram
    actor U as User
    participant P as /profile
    participant DB as PostgreSQL
    U->>P: Name, scopes, expiry
    P->>DB: INSERT hash, prefix, scopes
    P-->>U: Full token, shown once
    Note over U: User copies it into the agent or script
    U->>P: Revoke
    P->>DB: UPDATE revoked_at
```

Atria shows the full token only once, right after it is made. Atria cannot show it again because it does not store it.

The user manages tokens on `/profile`. The list shows the name, the prefix, the scopes, the expiry and the last use. The CLI gets the same commands, for example `atria token create`, `atria token list` and `atria token revoke`.

### 6.3 Request with a token

```mermaid
sequenceDiagram
    participant C as Agent or script
    participant An as Angie
    participant At as Atria
    participant DB as PostgreSQL
    C->>An: GET /api/v1/me<br/>Authorization: Bearer atria_...
    Note over An: /api/v1/ has auth_request off
    An->>At: request
    At->>DB: find SHA-256(token)
    DB-->>At: user, scopes, expiry, revoked_at
    alt unknown, expired or revoked
        At-->>C: 401
    else valid
        At->>At: Principal(source = token)
        At->>At: scope check for the route
        At-->>C: 200 JSON
    end
```

Rules:

* Atria accepts tokens only on the new route group `/api/v1/`. The HTML pages and the current HTMX `/api/...` routes do not accept tokens.
* On `/api/v1/`, Atria ignores the cookie and the proxy headers. A request without a valid token gets `401`. Thus a browser session cannot call `/api/v1/` by accident, and the CSRF check is not necessary there.
* The current HTMX routes are in the group `auth.Group("/api")` in `internal/web/server.go`, which has the cookie and proxy middleware. The `/api/v1/` group must not be inside the `auth` group. It is a separate group on the engine with only the Bearer middleware.
* Angie lets `/api/v1/` through without Authelia, the same as `/public/`. Atria checks the token itself.
* Atria limits failed token attempts per client IP with the same kind of limiter as the login. Atria checks the token first: a valid token always works, and only invalid tokens from an address over the limit get `429`. Thus failures from a shared address (an agent platform, or the proxy itself when `TRUSTED_PROXIES` is wrong) cannot lock out the valid tokens behind it.
* Atria updates `last_used_at` at most once per minute per token, so that each request does not write to the database.
* Atria writes one log line per token request with the token ID, the route and the status. The log never contains the token.

The first phase has one endpoint: `GET /api/v1/me`. It returns the user and the scopes of the token. Its purpose is to test the infrastructure. The endpoints for data come in a later PR.

## 7. Scopes

### 7.1 Catalog

| Scope | Permits |
| --- | --- |
| `articles:read` | List, read and search saved articles. |
| `articles:write` | Save a URL, edit, archive, tag and attach files to articles. |
| `notes:read` | List, read and search notes and folders. |
| `notes:write` | Create and edit notes and folders, tag, link, attach files. |
| `manuscripts:read` | Read manuscripts and their metadata, export them (for example to EPUB). |
| `manuscripts:write` | Upload, create and edit manuscripts (Markdown). |
| `ebooks:read` | List and download e-books. |
| `ebooks:write` | Import and edit e-books. |
| `rss:read` | Read feeds and items. |
| `rss:write` | Add feeds, archive items. |
| `tables:read` | Read tables, export CSV. |
| `tables:write` | Create and edit tables. |
| `collections:read` | Read collections. |
| `collections:write` | Create and edit collections. |
| `tags:read` | List tags and the entities with a tag. |
| `tags:write` | Add and remove tags on entities. |

Rules:

* `X:write` includes `X:read`. An agent that creates a note must be able to read it back.
* An entity that a token creates is always `private`. The token cannot choose the visibility (section 7.2).
* To add or remove a tag, the token needs `tags:write` and the read scope of the entity type. For example, `tags:write` with `articles:read` lets an agent tag articles but not change their text. The ACL still applies: only the owner can change the tags of an entity. `tags:write` includes `tags:read`.
* A link or an attachment belongs to an entity. To change it, the token needs the write scope of that entity type.
* To make an e-book from a manuscript, the token needs `manuscripts:read` (the source) and `ebooks:write` (the new e-book).
* Search returns only the entity types that the token can read. A token with only `articles:read` does not find notes.
* `tags:read` shows the tag names and counts. To open an entity with the tag, the token also needs the read scope of its type.

### 7.2 What no token can do

These actions stay with a person in the browser or the CLI:

* Delete an entity.
* Change visibility. A token cannot make private data public.
* Rename, merge or delete a tag. These change the tags of all entities at once.
* Manage tokens.
* Administration: users, storage, RSS retention.

These limits make a leaked token or an agent that follows instructions hidden in an article less dangerous. If a real need comes up, a new scope can add one of these actions later.

### 7.3 Check in the code

Each `/api/v1/` route declares its scope:

```go
v1.GET("/articles", requireScope(ScopeArticlesRead), s.apiArticleList)
v1.POST("/manuscripts", requireScope(ScopeManuscriptsWrite), s.apiManuscriptCreate)
```

A test goes through all routes of the `/api/v1/` group. If a route has no `requireScope`, the test fails. Thus a new endpoint cannot be added without a decision about its scope.

## 8. One place for the ACL

This is phase 2. It is a refactoring without a change of behavior.

Today:

```mermaid
flowchart LR
    subgraph today ["Today: rule copied 99 times"]
        A1[articles] --> Q1["owner_id = $2 OR visibility IN (...)"]
        N1[notes] --> Q2["owner_id = $2 OR visibility IN (...)"]
        S1[search] --> Q3["owner_id = $2 OR visibility IN (...)"]
        X1[... 16 more files] --> Q4[...]
    end
```

Target:

```mermaid
flowchart LR
    subgraph target ["Target: rule in one package"]
        A2[articles] --> ACL
        N2[notes] --> ACL
        S2[search] --> ACL
        X2[...] --> ACL
        ACL[acl package<br/>CanRead / CanWrite / ReadableSQL] --> PG[(PostgreSQL)]
    end
```

The new package `internal/acl` holds two kinds of functions:

* `acl.ReadableSQL(alias, userParam)` and `acl.WritableSQL(alias, userParam)` return the `WHERE` condition for list queries. The condition stays in SQL, so that PostgreSQL can use the indexes.
* `acl.CanRead(ctx, db, userID, entityID)` and `acl.CanWrite(...)` answer for one entity.

Two more conditions keep today's queries without a change of behavior:

* `acl.OwnedSQL` selects the entities of the user, for example the inbox or the full view for the owner. Grants from section 9.1 do not change it.
* `acl.SharedSQL` selects the entities of other users that the user can read, for the read-only view.
* `acl.PublicSQL` selects the entities that anyone with the link can read.

Each function returns a condition in parentheses. Thus a later rule can add an `OR` without a change in the callers.

A function comes into the package with the first service that uses it. The first PR moves the articles and adds `OwnedSQL`, `WritableSQL`, `SharedSQL` and `PublicSQL`. The search adds `ReadableSQL`. The attachments add `AttachmentReadableSQL` and `AttachmentPublicSQL`: a file is also readable through an entity it is attached to.

The services move to these functions one by one, one PR per service. A guard test reads the Go source. If a file outside `internal/acl` contains `owner_id =` or `visibility IN` in SQL, the test fails. It works like the test `TestTemplatesHaveNoInlineJavaScript`. The guard test starts with a list of the files not yet moved. Each PR removes its file from the list.

After phase 2, a change of the ACL model touches one package.

## 9. Later phases

These phases are not part of this proposal. The design of phases 1 and 2 must not block them.

### 9.1 Sharing with one person

A new table `entity_grants` (entity, user, read or write) adds sharing with one user. A grant on a folder applies to the entities in it. Mostly `internal/acl` changes. The exception is `requireOwnedEntity` in `internal/web/handlers_entity.go`: it checks the owner in Go before tags, links and attachments change, and the guard test does not see it. It must then call `acl` too. An agent can then get its own user account, and the user shares one folder with it. This gives privacy per folder without tokens that are limited to a tag.

### 9.2 MCP and OAuth

A web agent connects to an MCP server (Model Context Protocol, the standard through which an agent calls tools) with OAuth. The user clicks "Connect" and approves the scopes on a page in Atria. The user never sees a token.

```mermaid
flowchart LR
    Agent[claude.ai connector] -->|OAuth: authorize| Consent[Atria consent page<br/>behind Authelia]
    Consent -->|choose scopes| T[(api_tokens<br/>client_id set)]
    Agent -->|Bearer token| MCP["/mcp"]
    MCP --> Principal --> Services
```

The OAuth tokens go into the same `api_tokens` table, with an extra `client_id` column. The MCP tools use the same scopes and the same principal as `/api/v1/`. Thus phase 1 is the base for MCP, and MCP adds no new permission model.

## 10. Security notes

* Prompt injection: an agent reads saved articles and RSS items, which are text from other people. Such text can contain instructions for the agent. The limits in section 7.2 keep the damage small. The user must give an agent only the scopes that the task needs.
* SSRF: with `articles:write` or `rss:write`, an agent gives Atria a URL to download. Hidden instructions can make it a URL of an internal service. The download already goes through `netutil.SafeHTTPClient`. It rejects loopback, private, link-local (with cloud metadata), CGNAT and other reserved ranges, checks every resolved address, and connects to the checked address, so DNS rebinding does not help. Redirects go through the same check. Only the CLI turns the check off (`AllowLocalKey`), and a token cannot reach the CLI. The API must keep using this client.
* A token in a chat or a log is a leak. The `atria_` prefix lets scanners find it. The user revokes it on `/profile`.
* `Authorization` headers must not go to the access log of Angie. Make sure that the log format of Angie does not include them.
* Offboarding: a token does not pass Authelia. When a person leaves, delete the user in Atria or revoke the tokens of the user on `/settings/tokens`. Removing the account only in Authelia leaves the tokens valid (open question 3).
* `TRUSTED_PROXIES` must contain the address from which Angie connects to Atria (in a container, its container address, not `127.0.0.1`). Otherwise all clients share the address of Angie for the token limiter.
* The `users` visibility means all users of this Atria. If an agent gets its own user account, it can read every entity with `users` visibility of every user. Section 9.1 fixes this with grants to one person.

## 11. Plan

| PR | Content | Changes behavior |
| --- | --- | --- |
| 1 | `Principal` in the Gin context instead of `currentUser`. All scopes for proxy and session. | No |
| 2 | Migration `api_tokens`, token service, CLI `atria token create/list/revoke`. | No |
| 3 | `/api/v1/` group, Bearer middleware, `requireScope`, route guard test, `GET /api/v1/me`. | Yes |
| 4 | Token management on `/profile`. | Yes |
| 5 | Angie: `/api/v1/` without Authelia, in the separate infrastructure repository. Check the log format. | Yes, on the server |
| 6+ | Phase 2: `internal/acl`, guard test, one service per PR. | No |

## 12. Open questions

1. How does Atria record what an agent did? A column `entities.created_by_token` shows only who created an entity, and it adds a column to a central table. A separate audit table shows every change:

   ```mermaid
   erDiagram
       entities ||--o{ entity_events : has
       api_tokens ||--o{ entity_events : made
       entity_events {
           bigint id PK
           uuid entity_id FK
           uuid user_id FK
           uuid token_id FK "null for a person"
           text action "create, update, tag, untag, attach, archive"
           jsonb detail "for example the tag name"
           timestamp created_at
       }
   ```

   Atria writes one row per change made with a token. It is an open point whether changes made by a person in the browser are also written, and how long the rows stay (for example 1 year). The entity detail and the token on `/profile` can show the list of changes. `entity_id` has `ON DELETE CASCADE`, and `token_id` stays valid after a revoke because the token row stays.
2. The failed attempts are limited per client IP. Since a valid token is never blocked (section 6.3), the limit slows down only invalid tokens. Is a limit per token prefix also useful?
3. `/api/v1/` does not go through Authelia. A user who loses access in Authelia (or LDAP) keeps a row in Atria, so the tokens of that user keep working until they expire. Today the admin must delete the user or revoke the tokens on `/settings/tokens` (section 10). Should Atria refuse the tokens of a proxy user who has not been seen through the proxy for some days?

Decided:

* A token always has an expiry (section 6.1).
* The admin sees the tokens of all users with the name, the prefix, the scopes, the expiry and the last use, and can revoke them (`/settings/tokens`). The admin never sees the full token and gets no access to the entities of the user. Atria logs each revoke by an admin.
