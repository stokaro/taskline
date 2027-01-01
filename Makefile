# Taskline developer and CI entry points. CI runs these same targets; tool
# versions come from mise.toml and tools/go.mod.

SHELL := /bin/bash
.SHELLFLAGS := -euo pipefail -c
.DEFAULT_GOAL := check

GO ?= go
TOOL := $(GO) tool -modfile=tools/go.mod
# Linters whose findings may not be suppressed with //nolint at all.
GUARDED_LINTERS := forbidigo,depguard,errcheck,staticcheck,govet,unused,gocognit,gocyclo,funlen,nestif,exhaustive
FUZZTIME ?= 10s
# The packages whose tests resolve deadlines and time zones, and the
# deadline tests of the slower packages around them.
ZONE_PACKAGES := ./internal/domain/ ./internal/platform/tz/ ./internal/config/ ./internal/application/ \
	./internal/transport/... ./internal/cli/
ZONE_TESTS := Deadline|^TestUpgradeFromSchema
ZONE_TEST_PACKAGES := ./internal/storage/sqlite/ ./internal/core/ ./cmd/taskline/

# Turns the race instrumentation off in these packages only.
RACE_GCFLAGS := $(foreach p,modernc.org/sqlite/lib modernc.org/libc modernc.org/memory,-gcflags=$(p)=-race=false)

.PHONY: check ci fmt lint lint-selftest shell test race fuzz-smoke arch mod vuln cross plan actions secrets spell mutation native-check native-check-full native-reference native-notifications-setup native-ui screenshots images native-helper native-project native-app native-run native-lint native-test hooks print-guarded release-migrations

## check: fast local loop (format check, lint, unit tests, planning)
check: lint shell test plan

## ci: every Linux CI lane, in the order CI runs them
ci: lint lint-selftest shell test race fuzz-smoke mod vuln cross plan actions secrets spell images

fmt:
	golangci-lint fmt ./...
	shfmt -w scripts

lint:
	golangci-lint fmt --diff ./...
	golangci-lint run ./...
	$(TOOL) nolintguard -require-justification -forbidden-linters=$(GUARDED_LINTERS) ./...

## shell: format and lint the shell scripts, then self-test the go wrapper of
## the mutation ratchet
shell:
	shfmt -d scripts
	shellcheck --severity=style scripts/*.sh
	scripts/mutation-shim-test.sh
	scripts/mutation-test.sh
	python3 -I scripts/test_mutation_cache.py
	python3 -I -B scripts/test_reference.py
	python3 -I -B scripts/test_source_build.py

## lint-selftest: prove the guardrail linters still fire on known violations
lint-selftest:
	scripts/lint-selftest.sh

## test: every test, then the time zone tests again under TZ=Pacific/Chatham
## (+12:45, +13:45 in summer): no deadline may depend on the machine's zone
test:
	$(GO) test -count=1 -shuffle=on ./...
	TZ=Pacific/Chatham $(GO) test -count=1 -shuffle=on $(ZONE_PACKAGES)
	TZ=Pacific/Chatham $(GO) test -count=1 -shuffle=on -run '$(ZONE_TESTS)' $(ZONE_TEST_PACKAGES)

## race: every test under the race detector. The SQLite engine and its C
## runtime, which are generated from C and synchronize through their own
## mutexes, are not instrumented: the store tests replay every migration
## and would take over 25 minutes. The driver and all our code still are.
race:
	$(GO) test -count=1 -race -timeout=25m $(RACE_GCFLAGS) ./...

## fuzz-smoke: run every fuzz target briefly (FUZZTIME, default 10s each)
fuzz-smoke:
	scripts/fuzz.sh $(FUZZTIME)

arch:
	$(GO) test -count=1 -run 'TestModuleObeysDependencyRules|TestLoadedGraphIsNotEmpty' ./internal/archtest/

mod:
	$(GO) mod tidy -diff
	$(GO) mod verify
	cd tools && $(GO) mod tidy -diff && $(GO) mod verify

## release-migrations: freeze the migrations a release adds in released.sum (release step, docs/release-operations.md)
release-migrations:
	$(GO) test -count=1 -run '^TestReleasedMigrationsAreFrozen$$' ./internal/storage/migrations -args -release

## mutation: mutation-testing ratchet of every package against quality/mutation-baseline-<GOOS>.json
mutation:
	scripts/mutation.sh

vuln:
	$(TOOL) govulncheck ./...

## cross: type-check the darwin/arm64 helper without cgo (ADR 0001 crosscheck tag)
cross:
	GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 $(GO) vet -tags=crosscheck ./...

plan:
	python3 -I scripts/test_validate_plan.py
	python3 -I scripts/validate_plan.py --require-published
	python3 -I scripts/render_backlog.py
	git diff --exit-code -- docs/backlog.md

actions:
	actionlint
	zizmor --persona=pedantic .github/workflows

secrets:
	gitleaks git --redact --no-banner .

spell:
	typos

## images: the README screenshots within their size budget (scripts/screenshots.py)
images:
	python3 -I scripts/screenshots.py budget docs/screenshots

## native-check: macOS build and tests that do not take over the keyboard
native-check:
	scripts/native-check.sh fast

## native-check-full: add notification integration and performance measurements on a prepared Mac
native-check-full:
	scripts/native-check.sh full

## native-reference: two fresh full and UI passes on the prepared Mac, taking over keyboard and mouse
native-reference:
	python3 -I scripts/reference.py

## native-notifications-setup: ask once for the notification permission of the two test hosts
native-notifications-setup:
	scripts/native-xcode.sh notifications-setup

## native-ui: UI tests and accessibility audits; CI runs them on a macOS runner, and run here they take over keyboard and mouse
native-ui:
	scripts/native-check.sh ui

## screenshots: the README screenshots in docs/screenshots; takes over the keyboard and mouse and switches the system appearance while it runs
screenshots:
	scripts/native-xcode.sh screenshots

# The native-* targets below work in the working copy; native-check builds a
# clean worktree of HEAD instead. CONTRIBUTING.md has the source build.

## native-helper: build the Go helper that the app bundles (build/helper/taskline)
native-helper:
	scripts/native-xcode.sh helper

## native-project: generate apps/macos/Taskline.xcodeproj (after editing project.yml or adding a file)
native-project:
	scripts/native-xcode.sh generate

## native-app: build the signed Release app and print its path
native-app:
	scripts/native-xcode.sh app

## native-run: build the Debug app and open it with the development store (TASKLINE_DATA_DIR overrides it)
native-run:
	scripts/native-xcode.sh run

## native-lint: Swift linters and the String Catalog check (a clean Debug build first, for the analyzer)
native-lint:
	scripts/native-xcode.sh build
	scripts/native-xcode.sh lint
	scripts/native-xcode.sh strings

## native-test: unit tests under Thread Sanitizer, with the bundled helper
native-test:
	scripts/native-xcode.sh unit-tsan

hooks:
	lefthook install

# Used by scripts/lint-selftest.sh, so the self-test checks the list lint uses.
print-guarded:
	@echo $(GUARDED_LINTERS)
