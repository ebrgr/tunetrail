ifneq (,$(wildcard ./.env))
    include .env
    export
endif

export TUNETRAIL_WEB_DIR ?= $(CURDIR)/assets
export TUNETRAIL_LANGS_DIR ?= $(CURDIR)/langs

.DEFAULT_GOAL := help
YARN ?= corepack yarn
DLV_VERSION ?= v1.27.2

.PHONY: help setup doctor api.deps api.dev api.debug api.vet lint format api.test api.race api.build debugger.deps docs.dev check e2e multiuser.check test build

help:
	@echo "make setup           Install project dependencies and create .env"
	@echo "make doctor          Check local prerequisites"
	@echo "make api.dev         Run Go API on 127.0.0.1:4110"
	@echo "make api.debug       Run API under Delve in the terminal"
	@echo "make check           Run Go and interface checks"
	@echo "make lint            Run golangci-lint (installs the pinned version in .bin/)"
	@echo "make format          Format the Go code with gofmt and goimports"
	@echo "make api.race        Run Go race tests (requires a C compiler)"
	@echo "make build           Build the Go application"
	@echo "make e2e             Run end-to-end journeys on disposable data (part of make check)"
	@echo "make multiuser.check Validate multiuser journeys on disposable databases"
	@echo "make ui.preview      Run the isolated Go visual preview (no database)"
	@echo "make ui.check        Check Go pages, preview and their JavaScript"
	@echo "make demo            Start a disposable server with fictional data (own folder and port)"
	@echo "make demo.stop       Stop the demo server and delete its temporary data"
	@echo "make issue.new T=..  Open a GitHub issue (TYPE=bug L=ui M=milestone D=..)"
	@echo "make issue.start ISSUE=N   Branch <type>/N-slug and mark it in progress"
	@echo "make issue.review ISSUE=N MSG=..  Run checks and send for acceptance"
	@echo "make issue.accept ISSUE=N MSG=..  Record the user's acceptance and close the issue"
	@echo "make issue.merge ISSUE=N   Bring an accepted task into main, without a version (DRY=1)"
	@echo "make release [MINOR=1]     One version with everything merged since the last tag (DRY=1)"
	@echo "make release.push          Send that version and publish its image (DRY=1; needs authorization)"

setup: doctor
	@test -f .env || cp .env.example .env
	$(MAKE) api.deps debugger.deps

doctor:
	go version
	node --version

api.deps:
	go mod download

debugger.deps:
	GOBIN="$(CURDIR)/.bin" go install github.com/go-delve/delve/cmd/dlv@$(DLV_VERSION)

api.dev:
	CGO_ENABLED=0 go run ./cmd/api

api.debug:
	CGO_ENABLED=0 ./.bin/dlv debug ./cmd/api

api.vet:
	CGO_ENABLED=0 go vet ./...

# The script pins the golangci-lint version and its checksums; the linters are in .golangci.yml.
lint:
	CGO_ENABLED=0 ./scripts/golangci-lint.sh lint

format:
	./scripts/golangci-lint.sh format

# External assets read through os.Root are not reliably observed by the Go test result cache.
# The per-package limit leaves room for 2-vCPU CI runners: internal/db/sqlite and engine
# grew past 60s there after ISSUE-173..188 (v0.62 CI failed on the old limit).
api.test: netguard
	CGO_ENABLED=0 $(GUARDED_GO) test $(GUARD_FLAGS) -count=1 -timeout 30m ./...

# Tests and journeys are built with scripts/netguard.go.txt inside Go's net package, so a program that
# tries to leave this computer stops (#159). Go refuses an overlay on a toolchain kept in the module
# cache, hence the link. Nothing is written to the toolchain, and ./tunetrail never has the guard.
GUARDED_GO = GOTOOLCHAIN=local GOROOT="$(CURDIR)/.bin/goroot" "$(CURDIR)/.bin/goroot/bin/go"
GUARD_FLAGS = -overlay "$(CURDIR)/.bin/netguard.json"

.PHONY: netguard
netguard:
	@mkdir -p .bin
	@ln -sfn "$$(go env GOROOT)" .bin/goroot
	@printf '{"Replace":{"%s":"%s"}}\n' "$(CURDIR)/.bin/goroot/src/net/zz_netguard.go" "$(CURDIR)/scripts/netguard.go.txt" > .bin/netguard.json

