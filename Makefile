MODULE    := github.com/jkjamies/agy-sdlc
DIFF_BASE ?= main
CI_JOBS   ?= 4

.PHONY: help build build-darwin-arm64 build-darwin-amd64 build-linux-amd64 fmt fmt-check tidy tidy-check vet vet-darwin vet-linux arch test cover cover-update race docs-check docs-check-diff ui ui-test ci

help: ## Show this help
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | awk 'BEGIN{FS=":.*?## "}{printf "  \033[36m%-16s\033[0m %s\n", $$1, $$2}'

build: ## Compile all packages across supported targets (darwin/arm64, darwin/amd64, linux/amd64)
	@$(MAKE) --no-print-directory -j3 build-darwin-arm64 build-darwin-amd64 build-linux-amd64

build-darwin-arm64:
	GOOS=darwin GOARCH=arm64 go build ./...

build-darwin-amd64:
	GOOS=darwin GOARCH=amd64 go build ./...

build-linux-amd64:
	GOOS=linux GOARCH=amd64 go build ./...

fmt: ## Format the code with gofmt -s
	gofmt -s -w .

fmt-check: ## Verify code is formatted with gofmt -s, without modifying files
	@unformatted=$$(gofmt -s -l .); rc=$$?; \
	if [ $$rc -ne 0 ]; then exit $$rc; fi; \
	if [ -n "$$unformatted" ]; then \
		printf '%s\n' "$$unformatted"; \
		echo "FAIL: files are not gofmt -s formatted — run 'make fmt'"; \
		exit 1; \
	fi

tidy: ## Tidy go.mod
	go mod tidy

tidy-check: ## Verify go.mod/go.sum are tidy and verified, without modifying them
	@untidy=$$(go mod tidy -diff); rc=$$?; \
	if [ -n "$$untidy" ]; then \
		printf '%s\n' "$$untidy"; \
		echo "FAIL: go.mod/go.sum are not tidy — run 'make tidy'"; \
		exit 1; \
	fi; \
	if [ $$rc -ne 0 ]; then exit $$rc; fi
	go mod verify

vet: ## Run go vet for darwin and linux
	@$(MAKE) --no-print-directory -j2 vet-darwin vet-linux

vet-darwin:
	GOOS=darwin go vet ./...

vet-linux:
	GOOS=linux go vet ./...

arch: ## Run architecture and lint conformance tests
	go test ./internal/check/archcheck/... ./internal/check/lintcheck/...

test: ## Run all tests
	go test ./...

cover: ## Run tests with per-package and overall coverage floor checks (coverage.json)
	@prof=$$(mktemp "$${TMPDIR:-/tmp}/agy-cover.XXXXXX") || exit $$?; \
	trap 'rm -f "$$prof"' EXIT; \
	go test -coverprofile="$$prof" ./... && \
	go run ./tools/covercheck "$$prof" coverage.json

cover-update: ## Raise coverage floors in coverage.json from a fresh coverage profile
	@prof=$$(mktemp "$${TMPDIR:-/tmp}/agy-cover.XXXXXX") || exit $$?; \
	trap 'rm -f "$$prof"' EXIT; \
	go test -coverprofile="$$prof" ./... && \
	go run ./tools/covercheck -update "$$prof" coverage.json

race: ## Run race-detector tests (excluding static AST check packages covered in cover/arch)
	@pkgs=$$(go list ./...) || exit $$?; \
	race_pkgs=$$(printf '%s\n' "$$pkgs" | grep -v '/internal/check/'); \
	if [ -z "$$race_pkgs" ]; then echo "FAIL: no packages selected for race" >&2; exit 1; fi; \
	AGY_BROWSER_TESTS=0 go test -race $$race_pkgs

docs-check: ## Verify the okf/ knowledge bundle conforms (E1-E8)
	go -C scripts/okf test ./...
	go -C scripts/okf run .

docs-check-diff: ## Verify the okf/ knowledge bundle conforms with diff freshness against DIFF_BASE
	go -C scripts/okf test ./...
	go -C scripts/okf run . --diff-base $(DIFF_BASE)

ui: ## Build embedded SPA into internal/orchestrator/page/dist
	cd web && npm ci && npm run build

ui-test: ## Type-check and run Vitest unit tests for the embedded SPA
	cd web && npx tsc --noEmit && npm test

ci: ## Full local CI gate (read-only: never modifies the tree)
	@$(MAKE) --no-print-directory -j$(CI_JOBS) fmt-check tidy-check vet-darwin vet-linux build-darwin-arm64 build-darwin-amd64 build-linux-amd64 docs-check
	@$(MAKE) --no-print-directory cover
	@$(MAKE) --no-print-directory race
