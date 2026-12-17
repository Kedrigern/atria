# Atria: notes for agents

Atria is a Go web app with Gin, server-side templates and PostgreSQL. The architecture is in `docs/architecture/`. Start with `overview.md`. The server and the release process are in `../CLAUDE.md`.

## Tests

* The database tests need `TEST_DATABASE_URL` from `.env`. Without it, they are skipped.
* Run the tests one package at a time, as CI does:

  ```console
  go test ./... -p 1
  ```

  The packages share one test database. If they run at the same time, many tests fail without a bug.
* Write a web test as a scenario through the router. The helpers `asUser`, `postForm` and `getWithCookie` are in `internal/web/session_test.go`.

## Lint

Run the linter before a PR. Its version must match the version in `.github/workflows/test.yml`:

```console
golangci-lint run ./...
```

## Rules in the code

* Access rules: a SQL condition on `owner_id` or `visibility` belongs only in `internal/acl`. The guard test `TestAccessRulesLiveOnlyInPackageACL` fails for any other file, except the files in its list of files not moved yet. When you move a service, remove its file from the list. See `docs/architecture/permissions.md`, section 8.
* Not found: a record can be missing, deleted or owned by another user. In each case, return an error that matches `core.ErrNotFound`. `core.RequireAffected` and `core.NewNotFoundError` make such an error. Make the handler answer 404 for it, not 500. The note handlers show how (`respondNoteError`).

## Pull requests

1. Make a branch from `origin/main`.
2. Before you open the PR, let an independent subagent review the change. Fix its findings, or write in the PR why you did not.
3. Open the PR with the `gh` command from `../CLAUDE.md`, with `--assignee @me`.
4. Never merge. The user merges.
