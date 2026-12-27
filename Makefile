VERSION ?= 0.2.1-dev
VERSION_PATTERN_BODY := (0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-(0|[1-9][0-9]*|[0-9A-Za-z-]*[A-Za-z-][0-9A-Za-z-]*)(\.(0|[1-9][0-9]*|[0-9A-Za-z-]*[A-Za-z-][0-9A-Za-z-]*))*)?(\+[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?
VERSION_PATTERN := ^v?$(VERSION_PATTERN_BODY)$$
RELEASE_VERSION_PATTERN := ^v$(VERSION_PATTERN_BODY)$$
GO_VERSION := $(shell tr -d '[:space:]' < .go-version)
T421_PACKAGE := github.com/bmeddeb/phebs/spike/t421
NODE_VERSION := $(shell tr -d '[:space:]' < .node-version)
GOLANGCI_LINT_VERSION := $(patsubst v%,%,$(shell tr -d '[:space:]' < .golangci-lint-version))
SURREALDB_VERSION := $(shell tr -d '[:space:]' < .surrealdb-version)
TARGET_GOOS ?= $(shell go env GOOS)
TARGET_GOARCH ?= $(shell go env GOARCH)
# Supported release platforms, per the 2026-10-07 PLAN decision: 64-bit only.
# 32-bit GOARCH (linux/386, linux/arm, mips, mipsle, ppc, s390) and non-Linux/
# Darwin operating systems are out of scope: not built, tested, released or
# repaired. Adding a target here needs a dated PLAN ADR, not a local override.
SUPPORTED_RELEASE_TARGETS := linux/amd64 linux/arm64 darwin/amd64 darwin/arm64
RELEASE_ROOT ?= dist
RELEASE_COMMIT ?= $(shell git rev-parse HEAD)
RELEASE_STAGE = $(RELEASE_ROOT)/.build-$(VERSION)-$(TARGET_GOOS)-$(TARGET_GOARCH)
RELEASE_BUNDLE = $(RELEASE_ROOT)/phebs-$(VERSION)-$(TARGET_GOOS)-$(TARGET_GOARCH)
RELEASE_PACKAGE = $(RELEASE_ROOT)/phebs-$(VERSION)-$(TARGET_GOOS)-$(TARGET_GOARCH)-package
RELEASE_KEY ?=
RELEASE_KEY_ID ?= phebs-release-2026-11
T2014_RESULTS_PATH ?= /private/tmp/phebs-t20.14-results.json
PHEBS_DEV_COHORT ?= whole
ifneq (,$(filter dev dev-api,$(MAKECMDGOALS)))
ifneq ($(PHEBS_DEV_COHORT),whole)
ifneq ($(PHEBS_DEV_COHORT),focused)
$(error PHEBS_DEV_COHORT must be exactly whole or focused; an explicit empty value is invalid)
endif
endif
endif

.PHONY: dev dev-api build release-binary clean validate-version validate-release-version validate-release-target \
	release verify-release smoke-release release-package smoke-release-package test ui-test ui-receipts ui-receipts-update lint ui db-server \
	verify-go verify-node verify-golangci-lint verify-surreal verify-test-surreal verify-glossary t20-closure \
	docs-check ci ci-static ci-go ci-race ci-ui ci-postgres

bin:
	mkdir -p $@

bin/zoekt-git-index: go.mod go.sum | bin ## index builder, same module SHA as the server (PLAN §1.1)
	go build -trimpath -o $@ github.com/sourcegraph/zoekt/cmd/zoekt-git-index

bin/phebs-focused-index: go.mod go.sum $(shell find cmd/phebs-focused-index internal -type f -name '*.go') | bin ## scoped index builder, same source line as the server (T30.3)
	go build -trimpath -o $@ ./cmd/phebs-focused-index

bin/buf: go.mod go.sum | bin ## compatibility child, pinned by the same go.mod as the server (T14.3)
	CGO_ENABLED=0 go build -trimpath -o $@ github.com/bufbuild/buf/cmd/buf

# Receipt runs pre-stage the neutral-demo bundles at the fixed fixture root
# (scripts/stage-receipt-fixtures.sh, ui/receipts/fixtureRoot.ts) and export
# the fixture paths; an explicitly set PHEBS_T307_NEUTRAL_SERVICE_REPO or
# PHEBS_T344_SERVICE_SEARCH_REPO wins over the checkout default below so the
# server derives the documented deterministic repository identities.
# make dev selects whole-repository indexing. PHEBS_DEV_COHORT=focused keeps
# the focused Search demo, whose service/relationship authority is unavailable.
ifeq ($(PHEBS_P6B),1)
dev: bin/zoekt-git-index
	PHEBS_ZOEKT_GIT_INDEX=$(abspath bin/zoekt-git-index) \
		go test -v -count=1 -timeout=5m -run '^TestMono(Comparison|Recovery)$$' ./spike/p6a
else ifeq ($(PHEBS_P6A),1)
dev: bin/zoekt-git-index
	PHEBS_ZOEKT_GIT_INDEX=$(abspath bin/zoekt-git-index) \
		go test -v -count=1 -timeout=5m -run '^TestFleet(Comparison|Recovery)$$' ./spike/p6a
else
dev: bin/zoekt-git-index bin/phebs-focused-index bin/buf ui ## boot phebs with embedded UI (ARGS="-config phebs.yaml" for flags)
	PHEBS_ZOEKT_GIT_INDEX=$(abspath bin/zoekt-git-index) \
		PHEBS_FOCUSED_INDEX=$(abspath bin/phebs-focused-index) \
		PHEBS_BUF=$(abspath bin/buf) \
		PHEBS_DEV_COHORT='$(PHEBS_DEV_COHORT)' \
		PHEBS_T307_NEUTRAL_SERVICE_REPO=$(or $(PHEBS_T307_NEUTRAL_SERVICE_REPO),$(abspath docs/fixtures/t30.7-neutral-service/t307-neutral-service.bundle)) \
		PHEBS_T335_SERVICE_CATALOG=$(abspath docs/fixtures/t33.5-service-directory/t335-service-catalog.json) \
		PHEBS_T344_SERVICE_SEARCH_REPO=$(or $(PHEBS_T344_SERVICE_SEARCH_REPO),$(abspath spike/t323/t323-neutral-corpus.bundle)) \
		PHEBS_T344_SERVICE_SEARCH_CATALOG=$(abspath docs/fixtures/t34.4-service-search/t344-service-catalog.json) \
		PHEBS_CONTRACT_ATLAS_FIXTURE= \
		PHEBS_THRIFT_FIELD_DEMO_REPO= \
		go run -tags ui ./cmd/phebs serve $(ARGS)

endif

dev-api: bin/zoekt-git-index bin/phebs-focused-index bin/buf ## backend-only loop: no UI build, placeholder page
	PHEBS_ZOEKT_GIT_INDEX=$(abspath bin/zoekt-git-index) \
		PHEBS_FOCUSED_INDEX=$(abspath bin/phebs-focused-index) \
		PHEBS_BUF=$(abspath bin/buf) \
		PHEBS_DEV_COHORT='$(PHEBS_DEV_COHORT)' \
		PHEBS_T307_NEUTRAL_SERVICE_REPO=$(or $(PHEBS_T307_NEUTRAL_SERVICE_REPO),$(abspath docs/fixtures/t30.7-neutral-service/t307-neutral-service.bundle)) \
		PHEBS_T335_SERVICE_CATALOG=$(abspath docs/fixtures/t33.5-service-directory/t335-service-catalog.json) \
		PHEBS_T344_SERVICE_SEARCH_REPO=$(or $(PHEBS_T344_SERVICE_SEARCH_REPO),$(abspath spike/t323/t323-neutral-corpus.bundle)) \
		PHEBS_T344_SERVICE_SEARCH_CATALOG=$(abspath docs/fixtures/t34.4-service-search/t344-service-catalog.json) \
		PHEBS_CONTRACT_ATLAS_FIXTURE= \
		PHEBS_THRIFT_FIELD_DEMO_REPO= \
		go run ./cmd/phebs serve $(ARGS)

validate-version:
	@printf '%s\n' "$(VERSION)" | grep -Eq '$(VERSION_PATTERN)' || { \
		printf 'invalid VERSION %s (expected SemVer, optionally prefixed with v)\n' "$(VERSION)" >&2; \
		exit 2; \
	}

validate-release-version:
	@printf '%s\n' "$(VERSION)" | grep -Eq '$(RELEASE_VERSION_PATTERN)' || { \
		printf 'invalid release VERSION %s (expected v-prefixed SemVer)\n' "$(VERSION)" >&2; \
		exit 2; \
	}

validate-release-target:
	@target="$(TARGET_GOOS)/$(TARGET_GOARCH)"; \
	case " $(SUPPORTED_RELEASE_TARGETS) " in \
	*" $$target "*) ;; \
	*) \
		printf 'release target %s is not supported\n' "$$target" >&2; \
		printf 'supported release targets: %s\n' "$(SUPPORTED_RELEASE_TARGETS)" >&2; \
		case "$$target" in \
		*/386|*/arm|*/mips|*/mipsle|*/ppc|*/s390) \
			printf 'phebs is 64-bit only: 32-bit targets are out of scope and are not built, tested, released or repaired (PLAN 2026-10-07)\n' >&2 ;; \
		esac; \
		exit 2 ;; \
	esac
	@test "$(TARGET_GOOS)/$(TARGET_GOARCH)" = "$$(go env GOOS)/$$(go env GOARCH)" || { \
		printf 'release target %s/%s is not executable on this %s/%s smoke host\n' \
			"$(TARGET_GOOS)" "$(TARGET_GOARCH)" "$$(go env GOOS)" "$$(go env GOARCH)" >&2; \
		exit 2; \
	}

