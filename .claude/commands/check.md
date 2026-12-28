---
description: Build, vet, format-check and test the packages this change touches.
allowed-tools: Bash(go build:*), Bash(go vet:*), Bash(go tool gofumpt:*), Bash(go test:*), Bash(git diff:*)
---

Run each step and report the first failure with its full output. Do not
summarize a failure: paste it.

```sh
go build ./...
go vet ./...
go tool gofumpt -l .   # must print nothing
git diff --name-only origin/main...HEAD -- '*.go'   # the packages to test
go test -race -count=1 ./<each changed package>/...
```

In a repository with a `go.work`, `./...` stops at the root module: run the
build, vet and test steps inside each module the change touches as well.

Test only the packages the change touches, narrowed with `-run` where one test
is the point. The full suite is CI's job: push and read CI rather than running
`go test ./...` or `make check` locally.

Never run golangci-lint by hand, directly or through `pre-commit run`: it runs
as the pre-commit hook on every commit and in CI.