# The SQLite engine (modernc.org) is Go translated from C: instrumenting it made the sqlite
# tests dozens of times slower. Races in this repository are still detected; races inside
# modernc.org are not. Run `make api.race RACE_FLAGS=` to instrument everything, for example
# after a driver upgrade.
RACE_FLAGS ?= -gcflags=modernc.org/...=-race=false

api.race:
	CGO_ENABLED=1 go test -race $(RACE_FLAGS) -count=1 -timeout 30m ./...

api.build:
	CGO_ENABLED=0 go build -ldflags='-s -w' -o tunetrail ./cmd/api/main.go

docs.dev:
	cd docs && $(YARN) dev

# check is the quality gate used locally, in CI and by issue.review, issue.merge and release.
# The complete Go suite already covers the UI packages, so run their checks once.
# lint comes before the tests because it is quick; with -j they all run side by side.
check: api.vet lint api.test ui.assets.check e2e

# Starts isolated loopback servers on fictional data; never uses the database in .env.
E2E_JOBS ?= 2

e2e: netguard
	CGO_ENABLED=0 $(GUARDED_GO) build $(GUARD_FLAGS) -ldflags='-s -w' -o .bin/tunetrail-e2e ./cmd/api/main.go
	python3 scripts/e2e.py --binary .bin/tunetrail-e2e --jobs $(E2E_JOBS)

# Disposable server on fictional data in a temporary folder; never touches .local/tunetrail or the real
# conf.toml and contacts no external source (ISSUE-363). DEMO_PORT overrides the default port 14180.
.PHONY: demo demo.stop
demo: api.build
	python3 scripts/demo.py start --binary ./tunetrail

demo.stop:
	python3 scripts/demo.py stop

.PHONY: ui.preview ui.check
ui.preview:
	CGO_ENABLED=0 go run ./cmd/ui-preview

.PHONY: ui.assets.check
ui.check: ui.assets.check
	CGO_ENABLED=0 go vet ./internal/webui ./internal/webquery ./internal/listening ./cmd/ui-preview
	CGO_ENABLED=0 go test -count=1 ./internal/webui ./internal/webquery ./internal/listening ./cmd/ui-preview

ui.assets.check:
	node --check assets/js/theme.js
	node --check assets/js/news.js
	node --test internal/webui/live.test.mjs internal/webui/news.test.mjs internal/webui/update-bar.test.mjs internal/webui/media-metadata.test.mjs
	node --check assets/js/ui.js
	node --check assets/js/theme-picker.js
	node --check assets/js/search.js
	node --check assets/js/media-dialog.js
	node --check assets/js/media-metadata.js
	node --check assets/js/enhance.js
	node --check assets/js/cover-accent.js
	node --check assets/js/live.js
	node --check assets/js/admin.js
	node --check assets/js/subsonic-credentials.js
	node --test internal/webui/theme.test.mjs internal/webui/subsonic-credentials.test.mjs internal/webui/enhance.test.mjs internal/webui/media-dialog.test.mjs
	python3 -m unittest scripts/test_check_web_style.py
	python3 scripts/check_web_style.py

test: api.test

build: api.build

# Starts isolated loopback APIs; never uses the database configured in .env.
multiuser.check: api.build
	python3 scripts/validate_multiuser.py --binary ./tunetrail

# The TuneTrail version increases once per release, in the commit created by
# `make release`; version.bump stays available for manual use.
.PHONY: version.check version.bump
version.check:
	python3 scripts/version.py

version.bump:
	python3 scripts/version.py --bump

# Task cycle (see /.agents/issue-first). ISSUE is the GitHub issue number (53 or #53); an older
# task can also be named by the id it had before (ISSUE-396, see scripts/issue_map.json).
# Merging and releasing stay local; only release.push sends, and it requires the user's authorization.
TYPE ?= bug
.PHONY: issue.new issue.start issue.worktree issue.review issue.accept issue.merge issue.test release release.push
issue.new:
	@test -n "$(T)" || (echo 'use: make issue.new T="Title" [TYPE=bug] [L=ui] [M="milestone"] [D="..."]' && exit 1)
	python3 scripts/issue.py new "$(T)" --type $(TYPE) --labels "$(L)" --milestone "$(M)" --description "$(D)"

