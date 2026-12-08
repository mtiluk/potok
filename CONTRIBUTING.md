# Contributing to Potok

Thanks for taking the time to contribute. This guide covers how to build and test Potok locally, the code style we expect, and how to get a change merged.

## Project layout

| Path | What it is |
|---|---|
| `cmd/potok` | The client CLI |
| `cmd/potokd` | The self-hosted server |
| `internal/client` | Client logic: vaults, sync, keyring, config |
| `internal/server` | Server HTTP handlers and storage |
| `internal/protocol` | Types shared between client and server |
| `internal/version` | Build version information |
| `migrations/` | SQLite schema migrations (applied at server startup) |
| `web/` | Separate frontend project (pnpm, Vite) |

## Building and testing locally

You need **Go 1.25 or newer** (see `go.mod`).

```bash
git clone https://github.com/<your-user>/potok.git
cd potok
go build ./...
go vet ./...
go test ./...
```

These are the same three commands CI runs on Linux, Windows and macOS, so a change that passes them locally is much more likely to pass CI.

To run the server from source, set the variables listed in the README under "Configure", then:

```bash
ADDR=:8080 DATA_DIR=./data/blobs DATABASE_URL=./data/potok.db go run ./cmd/potokd
```

To check the container image, run `docker build -t potok-server .` and then `docker compose up -d`. CI builds the image and starts it with the same hardening settings as `docker-compose.yml` (read-only root filesystem, `--cap-drop ALL`, `no-new-privileges`), then checks health, registration, data persistence across a restart, and graceful shutdown.

The `web/` frontend is independent of the Go code. To work on it, run `pnpm install` and `pnpm build` inside `web/`.

## Code style

- Format Go code with `gofmt` (or `go fmt ./...`) before committing. Unformatted code fails review.
- Keep `go vet ./...` clean.
- Add or update tests in the same package as the code you change when behaviour changes. Bug fixes should include a test that fails without the fix.
- Keep changes focused: one logical change per pull request, and avoid unrelated reformatting.
- Do not add a dependency unless it is needed. Changes to `go.mod` should be justified in the pull request description.
- Errors returned to API clients must not leak internal details. Log the detail on the server and return a generic message.
- Keep the security model in mind: the server must never receive plaintext file contents or passphrases. See the README's Security section before changing sync or crypto code.

## Pull request process

We use the standard fork-and-pull workflow.

1. **Fork** the repository on GitHub, then clone your fork.
2. **Branch** from the default branch (`main`) with a descriptive name, for example `fix/conflict-copy-name` or `feat/vault-export`.
3. **Commit** in small, logical steps with clear messages. Use the imperative mood in the subject line, such as "Fix conflict copy naming on Windows".
4. **Verify** that `go build ./...`, `go vet ./...` and `go test ./...` pass.
5. **Push** your branch to your fork and **open a pull request** against `main` of the upstream repository.
6. In the description, explain what changed and why, and how you tested it. Link the issue it resolves, e.g. `Closes #73`.
7. **Review:** a maintainer will review the change. Respond to comments by pushing new commits to the same branch. Please do not force-push while a review is in progress unless a maintainer asks you to.
8. Once CI is green and the review is approved, a maintainer merges the pull request.

If you are unsure whether a change is wanted, open an issue first to discuss the approach. This saves time for both you and the maintainers.

## Reporting bugs and requesting features

Open an issue on GitHub. For bugs, include the Potok version (the commit or release you built), your operating system, the command you ran, and the output you saw. Do not include passphrases, API keys, or the contents of your vault.
