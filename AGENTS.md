# Atria: notes for agents

Atria is a Go web app with Gin, server-side templates and PostgreSQL. The architecture is in `docs/architecture/`. Start with `overview.md`. The server and the release process are in `../CLAUDE.md`.

## Tests

* The database tests need `TEST_DATABASE_URL` from `.env`. Without it, they are skipped.
* `TEST_DATABASE_URL` must point to a throwaway database whose name contains `test`. The tests delete all data in it. If the name has no `test`, or the URL is the same as `DATABASE_URL`, the tests fail.
* Run the tests one package at a time, as CI does:

  ```console
  go test ./... -p 1
  ```

  The packages share one test database. If they run at the same time, many tests fail without a bug.
* Write a web test as a scenario through the router. The helpers `asUser`, `postForm` and `getWithCookie` are in `internal/web/session_test.go`.

## Lint

Run the linter and the vulnerability check before a PR, as CI does. The versions must match the versions in `.github/workflows/test.yml`:

```console
golangci-lint run ./...
go run golang.org/x/vuln/cmd/govulncheck@v1.9.0 ./...
```

If `golangci-lint` is not installed, run it with `go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0 run ./...`.

## Rules in the code

* Access rules: a SQL condition on `owner_id` or `visibility` belongs only in `internal/acl`. The guard test `TestAccessRulesLiveOnlyInPackageACL` fails for any other file, except the files in its list of files not moved yet. When you move a service, remove its file from the list. See `docs/architecture/permissions.md`, section 8.
* Not found: a record can be missing, deleted or owned by another user. In each case, return an error that matches `core.ErrNotFound`. `core.RequireAffected` and `core.NewNotFoundError` make such an error. Make the handler answer 404 for it, not 500. For an example, see `respondNoteError` in `internal/web/handlers_note.go`.
* Templates: the Content Security Policy forbids inline JavaScript. Put the code in `internal/web/static/app.js`. The guard test is `TestTemplatesHaveNoInlineJavaScript`.

## Pull requests

1. Make a branch from `origin/main`.
2. Before you open the PR, let an independent subagent review the change. Fix its findings, or write in the PR why you did not.
3. Open the PR with the `gh` command from `../CLAUDE.md`, with `--assignee @me`.
4. Never merge. The user merges.
