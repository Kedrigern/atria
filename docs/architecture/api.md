# API for agents and scripts (`/api/v1/`)

The `/api/v1/` group is the API for programs: AI agents, scripts, other services. The design and the reasons are in [permissions.md](permissions.md).

## Authentication

Every request sends an API token:

```http
GET /api/v1/me HTTP/1.1
Authorization: Bearer atria_...
```

* The user makes the token on `/profile` (section API tokens) or with `atria token create`. Atria shows it once.
* `/api/v1/` accepts only tokens. The session cookie and the proxy headers (`Remote-Email`) are ignored, so the group needs no CSRF token.
* A token does not open the HTML pages or the HTMX routes under `/api/...`.
* Behind Angie, `/api/v1/` must go around Authelia (`auth_request off`), the same as `/public/`. That configuration is in the infrastructure repository. The `/api/v1/` location should also clear the `Remote-*` headers; Atria ignores them there, but it costs nothing.
* `TRUSTED_PROXIES` must contain the address from which Angie connects, so that the limiter sees the real client address. With a wrong value all clients share one address.
* A token does not pass Authelia. When a person leaves, delete the user in Atria or revoke the tokens on `/settings/tokens`.

## Scopes

Each route needs one scope, for example `articles:read`. A write scope includes the read scope of the same kind. `atria token create --help` lists the scopes. The routes are declared in `apiV1Routes` in `internal/web/api_v1.go`, each with its scope; a test fails for a route that is not declared there.

## Errors

All errors are JSON with an `error` field.

| Status | `error` | Meaning |
| --- | --- | --- |
| 401 | `unauthorized` | No token, or the token is unknown, expired or revoked. The `WWW-Authenticate: Bearer` header says which. |
| 403 | `insufficient_scope` | The token is valid but lacks the scope in the `scope` field. |
| 429 | `too many failed attempts` | Too many invalid tokens from this IP address in 15 minutes. A valid token is never blocked. |

## Endpoints

### `GET /api/v1/me`

Any valid token. Returns the user and the token. `scopes` lists every scope the token permits, including the read scopes that its write scopes include. `expires_soon` is true 14 days before the expiry, so that a script can warn.

```json
{
  "user": {"id": "…", "email": "jana@example.com", "display_name": "Jana"},
  "token": {
    "id": "…",
    "name": "summarizer",
    "scopes": ["articles:read", "tags:read", "tags:write"],
    "expires_at": "2027-03-15T10:00:00Z",
    "expires_soon": false
  }
}
```

## Logging

Atria writes one log line per token request with the token ID, the method, the route and the status. The log never contains the token. Make sure that the access log of Angie does not log the `Authorization` header.
