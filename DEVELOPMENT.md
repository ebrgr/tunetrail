# Local development

TuneTrail records listens and serves a ListenBrainz-compatible API and a Go web interface. Developing it needs neither Docker nor PostgreSQL. The SQLite schema is at version 8: a consolidated baseline (`003`) plus the authorized migrations `004` to `008`. Migrations run at startup.

## Setup and running

Install `make` and the Go version named in `go.mod`. The application and its image processing build with `CGO_ENABLED=0`, so no C compiler or libvips is needed. Node.js is needed for the tests of the small interface scripts and for the documentation site. The race detector (`make api.race`) uses CGO and needs a C compiler.

```sh
make setup       # Go modules, local Delve and a .env if none exists yet
make api.dev     # API and interface at http://127.0.0.1:4110
make check       # the full quality gate, before sending a change
```

Every target is listed in [Make commands](#make-commands).

The root page lets you pick a profile, `/<slug>` opens it and `/admin` opens administration. The Makefile and the VS Code configuration load `.env`; plain `go run` does not. Local data lives in `.local/tunetrail` (set by `TUNETRAIL_CONFIG_DIR`), so do not use it for destructive tests. Import and configuration guides are in `docs/src/content/docs/guides`.

React has been removed. `KOITO_WEB_UI` may be unset or set to `go`; the old value `react` stops startup with an explicit message. Going back to an older version needs its own plan for database compatibility and for data written after the backup.

When the server starts on a database with an older schema, it logs one warning, `DATABASE UPGRADE`, with the versions involved and the path of the backup it saved before migrating (ISSUE-362). Running `make api.dev` against your own data directory migrates that database, so keep a copy first if you may need to go back.

## Make commands

`make help` prints the most used targets. This is the complete list.

### Environment

| Command | What it does |
| --- | --- |
| `make`, `make help` | List the main targets |
| `make setup` | Check the tools, create `.env` if missing, download the Go modules and install Delve |
| `make doctor` | Print the Go and Node versions |
| `make api.deps` | Download the Go modules |
| `make debugger.deps` | Install Delve in `.bin/` |

### Running

| Command | What it does |
| --- | --- |
| `make api.dev` | Run the API and the interface at `127.0.0.1:4110` with the settings in `.env` |
| `make api.debug` | The same, under Delve in the terminal |
| `make demo` | Start a disposable server with fictional data on port 14180 (`DEMO_PORT` changes it) |
| `make demo.stop` | Stop the demo and delete its temporary data |
| `make ui.preview` | Run the visual preview of the pages, without a database |
| `make docs.dev` | Run the documentation site locally |

### Building

| Command | What it does |
| --- | --- |
| `make build`, `make api.build` | Build the `./tunetrail` binary |
| `make package OUT=/path/new-archive.tar.gz` | Create a local distribution with the binary, assets, catalogs and licenses |

### Testing

| Command | What it does |
| --- | --- |
| `make check` | The quality gate used locally, in CI and by the task targets: `api.vet`, `lint`, `api.test`, `ui.assets.check` and `e2e` |
| `make api.vet` | Run `go vet` |
| `make lint` | Run golangci-lint with the linters in `.golangci.yml`; the first run installs the pinned version in `.bin/` |
| `make format` | Format the Go code with `gofmt` and `goimports`, using the same tool |
| `make test`, `make api.test` | Run all Go tests; one that tries to leave the computer fails |
| `make api.race` | Run the Go tests with the race detector (needs a C compiler); `RACE_FLAGS=` also instruments the SQLite engine |
| `make e2e` | Run the end-to-end journeys on disposable data; `E2E_JOBS` sets how many run at once (default 2) |
| `make multiuser.check` | Run only the multiuser journey |
| `make web.cache.check` | Check the cache and the history in real Chrome and Firefox (not part of `make check`) |
| `make issue.test` | Test the version and issue workflow scripts |

### Interface checks

| Command | What it does |
| --- | --- |
| `make ui.check` | `ui.assets.check` plus vet and tests of the interface packages |
| `make ui.assets.check` | Check the JavaScript, the template and CSS style and the UI reference |
| `make ui.reference.check` | Compare the current pages with `testdata/ui-reference/` |
| `make ui.reference OUT=/absolute/new-directory` | Export a new reference |
| `make ui.compare BASE=... NEW=...` | Compare two reference folders |
| `make ui.reference.test` | Test the comparator itself |

### Tasks

`ISSUE` is the GitHub issue number.

| Command | What it does |
| --- | --- |
| `make issue.new T="Title" TYPE=bug L=ui M="milestone" D="..."` | Open a public issue, in English; only `T` is required |
| `make issue.start ISSUE=N` | Create or open the branch `<type>/N-slug` and label the issue `in progress` |
| `make issue.worktree ISSUE=N AGENT=claude` | The same in its own Orca worktree; `AGENT` (`claude` or `codex`) is optional |
| `make issue.review ISSUE=N MSG="..."` | Run `make check` and comment the verification on the issue |
| `make issue.accept ISSUE=N MSG="..."` | Record the maintainer's acceptance and close the issue |
| `make issue.merge ISSUE=N` | Run `make check`, bring the accepted task into the local `main` and delete its branch and worktree |

### Versions

| Command | What it does |
| --- | --- |
| `make release` | Run `make check` and create one local version and tag with everything merged since the last tag; `MINOR=1` opens the next minor line |
| `make release.push` | Publish that version: `main` up to it, its tag (which publishes the Docker image) and the GitHub release page |
| `make version.check` | Check that the version is the same in every file |
| `make version.bump` | Raise the version by hand; `make release` normally does it |

`issue.merge`, `release` and `release.push` accept `DRY=1`, which shows what they would do without changing anything.

## Debugging

In VS Code, install the Go extension and press F5 on `TuneTrail: Desenvolvimento Go (localhost:4110)`. Delve starts the application and opens the browser when it is ready. Stop any earlier instance if the port is taken. `make api.debug` starts Delve in the terminal. Restart the server after changing code, templates or embedded assets.

## Structure and validation

`cmd/api` holds the entry point and `engine` holds routes and handlers. `internal/webui` and `internal/adminui` implement the public and administration pages. `internal/db/sqlite` and `db/migrations_sqlite` hold persistence and migrations. `internal/importer`, `internal/relay`, `internal/catalog` and `queue` handle the remaining operations. The Astro documentation lives in `docs`; `make docs.dev` needs its own dependencies.

The schema is built from `001` and `002` (legacy) and `003_consolidated_schema.sql`, which takes a legacy v2 database to the TuneTrail schema in one step (`DB_ALTERATIONS.md`). The authorized migrations after it are `004` and `005` (metadata rules), `006` (recording feedback), `007` (Home sections hidden by the owner) and `008` (permanent profile awards and listening certifications, ISSUE-303).

The schema was frozen on 29 November 2026 (decision-017) and unfrozen on 17 December 2026 (decision-031): a change may be designed and proposed, but any change (migration, table, column, index, trigger or view) needs explicit authorization from the maintainer before it is made. An authorized change is a new file (`009_…` and so on), and a published migration is never edited. Development databases from versions 3 to 33 are refused before layout validation, told apart by `PRAGMA application_id`. Minimal WAL fixtures check the refusal under both file names without replaying the historical chain. `TestFrozenMigrationFiles` pins the names and hashes of the embedded migrations `001` to `008` and the current version 8. `TestFrozenSchemaManifest` compares the supported layouts 3 to 8 with an independent reference. The manifests in `internal/db/sqlite/testdata/frozen_migrations.json` and `frozen_schema.json` are not regenerated by the tests, and updating either one needs explicit authorization for the matching change.

`make e2e` runs the journeys in `scripts/e2e.py` (administration, public pages, permissions, isolation, migration, shutdown) against the real binary, using new and migrated databases in disposable directories. It never touches the database configured in `.env`. `scripts/README.md` lists what each journey covers. To validate a copy of an example database, run `python3 scripts/validate_multiuser.py --binary ./tunetrail --example-db /path/to/copy.db`; the original is opened read-only. `make ui.preview` starts the isolated preview with fictional data.

### Tests stay inside the computer

Tests and journeys use local servers only, and a server they start needs `TUNETRAIL_CHECK_UPDATES=false`. `make api.test` and `make e2e` (so also `make check` and CI) build with `scripts/netguard.go.txt` added to Go's `net` package through `go -overlay`. A program that opens a connection to another computer, or looks up a name that is not in the hosts file, stops with `tests must not leave this computer`. The guarded binary is `.bin/tunetrail-e2e`; `./tunetrail` and the released builds never have the guard.

When the guard stops a server, its test or journey fails because the server is gone; the message is in the output of that server, which some tests discard. The guard does not cover plain `go test`, `make api.race`, the container steps in CI, the tests skipped by default, programs that are not Go (the Python and Node scripts), unconnected UDP packets, name lookups by a resolver listening on `127.0.0.1` or `::1`, or a test that accepts any failure of the server it starts.

### Race detector in CI

The Test workflow runs the `Test(Profile|Consolidated|AdminAccount)` tests in `engine` and `internal/db/sqlite` with the race detector. It also runs the full suites for the other Go packages, except `cmd/api`, `internal/admin`, `internal/adminui`, `internal/card`, `internal/importer` and `internal/webui`, to keep the job within its time budget.

CI leaves the SQLite engine (`modernc.org`) uninstrumented. Run `make api.race` locally to check all packages with the same SQLite setting.

### Lint and formatting

`make lint` runs golangci-lint. `scripts/golangci-lint.sh` holds its version and the SHA-256 of each supported archive (macOS and Linux, amd64 and arm64), downloads it once into `.bin/` and never uses a global install. Only files that Git tracks, or that are new and not ignored, are analysed. `make format` fixes the formatting warnings; the others are fixed by hand.

An exception in the code names the linter and the reason: `//nolint:errcheck // the client is gone`. Patterns that are harmless everywhere, such as an unchecked `Close`, are excluded in `.golangci.yml`, each with its reason.

`gosec` looks for security problems. Follow the value to where it comes from (request, imported file, provider, database or constant) before you call a warning harmless: check the value if it comes from outside, or state in the exception what makes it safe. In `.golangci.yml`, a rule is excluded only for tests or for a repeated pattern whose warnings were all read; the other rules stay on in tests too. When the statement continues inside a raw string, put the `//nolint:gosec` comment on the line above it.

`modernize` asks for the current Go form of older code. It can write most fixes itself, but read each one: some change behavior (`omitzero`, for example, changes the JSON output). Where the old form has to stay, use `//nolint:modernize // reason`.

### Demo server

`make demo` starts the real server on fictional data: three profiles (`ana`, `bruno` and `carla`), listens spread over 13 months and generated covers. It uses a temporary folder and port 14180 and makes no external calls. Sign in at `/admin` as `ana` with the password `validation-password`. `make demo.stop` stops it and deletes the folder. `scripts/README.md` has the details, and `scripts/test_demo.py` tests the tool.

### Layers and imports

`internal/architecture` has a test that reads the imports of production code (`.go` files not ending in `_test.go`) and fails when a package depends on something it should not. It runs with `go test ./...`, so it is part of `make check`. To run only this test: `go test ./internal/architecture`.

| Rule | What it forbids |
| --- | --- |
| `web-without-sqlite` | `internal/adminui`, `internal/webui`, `internal/adminweb` and `engine/handlers` reaching `internal/db/sqlite`, even through another package |
| `only-engine-imports-sqlite` | any package other than `engine`, which assembles the program, importing `internal/db/sqlite` |
| `sql-only-in-sqlite` | importing `database/sql` or a SQL driver, or writing SQL commands in strings, outside `internal/db/sqlite` |
| `core-without-adapters` | `internal/ingest`, `internal/models` and `internal/db` reaching `internal/db/sqlite`, `internal/mbz` or the web interface (`adminui`, `adminweb`, `webui`, `webassets`, `engine`) |
| `domain-without-interface` | a domain package importing `adminui`, `webui` or `engine` (and their subpackages). Domain means every package outside `engine/...`, `adminui`, `webui` and `cmd/...`, including new ones |
| `sqlite-without-new-business-imports` | `internal/db/sqlite` importing a project package that is not in the `sqliteBase` list (contracts, types and technical helpers) |
| `leaf-stays-narrow` | a leaf package importing a project package outside its entry in `leafImports`. `internal/httpx` and `internal/settings` import no project packages. `internal/enrichment/types` imports only `internal/ingest`, `internal/relay/policy` imports only `internal/db`, and `internal/imageurl` imports only `imagecache`, `internal/db` and `internal/models` (direct imports) |

The rule `web-without-inverted-dependencies` keeps `i18n` and `webassets` from importing `admin`, `adminweb` or `adminui`, and keeps `webui` from importing `adminui` (ISSUE-326). The HTTP helpers and page recognition live in `internal/httpx`, and `adminweb` supplies the authorization decisions for the navigation in `webassets`. The search for SQL in strings only recognizes commands with uppercase keywords, the way this project writes them. The migrations in `db/migrations_sqlite` belong to the SQLite adapter.

The rule `adminui-without-cfg` keeps `adminui` from importing `internal/cfg`. Configuration reaches it through the `adminui.Settings` interface, implemented in `engine`, and the shared contracts live in `internal/settings` (ISSUE-328).

The rule `injected-without-cfg` does the same for the packages in the `withoutCfg` list, currently `internal/images`, `internal/mbz`, `imagecache`, `internal/catalog`, `internal/importer`, `internal/db/sqlite`, `internal/webquery`, `internal/admin`, `internal/relay`, `internal/webassets` and `internal/logger`. `engine` reads the configuration and passes the values to their constructors, so one process can use different values (#112). The image cache is one `imagecache.Cache` value that `engine` creates and hands to every package that saves or reads covers; the package has no functions that choose a folder by themselves. File imports take their folder, pause and date window from an `importer.Importer` value, and the store takes its folder in `sqlite.New` and the relay network policy in `RelayRuntime` (#158). Every `internal/webquery` function that reads a time zone takes the forced zone of the server as a parameter, so a caller that forgets it does not compile; `engine` hands the zone to the JSON handlers and to the options of `webui` and `adminui`. Deleting a profile receives the image cache and the configuration folder, both from the options of `adminui` (#162). Relay requests take the client identification as a parameter of `relay.NewDeliverer`, and every `webassets.Nav` carries whether the news open by themselves (#163). The global logger starts at info and takes the configured level in `logger.SetBaseLevel`, which `engine` calls before the first `logger.Get` (#163). It covers direct imports and, unlike the other rules, also their `_test.go` files.

#### Exceptions

SQLite uses the contracts in `internal/enrichment/types` and `internal/relay/policy` without importing the implementations in `internal/enrichment` and `internal/relay` (ISSUE-329). The in-memory registry, the identity helpers and the local validations live in the leaves, and the external clients stay in the implementations. The engine configures the probe and the log through `ConfigureRelayRuntime` once, before the workers start. Claim and resume refuse a store that has no runtime. `FinishRelayBatch` keeps releasing the leases and logging after the commit. `internal/db` must not import `internal/relay/policy`, to avoid a cycle.

Two business exceptions remain for SQLite. `internal/mbz` supplies the caller and the DTOs used to verify an occurrence, and `internal/dedup` supplies Receipt and the shared Unicode normalization. Extracting the MBZ model closure or splitting the small deduplication classifier is outside this refactoring. The SQL exception for testfixtures stays limited to test support.

Whatever already broke a rule when the test was created is in the `exceptions` list in `internal/architecture/architecture_test.go`, with the reason for each entry. The list can only shrink: when you remove a dependency, delete its entry in the same change, because the test fails while an unused exception remains.

When the test fails, remove the dependency. Declare an interface with what you need in the consuming package, or move the shared type into a contracts package (`internal/db`, `internal/ingest`, `internal/models`). If that is impossible, a new exception must be approved in the issue that introduces it:

1. Add to `exceptions` the rule, the package that breaks it, the forbidden import (or `sqlStatement`) and a reason that says what is used and which issue will remove it.
2. Record the approval in a comment on that issue.

A renamed or moved package makes the test fail until the names in the rules are updated.

## Interface files

The HTML files are in `assets/templates/public/` and `assets/templates/admin/`. CSS, JS, icons and themes are in subfolders of `assets/`. The Makefile exports `TUNETRAIL_WEB_DIR` and `TUNETRAIL_LANGS_DIR` for the checkout. For `go run`, `go test` or Delve outside the Makefile, pass those paths explicitly. In production the server looks for `assets/` next to the real executable, with symlinks resolved, and an invalid explicit override fails without a fallback.

Loading builds an in-memory snapshot per process. Restart after editing files; editing HTML or CSS does not need a rebuild. There is no hot reload. Public pages and administration use separate template sets. The rendering baseline from ISSUE-065 runs in `make ui.check` and `make check` and keeps fixture version 0.10, a fixed clock and fixed data, whatever the published version is.

`make package OUT=/tmp/tunetrail-new.tar.gz` creates a local distribution with the binary, assets, catalogs and licenses. The destination must be new. Embedding the assets in the binary is left for the future.

### Template formatting

Files in `assets/templates/{public,admin,shared}/` use two-space indentation, separated structural blocks and long attributes spread over several lines. Keep text and inline elements together when a break would add visible space. Long Go expressions may put their arguments on separate lines without changing the output. Do not break translation strings or attribute values. Use `{{-` and `-}}` sparingly to keep whitespace at the edges of conditional blocks.

Blocks use three prefixes (ISSUE-067): `page/...` for documents and page sections (`page/live`, `page/preview`, `page/home`), `partial/...` for reused components (`partial/head`, `partial/sidebar`, `partial/card`) and `admin/...` for administration (`admin/home`, `admin/sidebar`). The `<head>` exists once, in `assets/templates/shared/head.html`, assembled into both sets by the manifest and called with `{{template "partial/head" (head "live"|"preview"|"admin" title)}}`. The type selects the page's stylesheets and scripts, always with literal names in `asset`.

`make ui.check` runs `scripts/check_web_style.py`, which allows no line over 160 characters in `assets/templates/` and `assets/css/`. The only exceptions are lines that cannot be broken without changing the output: a single attribute whose value has no spaces (a long URL) or a single translation string literal.

### UI reference

`make ui.reference.check` renders the pages with fictional data and compares the bytes with the current baseline in `testdata/ui-reference/` (342 files), which includes the versioned URLs, the derived CSS and the lifecycle scripts. Any change to a template, a stylesheet or a script alters the shared asset hash in many files, so the baseline is regenerated in the same change:

```sh
make ui.reference OUT=/absolute/new-directory   # render into a folder that does not exist yet
rsync -a /absolute/new-directory/ testdata/ui-reference/
make ui.reference.check                         # must report no differences
```

`make ui.compare BASE=… NEW=…` compares two reference folders. The historical baselines from ISSUE-065, from the ISSUE-066 reformatting and from ISSUE-106 stay untouched. The comparator's `--html-baseline` option can still reproduce the historical step from 066, but the current gate does not use it. A content change needs review, and the comparison never ignores whitespace to pass the gate.

The Makefile test targets use `-count=1`, so changes to the external files read through `os.Root` never reuse an earlier result from the Go test cache.

### Cache and history checks

`make check` includes the HTTP tests for caching, startup and conditional requests, and it compares the exported files with `testdata/ui-reference/`. The current baseline includes versioned URLs, derived CSS and reviewed restore scripts, and the presentation version of the fixtures stays fixed between releases.

To check in real browsers, run `PLAYWRIGHT_MODULE=/path/to/playwright make web.cache.check`. It needs Chrome and Firefox installed, Node with native WebSocket and OpenSSL. `CHROME_PATH` and `TUNETRAIL_TEST_FIREFOX_PATH` select the executables, and the macOS defaults point to Applications. Each run creates fictional data, temporary profiles and a disposable HTTPS certificate. It changes neither the system trust store nor your personal browser profile. Firefox uses native WebDriver BiDi. The script checks the cache, the restored document, scroll and filters, cover fallback, language, profile selection, an invalid time zone, logout, expiry, DELETE and the administration forms. Chrome also checks offline restore.

To keep the report: `python3 scripts/validate_web_cache.py --binary ./tunetrail --output /tmp/new-report --browser chrome` (or `firefox` or `https`). The directory must be new. Do not add `page.route` or disable the cache in these measurements. The local proxy records the bytes and the actual asset requests, which complements Resource Timing when the browser reloads an initial navigation. Cookies and passwords stay out of the report.

## Container image

The `Dockerfile` builds the binary in a Go stage and copies it into a pinned Alpine 3.25 image that holds only the CA certificates (ISSUE-365). The image has no curl: the health check is the binary itself (`tunetrail healthcheck`), and time zone data is embedded in the binary. The container runs as root so that volumes created by earlier versions keep working. `scripts/validate_container.py` and the container steps in `.github/workflows/test.yml` start the image and check its health, TLS and the persisted data. Pushing a version tag publishes the image to GHCR through the `Publish GHCR image` workflow.

## Task workflow

Tasks live on [GitHub Issues](https://github.com/ebrgr/tunetrail/issues) and are named by their issue number. The targets are in [Tasks](#tasks) and [Versions](#versions), and `scripts/README.md` has the details. The order is `issue.new`, `issue.start` (or `issue.worktree`), `issue.review`, `issue.accept`, `issue.merge` and, when the maintainer decides, `release` and `release.push`.

`make issue.merge` leaves the CHANGELOG entry under `[Unreleased]`. `make release` bumps `internal/version/VERSION` (a patch, or the next minor with `MINOR=1`), closes the `[Unreleased]` section of `CHANGELOG.md` and creates the tag locally. Both undo everything when a check fails. Only `make release.push` sends a version, and it needs the maintainer's authorization. The `issue.*` targets, except `issue.merge` and `issue.test`, write to the public issue, and `make release` comments the version on each issue it includes.
