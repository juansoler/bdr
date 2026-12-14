# Contributing to BDR Self-Hosted

> This is the canonical (English) version. Spanish version:
> [`CONTRIBUTING.es.md`](CONTRIBUTING.es.md) — the English version prevails in case of discrepancy.

Thanks for your interest. This project is accepted under the **Apache License 2.0**
(see [`LICENSE`](LICENSE)); every contribution is subject to its terms,
including the express patent grant.

## How to propose changes

1. Open an issue or discussion describing the problem or the proposal.
2. For significant design changes (new endpoints, contract changes,
   persistence), document the decision in `docs/adr/NNN-*.md`.
3. Fork, create a branch and open a PR against `main`.

### Sign-off (DCO)

Every commit must carry a sign-off certifying that you are entitled to
contribute it:

```bash
git commit -s   # adds "Signed-off-by: Your Name <email>"
```

## Quality requirements

- `make test` green (`go test ./...`).
- `go vet ./...` and `gofmt -w` with no diff.
- Panel: `npm run lint`, `npm run typecheck` in `apps/web` and `npm run build` without errors.
- New endpoints: contract test in `apps/server/internal/control/*_test.go`.
- Persistence changes: memory/file/postgres parity in `contract_test.go`.
- No references to third-party trademarks in code or docs.
- No real data: lab IPs, hostnames, domains or credentials.
  Use reserved ranges (`203.0.113.0/24`, `198.51.100.0/24`) or `.example`.

## Style

- Go: gofmt, idiomatic Go, comments in Spanish like the rest of the code.
- Panel: strict TypeScript, Tailwind, no new libraries unless justified
  in the PR.
- Commits: conventional commits (`feat:`, `fix:`, `docs:`, `chore:`…).

## Building the panel (only if you touch apps/web)

```bash
cd apps/web && npm install
NEXT_PUBLIC_API_BASE=  # in dev: NEXT_PUBLIC_API_BASE=http://127.0.0.1:8080 npm run dev
make web-build   # exports to apps/server/internal/webui/out
```

`make build` then compiles the `bdr-control` binary with the panel embedded.

See [`DEVELOPMENT.md`](DEVELOPMENT.md) for everything else.

## Reporting vulnerabilities

Not in an issue: see [`SECURITY.md`](SECURITY.md).
