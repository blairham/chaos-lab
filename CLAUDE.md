# CLAUDE.md

@AGENTS.md

<!-- AGENTS.md is the cross-tool source of truth; durable project context goes there, not here. -->

## Claude Code-specific notes

- **Slash commands:** `/check`: build, vet, gofumpt and the race tests of the packages the change
  touches. The full suite is CI's; lint is the commit hook's.
- `.claude/settings.json` allows the cheap local loop: `make build`, `make examples`, `make proto`,
  `go build`, `go vet`, narrowed `go test`, `go mod tidy`, gofumpt and read-only `git`.
- Workflow (worktrees, branches, commits) follows `~/Developer/github.com/blairham/AGENTS.md`.
- The repo sits under `~/Developer/github.com/blairham/` but is **not** a member of any `go.work`,
  so bare `go build` / `go test` work with no prefix.
