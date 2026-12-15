.DEFAULT_GOAL := help

.PHONY: help
help: ## List the targets
	@awk 'BEGIN {FS = ":.*## "} /^[a-z-]+:.*## / {printf "%-12s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

.PHONY: install
install: ## Install the dispatch CLI
	go install ./cmd/dispatch

.PHONY: test
test: ## Run the fast suite, no race detector, no slow tests
	go test ./...

.PHONY: test-slow
test-slow: ## Run the whole suite including tests tagged tests_slow
	go test -tags tests_slow ./...

.PHONY: test-race
test-race: ## Run the fast suite under the race detector
	go test -race ./...

.PHONY: test-claude
test-claude: ## Run the real Claude Code worker scenarios (needs a logged-in claude, spends Haiku turns)
	go test -tags claude -count=1 -timeout 30m ./internal/harness/

.PHONY: test-drift
test-drift: ## Check the fakes against the installed tools (CI skips this)
	@# Strip credentials so a drift test cannot reach a GitHub or Linear account.
	GH_CONFIG_DIR=$$(mktemp -d) env -u GH_TOKEN -u GITHUB_TOKEN -u LINEAR_API_KEY go test -tags drift ./internal/...

.PHONY: test-report
test-report: ## Report tests over the speed budget, tagged ones included
	@go run ./cmd/slowtests -tags tests_slow

# The reusable ADR workflow runs this target from a checkout of dispatch, with
# ADR_ROOT pointing at the calling repo. CI runs it in that workflow, not in `make ci`.
ADR_ROOT ?= .
ADR_TICKET_KEYS ?= ENG,LOC
ADR_REPO ?= kapetan-io/dispatch

.PHONY: adr-check
adr-check: ## Fail on ADRs that cite tickets, repo files or history, or break the Status and numbering rules
	go run ./cmd/adrcheck -root "$(ADR_ROOT)" -ticket-keys "$(ADR_TICKET_KEYS)" -repo "$(ADR_REPO)"

# The reusable changes-existing-tests workflow runs this target from a checkout of dispatch,
# with CHANGES_EXISTING_TESTS_ROOT pointing at the pull request's head and GITHUB_TOKEN set.
# tiger (github.com/kapetan-io/tiger) reports which existing Go test functions a branch
# modified or deleted. The target installs the pinned tiger into dist/, not the developer's GOBIN.
TIGER_REF ?= d0615aa2c6ba4072aafd3016ead6df11ca30fdc6
CHANGES_EXISTING_TESTS_ROOT ?= .
CHANGES_EXISTING_TESTS_BASE ?= origin/main

.PHONY: changes-existing-tests
changes-existing-tests: ## Add or remove a PR's changes-existing-tests label to match tiger (needs CHANGES_EXISTING_TESTS_REPO, CHANGES_EXISTING_TESTS_PR, GITHUB_TOKEN)
	GOBIN="$(CURDIR)/dist" go install github.com/kapetan-io/tiger/cmd/tiger@$(TIGER_REF)
	go run ./cmd/existingtestlabel -root "$(CHANGES_EXISTING_TESTS_ROOT)" -base "$(CHANGES_EXISTING_TESTS_BASE)" -repo "$(CHANGES_EXISTING_TESTS_REPO)" -pr "$(CHANGES_EXISTING_TESTS_PR)" -tiger "$(CURDIR)/dist/tiger"

.PHONY: repo-check
repo-check: ## Fail on committed files that disagree with the Go code, and on Go tests that read repo files (go run ./cmd/repocheck -update generated rewrites the generated ones)
	go run ./cmd/repocheck

.PHONY: ci
ci: ## Run what CI runs: vet, repo-check, the whole suite, shellcheck
	go vet ./...
	go run ./cmd/repocheck
	go test -tags tests_slow ./...
	shellcheck -S warning scripts/shims/claude
