# CLAUDE.md

@AGENTS.md

<!--
AGENTS.md (imported above) is the cross-tool source of truth for this repo. Put repo guidance there,
not here; this file holds only Claude Code-specific extras.
-->

## Claude Code-specific notes

- `.claude/settings.json` allows the cheap local loop: `make build`, `make examples`, `make proto`,
  `go build`, `go vet` and narrowed `go test`.
