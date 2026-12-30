# Tollgate build entry point. Run "make help" to see the targets.

GO      ?= go
BIN     ?= bin
SDK_DIR := test/sdk
NPM     ?= npm

GOVULNCHECK_VERSION ?= v1.9.0

# FUZZTIME is the run time of each fuzz target in "make fuzz".
FUZZTIME ?= 30s
FUZZ_TARGETS := internal/sse:FuzzSSEParser internal/preflight:FuzzPreflightDecode internal/config:FuzzConfigLoad internal/redact:FuzzMask internal/redact:FuzzCreditCardLocations internal/redact:FuzzEmailLocations internal/redact:FuzzIPv4Locations internal/redact:FuzzUSSSNLocations internal/redact:FuzzMaskMatchesReference internal/runaway:FuzzScan internal/config:FuzzTrailingDocument internal/preflight:FuzzImageEstimate internal/runaway:FuzzFailedExitCode

# The race detector needs cgo and a C compiler. If the system has no C
# compiler, the tests run without the race detector and make shows a warning.
# CI always has a C compiler. Set RACE= to turn the race detector off.
CC   ?= cc
RACE ?= $(if $(shell command -v $(CC) 2>/dev/null),-race,)

.DEFAULT_GOAL := help

.PHONY: help
help: ## Show the targets.
	@awk 'BEGIN {FS = ":.*## "} /^[a-z-]+:.*## / {printf "  %-18s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

.PHONY: build
build: ## Build the tollgate and fakeprovider binaries into bin/.
	CGO_ENABLED=0 $(GO) build -trimpath -o $(BIN)/ ./cmd/...

.PHONY: test
test: ## Run the unit tests with the race detector and show coverage.
ifeq ($(RACE),)
	@echo "warning: no C compiler found, so the tests run without the race detector" >&2
endif
	CGO_ENABLED=$(if $(RACE),1,0) $(GO) test $(RACE) -coverprofile=coverage.out ./...

.PHONY: test-integration
test-integration: ## Run the SDK tests against the fake provider.
	CGO_ENABLED=$(if $(RACE),1,0) $(GO) -C $(SDK_DIR) test $(RACE) ./...

.PHONY: golden
golden: ## Write the golden files of the fake provider again from the current output.
	$(GO) test ./internal/fakeprovider -update

.PHONY: fuzz
fuzz: ## Run each fuzz target for FUZZTIME (default 30s).
	@for t in $(FUZZ_TARGETS); do \
		pkg=$${t%%:*}; name=$${t##*:}; \
		echo "$(GO) test ./$$pkg -run '^$$' -fuzz '^$$name$$' -fuzztime $(FUZZTIME)"; \
		$(GO) test ./$$pkg -run '^$$' -fuzz "^$$name\$$" -fuzztime $(FUZZTIME) || exit 1; \
	done

.PHONY: record
record: ## Record provider streams into testdata/streams. Needs API keys, see testdata/streams/README.md.
	$(GO) test -tags record -run '^TestRecord$$' -count=1 -v ./internal/server

.PHONY: lint
lint: ## Run golangci-lint on all modules.
	golangci-lint run ./...
	cd $(SDK_DIR) && golangci-lint run --config ../../.golangci.yml ./...

.PHONY: fmt-check
fmt-check: ## Fail if a Go file is not formatted.
	@out="$$(gofmt -l . )"; if [ -n "$$out" ]; then echo "These files are not formatted. Run gofmt -w on them:"; echo "$$out"; exit 1; fi

.PHONY: vet
vet: ## Run go vet on all modules.
	$(GO) vet ./...
	$(GO) -C $(SDK_DIR) vet ./...

.PHONY: tidy-check
tidy-check: ## Fail if go.mod or go.sum is not tidy.
	$(GO) mod tidy -diff
	$(GO) -C $(SDK_DIR) mod tidy -diff

.PHONY: vuln
vuln: ## Scan for known vulnerabilities with govulncheck.
	$(GO) run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) ./...
	cd $(SDK_DIR) && $(GO) run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) ./...

.PHONY: links
links: ## Check the links in the Markdown files. Needs lychee.
	@command -v lychee >/dev/null || { echo "lychee is not installed. Install it from https://lychee.cli.rs and try again." >&2; exit 1; }
	lychee --no-progress './**/*.md'

IMAGE ?= tollgate:local

.PHONY: image
image: ## Build the release Docker image as IMAGE (default tollgate:local).
	docker build --build-arg VERSION="$$(git describe --tags --always --dirty 2>/dev/null)" --build-arg COMMIT="$$(git rev-parse HEAD 2>/dev/null)" -t $(IMAGE) .

.PHONY: image-check
image-check: ## Start the IMAGE and check that its health check passes.
	IMAGE=$(IMAGE) deploy/docker/check.sh

COMPOSE ?= docker compose -f deploy/compose/compose.yaml

.PHONY: demo
demo: demo-up ## Start the demo stack with Docker Compose and show its addresses.
	@echo "Grafana:    http://127.0.0.1:3000"
	@echo "Jaeger:     http://127.0.0.1:16686"
	@echo "Prometheus: http://127.0.0.1:9091"
	@echo "Tollgate:   http://127.0.0.1:8080 (metrics on 127.0.0.1:9090)"
	@echo "Run \"make demo-down\" to stop the stack."

.PHONY: demo-up
demo-up: ## Build and start the demo stack in the background.
	$(COMPOSE) up --build --detach --wait

.PHONY: demo-check
demo-check: ## Check that the running demo stack has live data.
	deploy/compose/check.sh

.PHONY: demo-down
demo-down: ## Stop the demo stack and remove its containers.
	$(COMPOSE) down --remove-orphans

.PHONY: check
check: fmt-check vet tidy-check build test test-integration lint ## Run all local checks that CI runs, except vuln and links.

.PHONY: clean
clean: ## Remove build output.
	rm -rf $(BIN) coverage.out

.PHONY: web
web: ## Build the dashboard assets that the Go binary embeds.
	cd web && $(NPM) ci --ignore-scripts && $(NPM) run build

.PHONY: web-check
web-check: web ## Test the dashboard and check that its committed assets match the source.
	cd web && node --test dashboard_bugprop_test.mjs
	git diff --exit-code -- web/dist
	@test -z "$$(git ls-files --others --exclude-standard web/dist)" || { echo "Commit the new files in web/dist."; exit 1; }

.PHONY: replay
replay: ## Write the sticky routing replay results and chart again.
	$(GO) test ./internal/server -run '^TestStickyReplay$$' -count=1 -update-replay

.PHONY: demo-gif
demo-gif: build ## Record docs/assets/demo.gif. Needs vhs, ffmpeg, jq, Claude Code and Chrome, see docs/demo.
	docs/demo/record.sh

.PHONY: dashboard-demo
dashboard-demo: build ## Start the dashboard demo with synthetic usage. Stop with Ctrl-C.
	$(BIN)/tollgate demo

.PHONY: docs
docs: ## Build the searchable documentation site.
	cd docs && $(NPM) ci --ignore-scripts && $(NPM) run build

.PHONY: docs-serve
docs-serve: ## Start the documentation site for local use.
	cd docs && $(NPM) ci --ignore-scripts && $(NPM) run dev