build: validate-version bin/zoekt-git-index bin/phebs-focused-index bin/buf ui ## version-stamped binary with embedded UI
	go build -trimpath -tags ui -ldflags "-X main.version=$(VERSION)" -o phebs ./cmd/phebs
	@test "$$(./phebs version)" = "$(VERSION)"

release-binary: validate-version verify-go ui ## clean VCS-stamped image for signed pack releases
	sh scripts/build-release-binary.sh "$(abspath phebs)" "$(VERSION)"

clean: ## remove only standard source-tree build/package outputs; never runtime data or caches
	@root=$$(pwd -P); \
	if [ -z "$$root" ] || [ "$$root" = "/" ] || \
		[ ! -f "$$root/Makefile" ] || [ -L "$$root/Makefile" ] || \
		[ ! -f "$$root/go.mod" ] || [ -L "$$root/go.mod" ] || \
		[ ! -f "$$root/ui/package.json" ] || [ -L "$$root/ui/package.json" ] || \
		[ ! -d "$$root/cmd/phebs" ] || [ -L "$$root/cmd/phebs" ] || \
		[ -L "$$root/.git" ] || { [ ! -f "$$root/.git" ] && [ ! -d "$$root/.git" ]; }; then \
		printf 'make clean: refusing unsafe checkout root %s\n' "$$root" >&2; \
		exit 1; \
	fi; \
	if ! IFS= read -r module_line < "$$root/go.mod" || \
		[ "$$module_line" != "module github.com/bmeddeb/phebs" ]; then \
		printf 'make clean: refusing checkout with unexpected go.mod %s\n' "$$root/go.mod" >&2; \
		exit 1; \
	fi; \
	for parent in "$$root/bin" "$$root/dist" "$$root/ui"; do \
		if [ -L "$$parent" ] || { [ -e "$$parent" ] && [ ! -d "$$parent" ]; }; then \
			printf 'make clean: refusing unsafe path %s (parent must be a real directory)\n' "$$parent" >&2; \
			exit 1; \
		fi; \
	done; \
	for output in \
		"$$root/phebs" \
		"$$root/coverage.out" \
		"$$root/bin/zoekt-git-index" \
		"$$root/bin/phebs-focused-index" \
		"$$root/bin/buf"; do \
		if [ -e "$$output" ] && [ ! -f "$$output" ] && [ ! -L "$$output" ]; then \
			printf 'make clean: refusing unsafe path %s (file output must be regular or a symlink)\n' "$$output" >&2; \
			exit 1; \
		fi; \
	done; \
	rm -f "$$root/phebs" "$$root/coverage.out" || exit 1; \
	rm -f "$$root/bin/zoekt-git-index" "$$root/bin/phebs-focused-index" "$$root/bin/buf" || exit 1; \
	rm -rf "$$root/ui/dist" || exit 1; \
	rm -rf "$$root/dist"/.build-* "$$root/dist"/phebs-* "$$root/dist"/.phebs-*.tmp-* || exit 1

