# Command contract for kue-preorder (docs/sdlc.md). Run from the repo root in Git Bash:
# the recipes and the git hooks need bash. `make help` lists the targets.
SHELL := bash
.SHELLFLAGS := -eu -o pipefail -c
BASE ?= origin/main

# Docker Desktop on Windows never brings testcontainers' reaper (Ryuk) up; the tests
# terminate their own containers, so it is not needed there.
ifeq ($(OS),Windows_NT)
export TESTCONTAINERS_RYUK_DISABLED := true
endif
# Tools run with `go run` take their version from ci.yml, so the two cannot drift.
ci_tool = $(shell grep -oE '$(1)@v[0-9.]+' .github/workflows/ci.yml | head -1)
.PHONY: help setup check versions lint test test-changed codegen ts eod session-start session-close

help: ## list the targets
	@grep -E '^[a-z-]+:.*## ' $(MAKEFILE_LIST) | sed 's/:.*## /\t/'

setup: ## turn on the git hooks and install the TypeScript client's packages
	git config core.hooksPath .githooks
	cd api && npm ci --ignore-scripts

check: ## the full quality gate, the same as .github/workflows/ci.yml; ends with one `check:` line to quote
	@MAKE="$(MAKE)" bash scripts/check.sh

versions: ## local golangci-lint, sqlc and buf are the versions ci.yml pins
	@bash scripts/check-versions.sh

lint: ## go.mod tidy, vet, govulncheck, golangci-lint
	go mod tidy -diff
	go vet -tags=integration ./...
	go run $(call ci_tool,golang.org/x/vuln/cmd/govulncheck) ./...
	golangci-lint run

test: ## every test with the race detector; integration tests need Docker running
	go test -race -tags=integration -count=1 ./...

test-changed: ## unit tests of the packages changed against $(BASE) (pre-push)
	@pkgs=$$(git diff --name-only $(BASE)...HEAD -- '*.go' | xargs -r -n1 dirname | sort -u | sed 's#^#./#'); \
	if [ -z "$$pkgs" ]; then echo "no Go package changed against $(BASE)"; else go test -count=1 $$pkgs; fi

codegen: ## generated code is committed, the contract is clean, the workflows pass actionlint
	sqlc diff
	buf lint
	buf format --diff --exit-code
	buf breaking --against "$$(git rev-parse --git-common-dir)#format=git,ref=$(BASE)"
	buf generate
	@if [ -n "$$(git status --porcelain -- api/gen)" ]; then git status --short -- api/gen; \
	  echo "api/gen is out of date: run 'buf generate' and commit the result"; exit 1; fi
	go run $(call ci_tool,github.com/rhysd/actionlint/cmd/actionlint)

ts: ## the TypeScript client: registry signatures, strict typecheck
	cd api && npm audit signatures
	cd api && npm run typecheck

eod: ## project state in a few lines, without tokens
	@bash scripts/eod.sh

session-start: ## where the repo and you stand, before any work
	@bash scripts/session-start.sh

session-close: ## leftovers check + the PR's Session log; ARGS='--done "…" --tests "…" --next "…" [--lesson "…"] [--apply]'
	@bash scripts/session-close.sh $(ARGS)