issue.start:
	@test -n "$(ISSUE)" || (echo 'use: make issue.start ISSUE=60' && exit 1)
	python3 scripts/issue.py start $(ISSUE)

# ISSUE-129: start a task in its own Orca worktree (AGENT=codex|claude optional).
issue.worktree:
	@test -n "$(ISSUE)" || (echo 'use: make issue.worktree ISSUE=60 [AGENT=codex]' && exit 1)
	python3 scripts/issue.py worktree $(ISSUE) $(if $(AGENT),--agent $(AGENT))

issue.review:
	@test -n "$(ISSUE)" -a -n "$(MSG)" || (echo 'use: make issue.review ISSUE=60 MSG="Verification: ..."' && exit 1)
	python3 scripts/issue.py review $(ISSUE) -m "$(MSG)"

issue.accept:
	@test -n "$(ISSUE)" -a -n "$(MSG)" || (echo 'use: make issue.accept ISSUE=60 MSG="approved by the user on DD/MM/YYYY"' && exit 1)
	python3 scripts/issue.py accept $(ISSUE) -m "$(MSG)"

issue.merge:
	@test -n "$(ISSUE)" || (echo 'use: make issue.merge ISSUE=60 [DRY=1]' && exit 1)
	python3 scripts/issue.py merge $(ISSUE) $(if $(DRY),--dry-run)

# MINOR=1 opens the next 0.M line for a set of features; the default is a patch version.
release:
	python3 scripts/issue.py release $(if $(MINOR),--minor) $(if $(DRY),--dry-run)

# Publishes a public Docker image, also as latest, and the GitHub release page.
release.push:
	python3 scripts/issue.py push $(if $(DRY),--dry-run)

issue.test:
	python3 -m unittest scripts/test_version.py scripts/test_issue.py scripts/test_issue_github.py

# Export a new fixture reference; refuse to overwrite an existing baseline.
.PHONY: ui.reference ui.compare
ui.reference:
	@test -n "$(OUT)" || (echo 'Use make ui.reference OUT=/absolute/new-directory'; exit 1)
	TZ=UTC TUNETRAIL_UI_REFERENCE="$(abspath $(OUT))" CGO_ENABLED=0 go test ./internal/webui -run '^TestUIReference$$' -count=1

ui.compare:
	python3 scripts/compare_ui_reference.py "$(BASE)" "$(NEW)"

.PHONY: ui.reference.test
ui.reference.test:
	python3 -m unittest discover -s scripts -p test_compare_ui_reference.py

ui.assets.check: ui.reference.test

# Compare the current chart/navigation reference (kept in testdata/ui-reference since ISSUE-276); visual acceptance remains a separate user decision.
.PHONY: ui.reference.check
ui.reference.check:
	@task_reference_dir=$$(mktemp -d); trap 'rm -rf "$$task_reference_dir"' EXIT; \
	TZ=UTC TUNETRAIL_UI_REFERENCE="$$task_reference_dir/candidate" CGO_ENABLED=0 go test ./internal/webui -run '^TestUIReference$$' -count=1 && \
	python3 scripts/compare_ui_reference.py testdata/ui-reference "$$task_reference_dir/candidate"

ui.assets.check: ui.reference.check

# External assets and catalogs are required parts of a local distribution.
.PHONY: package
package: api.build
	@test -n "$(OUT)" || (echo 'Use make package OUT=/path/new-archive.tar.gz'; exit 1)
	python3 scripts/package_release.py --binary ./tunetrail --output "$(OUT)"

# Browser proofs use installed browsers and fictional disposable data; no route interception.
.PHONY: web.cache.check
web.cache.check: api.build
	@task_cache_dir=$$(mktemp -d); trap 'rm -rf "$$task_cache_dir"' EXIT; \
	python3 scripts/validate_web_cache.py --binary ./tunetrail --output "$$task_cache_dir/chrome" --browser chrome && \
	python3 scripts/validate_web_cache.py --binary ./tunetrail --output "$$task_cache_dir/firefox" --browser firefox && \
	python3 scripts/validate_web_cache.py --binary ./tunetrail --output "$$task_cache_dir/https" --browser https