release: validate-release-version validate-release-target verify-go verify-node ui ## deterministic manifest-bound release directory
	mkdir -p "$(RELEASE_STAGE)/bin"
	CGO_ENABLED=0 GOOS="$(TARGET_GOOS)" GOARCH="$(TARGET_GOARCH)" sh scripts/build-release-binary.sh "$(abspath $(RELEASE_STAGE))/phebs" "$(VERSION)"
	CGO_ENABLED=0 GOOS="$(TARGET_GOOS)" GOARCH="$(TARGET_GOARCH)" go build -trimpath -o "$(RELEASE_STAGE)/bin/zoekt-git-index" github.com/sourcegraph/zoekt/cmd/zoekt-git-index
	CGO_ENABLED=0 GOOS="$(TARGET_GOOS)" GOARCH="$(TARGET_GOARCH)" go build -trimpath -o "$(RELEASE_STAGE)/bin/phebs-focused-index" ./cmd/phebs-focused-index
	CGO_ENABLED=0 GOOS="$(TARGET_GOOS)" GOARCH="$(TARGET_GOARCH)" go build -trimpath -o "$(RELEASE_STAGE)/bin/buf" github.com/bufbuild/buf/cmd/buf
	@test "$$("$(RELEASE_STAGE)/phebs" version)" = "$(VERSION)"
	go run ./scripts/release bundle \
		-output "$(RELEASE_BUNDLE)" -version "$(VERSION)" -commit "$(RELEASE_COMMIT)" \
		-go-version "$(GO_VERSION)" -goos "$(TARGET_GOOS)" -goarch "$(TARGET_GOARCH)" \
		-phebs "$(RELEASE_STAGE)/phebs" \
		-zoekt "$(RELEASE_STAGE)/bin/zoekt-git-index" \
		-focused "$(RELEASE_STAGE)/bin/phebs-focused-index" \
		-buf "$(RELEASE_STAGE)/bin/buf"

