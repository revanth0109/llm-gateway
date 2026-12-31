# Contributing

Small, focused changes are welcome.

## Before you send a change

1. Open an issue first for large changes, so we can agree on the design.
2. Keep one change per pull request.
3. Add or update tests for code changes.
4. Run the checks:

```bash
gofmt -l .
go vet ./...
go build ./...
go test ./...
```

`gofmt -l .` must print nothing. CI runs the same checks
(`.github/workflows/ci.yml`).

## Commit messages

- Use the imperative mood: "Add ...", "Fix ...", not "Added ...".
- Keep the first line under 72 characters.
- Say why the change is needed in the body.

## Pull requests

- Describe what changed, why, and how you tested it.
- Link the issue it fixes, if any.
- Do not put real API keys, tokens or private data in code, logs or
  screenshots.

## Code style

- Standard Go formatting (`gofmt`) and `go vet` must pass.
- Prefer the standard library. Add a dependency only when it is needed.
- Keep new features covered by tests.

By contributing, you agree that your work is licensed under the MIT License in
[LICENSE](LICENSE).
