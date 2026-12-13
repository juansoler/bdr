<!-- Conventional commit subject (feat/fix/docs/chore…), DCO sign-off on every commit
     (git commit -s) and green tests are required. Keep PRs focused. -->

## What

<!-- What does this PR change? -->

## Why

<!-- Problem, issue link, or motivation. -->

## How tested

- [ ] `go build ./...`
- [ ] `go test ./...` (and `make web-build && go test ./apps/server/internal/webui/` if the panel changed)
- [ ] `gofmt -l apps packages internal cmd tools` clean
- [ ] Panel touched: `npm run build` in apps/web passes
- [ ] Docs/CHANGELOG updated if user-facing

## DCO

By submitting this PR I confirm my commits carry a `Signed-off-by` trailer (DCO, Apache-2.0).