verify-release: ## verify RELEASE_BUNDLE bytes, modes, and canonical manifest
	go run ./scripts/release verify -bundle "$(RELEASE_BUNDLE)"

smoke-release: verify-release verify-surreal ## empty-data sync/index/search and default-dark smoke
	go run ./scripts/release-smoke -bundle "$(RELEASE_BUNDLE)" -timeout 2m

release-package: verify-release ## T48.6 signed default-on package from the built bundle: runtime/ plus packs/ (needs RELEASE_KEY)
	@test -n "$(RELEASE_KEY)" || { printf 'release-package: set RELEASE_KEY to the PKCS#8 ed25519 release key\n' >&2; exit 1; }
	go run ./scripts/release package -bundle "$(RELEASE_BUNDLE)" -output "$(RELEASE_PACKAGE)" \
		-templates release/packs/templates -artifacts release/packs/artifacts \
		-key "$(RELEASE_KEY)" -key-id "$(RELEASE_KEY_ID)"

smoke-release-package: verify-surreal ## packaged default-on smoke: empty config admits the signed packs
	go run ./scripts/release-smoke -bundle "$(RELEASE_PACKAGE)/runtime" -expect-packs -timeout 3m

# PHEBS_SKIP_SURREAL_TESTS=1 runs the suite without a SurrealDB binary; the
# SurrealDB-backed tests keep their existing skip instead of failing this gate.
# Tests discover `surreal` on PATH, so the runtime-only PHEBS_SURREAL override
# cannot satisfy this guard.
test: verify-test-surreal verify-glossary ## full suite; fails loudly without the surreal binary unless PHEBS_SKIP_SURREAL_TESTS=1
	go test ./... -timeout=60m

verify-test-surreal:
	@if [ -n "$${PHEBS_SKIP_SURREAL_TESTS:-}" ] && [ "$$PHEBS_SKIP_SURREAL_TESTS" != 1 ]; then \
		printf 'error: PHEBS_SKIP_SURREAL_TESTS must be exactly 1 when set\n' >&2; \
		exit 2; \
	fi
	@if [ "$${PHEBS_SKIP_SURREAL_TESTS:-}" != 1 ] && \
		! command -v surreal >/dev/null 2>&1; then \
		printf 'error: `surreal` binary not found in PATH; SurrealDB-backed tests would silently skip\n' >&2; \
		printf 'install SurrealDB %s (pinned in .surrealdb-version) and add it to PATH\n' "$(SURREALDB_VERSION)" >&2; \
		printf '(in CI: sh scripts/install-surreal-ci.sh <work-dir>, then add <work-dir>/surreal-bin to PATH)\n' >&2; \
		printf 'or set PHEBS_SKIP_SURREAL_TESTS=1 to run the suite without the SurrealDB-backed tests\n' >&2; \
		exit 2; \
	fi

docs-check: ## resolve tracked docs, enforce map coverage, and verify sealed T11.1 bytes
	go test ./scripts \
		-run '^Test(TrackedMarkdownLinksResolve|DocumentationMapReachesTrackedDocs|SealedT111TreeDigest)$$' \
		-count=1

t20-closure: bin/zoekt-git-index verify-surreal ## T20.14 empty-data scale/failure journey; receipt defaults to /private/tmp
	PHEBS_ZOEKT_GIT_INDEX=$(abspath bin/zoekt-git-index) \
		T2014_RUN=1 T2014_RESULTS_PATH=$(T2014_RESULTS_PATH) \
		go test ./internal/api -run '^TestT2014ScaleFailureAndEndToEndClosure$$' \
		-count=1 -timeout=25m -v

ui-test: ## Vitest UI tests (T6.4); npm install is incremental (~1s when current)
	cd ui && npm install --no-audit --no-fund && npm test

ui-receipts: verify-node ## compare deterministic UI receipts against a running neutral dev instance
	cd ui && npm ci && npm run receipts

ui-receipts-update: verify-node ## explicitly refresh reviewed UI receipt baselines
	cd ui && npm ci && npm run receipts:update

lint: verify-glossary
	golangci-lint run

ui: ## production UI build into ui/dist
	cd ui && npm ci && npm run build

db-server: ## SurrealDB server mode via compose — server-mode testing only (PLAN §1)
	docker compose up -d

verify-go:
	@test "$$(go env GOVERSION)" = "go$(GO_VERSION)" || { \
		printf 'Go %s required; found %s\n' "$(GO_VERSION)" "$$(go env GOVERSION)" >&2; \
		exit 2; \
	}

verify-node:
	@test "$$(node --version)" = "v$(NODE_VERSION)" || { \
		printf 'Node %s required; found %s\n' "$(NODE_VERSION)" "$$(node --version)" >&2; \
		exit 2; \
	}

verify-golangci-lint:
	@test "$$(golangci-lint version | awk '{print $$4}')" = "$(GOLANGCI_LINT_VERSION)" || { \
		printf 'golangci-lint %s required\n' "$(GOLANGCI_LINT_VERSION)" >&2; \
		exit 2; \
	}

verify-surreal:
	@test "$$(surreal version | awk '{print $$1}')" = "$(SURREALDB_VERSION)" || { \
		printf 'SurrealDB %s required; found %s\n' "$(SURREALDB_VERSION)" "$$(surreal version 2>/dev/null | awk '{print $$1}')" >&2; \
		exit 2; \
	}

verify-glossary:
	go run ./internal/glossary/cmd/glossary-gen -verify -root .

ci-static: verify-go verify-golangci-lint verify-glossary
	go vet ./...
	golangci-lint run
	go test ./... -run '^$$'

ci-postgres: verify-go verify-surreal bin/zoekt-git-index bin/phebs-focused-index
	PHEBS_ZOEKT_GIT_INDEX=$(abspath bin/zoekt-git-index) \
		PHEBS_FOCUSED_INDEX=$(abspath bin/phebs-focused-index) bash scripts/test-postgres.sh

ci-go: verify-go verify-surreal
	# Populate module metadata used by the hermetic offline graph test.
	go list -mod=readonly -m -json all >/dev/null
	# spike/t421 rebuilds every frozen plan from its generators and needs about
	# 70 minutes on the Linux baseline host, so it runs beside the rest of the
	# suite under its own allowance (MED-701).
	pkgs=$$(go list ./...) || exit 1; \
	go test $(T421_PACKAGE) -count=1 -timeout=120m & frozen_pid=$$!; \
	go test $$(printf '%s\n' $$pkgs | grep -vx '$(T421_PACKAGE)') -count=1 -timeout=60m; rest=$$?; \
	wait $$frozen_pid; frozen=$$?; \
	test $$rest -eq 0 && test $$frozen -eq 0

# Race coverage starts with the most concurrent packages: dispatchadmission
# spawns the most goroutines in the tree, then cmd/phebs, the store, and the
# scheduler/lifecycle/ingest packages. Trims start from the tail of the list.
ci-race: verify-go verify-surreal
	go test -race \
		./internal/store ./internal/sync ./internal/indexer ./internal/search \
		./internal/extract ./internal/callerpublication ./internal/observationpublication \
		./cmd/phebs ./internal/api ./internal/dispatchadmission \
		./internal/lifecycle ./internal/generationscheduler ./internal/storeaccounting ./internal/mcp ./spike/p6a \
		-count=1 -timeout=60m

ci-ui: verify-node verify-go
	cd ui && npm ci
	cd ui && npm run gen:api:check
	cd ui && npm test
	cd ui && npm run lint
	cd ui && npm run build
	go build -tags ui ./...
	node spike/t459/settings_driver_test.cjs

ci: ci-static ci-go ci-race ci-ui
