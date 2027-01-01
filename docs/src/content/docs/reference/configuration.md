---
title: Configuration
description: Configuration options for TuneTrail.
---

TuneTrail supports environment variables and an optional `conf.toml` for the settings listed below; the two relay network policies exist only in `conf.toml`. The other options continue to use environment variables.

## Variable names

The variables use the `TUNETRAIL_` prefix, and each one also
accepts a `_FILE` form whose file content is used as the value (for secrets).
The earlier `KOITO_` names keep working until version 2.0, to ease upgrades:

- Only the `KOITO_` name set: it is used, and the startup log and the
  Administration → Settings page mark it as deprecated with the new name.
- Both names set to the same value: the `TUNETRAIL_` name is used and the
  duplicate is reported.
- Both names set to different values: TuneTrail refuses to start and names
  the two variables, without showing their values. Remove the old one.

The supplied `deploy/compose.yaml` accepts only `TUNETRAIL_*` deployment
variables, including `TUNETRAIL_DATA_DIR`, `TUNETRAIL_ADMIN_PASSWORD` and
`TUNETRAIL_IMAGE_TAG`. This is separate from application compatibility above.
Before upgrading, rename the seven deployment keys once in `deploy/.env`,
keeping their values. See the complete old-to-new name table and commands in
[DEPLOYMENT.md](https://github.com/ebrgr/tunetrail/blob/main/DEPLOYMENT.md#update-an-existing-deployment-environment).
An absent or empty `TUNETRAIL_ADMIN_PASSWORD` fails Compose validation.

## Server configuration tabs

Server configuration opens **General**, followed by **MusicBrainz**, **Images**, **Metadata**, **Subsonic**, **Network**, and **Metadata rules**. Time zone settings belong to General; the old `/admin/settings/time` address redirects there. Each settings form saves only its own tab. Limits and diagnostic values expand without JavaScript.

`logging.structured` is a boolean, default `false`. It writes JSON logs when enabled and requires a restart. `TUNETRAIL_ENABLE_STRUCTURED_LOGGING` and its existing `KOITO_ENABLE_STRUCTURED_LOGGING` alias (including `_FILE`) keep precedence over TOML. Environment-controlled controls remain locked.

Metadata execution order uses one native selector with six sequences. It still saves the three `enrichment.*_priority` keys: changing sequence assigns 100, 200 and 300; leaving the order unchanged preserves all existing numbers and ties (ordered by source ID). Disabled sources retain their positions. If any priority comes from the environment, the whole order control is locked; other settings remain editable. Unknown, duplicated or incomplete sequences are rejected without saving. Metadata rules continue to use their existing storage; no TOML rules section is introduced.

## Metadata enrichment sources

The server configuration card controls identification and metadata enrichment independently of artwork, relay delivery and the ingestion resolver. The global switch disables both enrichment chains without changing the individual choices or deleting metadata. ListenBrainz lookups require the profile's relay to be on. The three current sources are enabled by default; future commercial sources start disabled.

All settings below have corresponding environment variables named `TUNETRAIL_ENRICHMENT_` followed by the uppercase key, and accept the `_FILE` suffix. Direct environment values take precedence over `_FILE`, then an explicitly present TOML value, then the default. Environment-controlled fields are locked in the administration form. The database mirrors effective enablement and priority; after a save it is synchronized immediately. If synchronization fails the saved configuration remains authoritative and the next startup retries it.

| `conf.toml` key under `[enrichment]` | Default | Meaning |
| --- | --- | --- |
| `enabled` | `true` | Global enrichment switch |
| `history_enabled` | `true` | Automatically enrich existing history; turn off to pause the batch without stopping new listens |
| `navidrome_per_minute`, `musicbrainz_per_minute`, `listenbrainz_per_minute` | `60` | Paced request ceiling per provider, 1 to 6000 per minute, within the service rate |
| `navidrome_enabled`, `musicbrainz_enabled`, `listenbrainz_enabled` | `true` | Per-source switch |
| `navidrome_priority`, `musicbrainz_priority`, `listenbrainz_priority` | `100`, `150`, `200` | Order in both chains; lower comes first |
| `navidrome_rate`, `listenbrainz_rate` | `1` | Maximum enrichment requests per second, 1 to 100 |
| `musicbrainz_rate` | `0` | Extra enrichment limit per second, 1 to 100; `0` uses only the shared `musicbrainz.rate_limit` |
| `navidrome_timeout`, `musicbrainz_timeout`, `listenbrainz_timeout` | `5`, `20`, `5` | Request timeout in seconds, 1 to 60 |

Switches and order apply when saved. Rate limits and timeouts apply after restart. MusicBrainz enrichment always shares `musicbrainz.rate_limit` with the resolver. A positive `enrichment.musicbrainz_rate` adds a separate ceiling; it can never raise the shared limit. For MusicBrainz, the timeout covers the whole lookup, and each request in it waits at most 15 seconds. Connection tests use server-configured endpoints, and never accept an endpoint from the submitted request.

### Descriptive metadata

Besides identifiers, the sources record descriptive data for each listening profile, with the source and the date it was observed:

| Source | Track | Album | Artist |
| --- | --- | --- | --- |
| Navidrome (Subsonic) | genres, year, ISRC, BPM | genres, release date, original release date | — |
| MusicBrainz | one genre, first recording date | up to two genres and two tags, release date, first release date | up to two genres and two tags, country |

For identification, a source that completes a search without resolving any open identifier is not asked the same question again for that profile and source instance. Changes to the queried listen or catalog evidence allow another search; failures and ambiguous answers remain eligible for retry. In ingestion health, select an item and reconsult to ask the sources again. A partial identification can cause another search for the fields still open.

ListenBrainz is used for identifiers only. Tags are kept apart from genres, and a date may be a year, a year and month, or a full date. A failed lookup removes nothing and is tried again; a source that answers it has no data is not asked again for the same item (the health center can ask it again). MusicBrainz genres and tags are supplementary data under CC BY-NC-SA 3.0, which allows non-commercial use only.

Available genres, tags and dates appear on track, album and artist pages with their source, separately for each profile. MusicBrainz genres and tags include attribution to MusicBrainz and its CC BY-NC-SA 3.0 license. Profile export files do not carry these values: only a database backup preserves them.

The profile home shows listening hours in the request time zone, even when enrichment is disabled. When enrichment is enabled on the running server, it also shows genre, decade and country charts before the recent listening history. Rankings includes separate tabs for those categories, using the same period and time zone. Each category reports coverage as "based on X of Y listens". A listen can count toward multiple distinct genres or countries, so category totals can exceed the number of listens. Decades use the first available date in this order: first recording date, recording year, first release date, release date; partial dates are supported.

The home hides decades with no listens, while the decade ranking keeps the standard decade bins. Under each populated decade, the most-played album in that period is shown with its existing 64 px cover, album link and artist. Ties use the most recent listen within that decade and period. Standalone recordings without an album still count toward the decade, without an invented album entry.

Country names can include decorative local 4×3 SVG flags from [flag-icons 7.6.0](https://github.com/lipis/flag-icons/tree/0d8909b00aa8418802a5abf2afa82356b129a7ef), licensed under [MIT](https://github.com/lipis/flag-icons/blob/0d8909b00aa8418802a5abf2afa82356b129a7ef/LICENSE). Only the referenced flag is requested by the browser; no CDN or flag stylesheet is used. Unknown country codes have no flag. Exact provenance and the license are included with the assets in the repository.

With enrichment disabled, the home and category rankings show a short notice instead of those metadata charts. Administrators also get a link to **Metadata sources** in server configuration. The notice follows the running server's applied setting. Existing history, including TuneTrail JSON restores and other importers, is enriched automatically while enrichment and historical processing are enabled. The Health center shows completed and pending tracks, failures, provider availability and waits for the request budget for the authorized profile. Counts refer to distinct catalog occurrences, so repeated listens share the same historical work.

Historical requests have lower priority than new listens and the resolver in the shared MusicBrainz queue. Jobs resume after a restart; transient failures, including queue timeouts, retry after a one-minute backoff. Conclusive missing answers remain marked and are only queried again through the existing explicit reconsult action. Pause or resume history in **Server configuration → Metadata sources**; disabling enrichment also stops the batch. A lookup already running may finish, but disabled sources cannot commit their response. Rate ceilings and timeouts apply after restart; switches apply when saved. No action is needed after importing history.

## Optional `conf.toml`

Place `conf.toml` in the configured data directory, next to `tunetrail.db`. The
directory is selected by `TUNETRAIL_CONFIG_DIR` or `TUNETRAIL_CONFIG_DIR_FILE` before the
file is read; its default is `/etc/tunetrail` (see `TUNETRAIL_CONFIG_DIR` below for
installations that still use `/etc/koito`). An absent file preserves the existing
environment-based configuration. Neither the file nor values are created automatically.

The supported schema is version 1. The repository also provides a fictional `deploy/conf.example.toml`; copy it to `conf.toml` in the data directory before adapting it. Use a subset of these settings as needed:

```toml
schema_version = 1

[interface]
show_news = true
check_updates = true

[logging]
level = "info"
structured = false

[musicbrainz]
url = "https://musicbrainz.org"
rate_limit = 1
disabled = false

[images]
disable_deezer = false
disable_cover_art_archive = false
lastfm_api_key = ""

[subsonic]
url = ""
params = ""

[relay]
allow_http = false
allow_private_network = false

[time]
force_tz = ""
```

The `[relay]` section holds the two instance-wide network policies. `allow_http` permits relay delivery and token validation over HTTP, and `allow_private_network` lets any profile owner reach LAN services through GET `/validate-token` and POST `/submit-listens`. Both default to `false`, apply to every profile including non-root owners, and take effect only after a restart; private networks include loopback and link-local addresses, and cloud metadata addresses stay blocked. These two settings exist only in `conf.toml`: there are no environment variables for them — `RELAY_ALLOW_HTTP` and `RELAY_ALLOW_PRIVATE_NETWORK`, the names shown on the settings page, are internal identifiers, not variable names. See [active ingestion](/guides/active-ingestion/) for the permission order and the exact rules.

A nonempty direct environment variable takes priority over its `_FILE` value,
then the TOML value, then the built-in default. An explicitly selected empty
`_FILE` does not fall back to TOML. Invalid TOML, unknown keys or versions, and
invalid combinations prevent startup; correct the file offline and restart.
Subsonic settings are the exception: a problem in them only turns Subsonic off,
with a warning in the log.
The stored values are also validated before environment overrides are applied.

`time.force_tz` is the application-wide forced timezone. Leave it empty to use
the request/browser preference and then the process timezone (`TZ`). Subsonic
URL and params work only together: with just one of them, TuneTrail starts
without Subsonic and logs a warning. Subsonic is used to fetch
artwork and metadata, while ListenBrainz relay destinations remain configured
per profile in SQLite. Sign in as administrator and open **Server configuration** at
`/admin/settings` to edit these twelve global settings. The page groups the settings in cards by area. Each field shows the origin of its effective value, and the saved,
effective and running values can be expanded; a card tells you when a restart is needed. Fields controlled by environment variables are disabled and identify the controlling variable, including the `_FILE` suffix where applicable. Remove the override and restart to edit the field. Restart TuneTrail to
apply effective changes. The **Enter Navidrome credentials** button next to the Subsonic parameters fills in `apiKey` from an API key, or builds `u`, `t` and `s` from a Navidrome username and password in the browser; the password is never saved or sent. The Subsonic test uses the entered draft without saving;
per-profile relay destinations remain on each profile's administration page,
while the two instance-wide network policies are edited on this page and
stored in `conf.toml`.

When Subsonic is configured, new ListenBrainz listens can also look up missing
recording and artist MusicBrainz IDs asynchronously. TuneTrail requires an
unambiguous song match and keeps these IDs as dated declarations scoped to the
profile and Subsonic configuration. Existing IDs take precedence; an unavailable
server or an ambiguous result does not block the listen. Existing history,
including imported listens, is also searched automatically in the background.
Turn off `enrichment.history_enabled` to pause that search; new listens are still
looked up. See [Metadata enrichment sources](#metadata-enrichment-sources).
Declarations are bound to the specific listen that supports them. Deleting that
listen or its profile removes its declarations.
Deleting only the ingestion receipt retains the declarations while the listen exists.
Version 2 exports preserve their source and date on the supporting listen. Version 1 omits external IDs
because it cannot preserve their provenance. Older TuneTrail versions that do
not recognize the declaration fields cannot restore those IDs from the archive.

### Deployment, upgrades and offline recovery

With the supplied Docker Compose file, `TUNETRAIL_DATA_DIR` is mounted at
`/etc/tunetrail`. Place `conf.toml` inside that host directory; it persists across
container replacement along with `tunetrail.db`. Compose supplies `TZ` through
`TUNETRAIL_TIMEZONE`; it does not set `TUNETRAIL_FORCE_TZ`. The application setting
`time.force_tz` overrides the browser preference where a forced timezone is used.
An empty setting keeps the browser/request preference and falls back to process `TZ`.

Before upgrading, back up the data directory, including the SQLite database and
configuration, with the service stopped or using a SQLite-consistent backup.
Changing `TUNETRAIL_CONFIG_DIR` selects a different data directory; it does not move
existing data. Global changes take effect after a service or container restart.
Variables supplied by the host, Compose or VS Code keep their precedence after
restart. `tunetrail reset-password <username>` requires exactly one existing username and uses the same data directory and configuration, so an
invalid configuration must be corrected before running that command too. It resets
only that account's password and sessions, preserves its role and activation state,
and prints the new password once to command output, never to the logger. Missing,
unknown or extra arguments fail without changing accounts. Pending accounts must
use activation instead: the command refuses them without changes.

If TuneTrail cannot start after a configuration change, stop the service, edit
or temporarily move `<data-directory>/conf.toml`, and restart it. Moving the file
restores environment/default behavior; it does not reset or delete the database.
Fix invalid environment or `_FILE` values as well. Preserve the original file for
inspection and verify the active values in Administration after recovery.

### Databases from development versions

A database written by an earlier TuneTrail version (schema 3 to 33) is refused
at startup and left unchanged. See
[Multiuser operations](/guides/multiuser-operations) for how to move its history
into a new database through a JSON export.

### Interface language files

TuneTrail loads the English and Brazilian Portuguese catalogs from the external
`langs` directory at startup. Set `TUNETRAIL_LANGS_DIR` to an absolute directory
to choose another location. If unset, TuneTrail looks next to the executable,
then in the Go checkout root. Docker ships the files in `/app/langs`. Keep the
files with the executable when distributing a build; missing or invalid catalogs
prevent startup. Restart after editing them. A missing Portuguese message falls
back to English. Adding another supported language currently also requires a
code change; copying an extra JSON file alone will not enable it.

Choose a language under **More → Theme and language**; the choice is stored in a
browser cookie. "Use browser language" follows `Accept-Language`. The public and administrative interfaces, displayed dates, numbers and relative times support English and Brazilian Portuguese. The preference does not change profiles or time zones.

##### TUNETRAIL_WEB_DIR

- Description: The directory that holds the web interface assets (templates,
  styles, scripts and images). TuneTrail loads them once at startup and fails
  to start if the directory or its contents are missing. If unset, TuneTrail
  looks for an `assets` folder next to the executable. Docker ships the files
  in `/app/assets` and sets this variable accordingly.

##### KOITO_WEB_UI

The former `react` interface is gone. The only accepted value is `go`, which is
also the default. Remove the variable from existing configurations: any other
value prevents startup.

The suffix `_FILE` is also supported for every environment variable. For example, `TUNETRAIL_SUBSONIC_PARAMS_FILE=/etc/tunetrail/subsonic-params` loads the value of `TUNETRAIL_SUBSONIC_PARAMS` from that file.

:::caution
If the environment variable is defined without and with the suffix at the same time, the content of the environment variable without the `_FILE` suffix will have the higher priority.
:::

##### TUNETRAIL_DEFAULT_USERNAME

- Default: `default`
- Description: The username for the administrator created on first startup, when the database has no accounts. The first profile gets the same address (`/default` by default). The value must be a valid profile address: 1 to 64 lowercase letters, digits and single hyphens, and not a reserved word such as `admin`. An invalid value stops the first startup with a message. Existing databases are not changed.

##### TUNETRAIL_DEFAULT_PASSWORD

- Default: `changeme`
- Description: The password for the administrator created on first startup (8 to 72 characters). Only applies when the database has no accounts. Change it after the first sign-in: while the account keeps this password, the Account page and the startup log show a warning.

##### TUNETRAIL_DEFAULT_THEME

- Default: `yuu`
- Description: The lowercase name of the default theme to be used by the client. Overridden if a user picks a theme in the theme switcher.

##### TUNETRAIL_SHOW_NEWS

- Default: `true`
- TOML: `[interface] show_news = true`
- Description: Automatically opens new release notes after an update for every visitor. Change this in **Server configuration → General**, beside the log level. Restart the server to apply a change; saving does not change the running process. An environment override locks the checkbox and shows its origin. The TOML key is written only when changed in the panel.
- When disabled, no automatic request or popup occurs. Each visiting browser records the current version, so enabling the option again does not replay old updates. **About TuneTrail** always opens the release notes manually. The first visit remains silent, and the browser remembers viewed versions locally.

##### TUNETRAIL_CHECK_UPDATES

- Default: `true`
- TOML: `[interface] check_updates = true`
- Description: Asks GitHub for the latest TuneTrail release when the server starts and once a day. When it is newer than the running version, signed-in accounts see a bar below the profile header with a link to the release. The **×** hides that version in the current browser; a later version appears again. The request sends only the TuneTrail version as the User-Agent, nothing about accounts or listening. Change this in **Server configuration → General** and restart the server to apply. When disabled, no request is made.

##### TUNETRAIL_LOGIN_GATE (removed)

This setting had no effect since the multiuser release and is no longer read
at all. Defining any of `TUNETRAIL_LOGIN_GATE`, `KOITO_LOGIN_GATE`,
`TUNETRAIL_LOGIN_GATE_FILE` or `KOITO_LOGIN_GATE_FILE` produces only a warning
at startup and changes nothing. Remove the variable and use the profile's
**Require login to view listens** option to protect its listening history. See [Multiuser operations](/guides/multiuser-operations).

##### TUNETRAIL_BIND_ADDR

- Description: The address to bind to. The default blank value is equivalent to `0.0.0.0`.

##### TUNETRAIL_LISTEN_PORT

- Default: `4110`
- Description: The port TuneTrail will listen on. The container healthcheck follows it; publish the same container port.

##### TUNETRAIL_ENABLE_STRUCTURED_LOGGING

- Default: `false`
- Description: When set to `true`, will log in JSON format.

##### TUNETRAIL_LOG_LEVEL

- Default: `info`
- Description: One of `trace | debug | info | warn | error | fatal`, from the most to the least detailed. Each level also writes everything from the levels after it. Restart the server to apply a change.
  - `debug` adds details of what the server is doing and, once a minute, a `worker_activity` line that counts the steps, wakeups and SQL statements of each background worker.
  - `trace` adds a `request_sql` line for each request that used the database: how many SQL statements it ran and the slowest ones, with their timings and without their values. It is very verbose, so use it only while investigating a slow page and then return to the previous level.

Administrators can read recent log lines at **Administration → Logs** (`/admin/logs`), without access to the host:

- The lines are kept only in memory, as JSON, whatever the console format: at most 5,000 lines and 8 MB, with each line limited to 64 KB (longer lines are shortened and marked `truncated`). Nothing is written to disk and a restart empties the list. A quarter of that space is reserved: the most recent warnings and errors, up to 1,250 lines or 2 MB, are kept however many trace, debug and info lines arrive. These limits are not configurable.
- Choose the minimum level with one click, filter by type, profile, text and request ID, select a request ID to see the whole request, and download the filtered lines as JSON Lines.
- **Log debug details for 30 minutes** changes the level of the running server without a restart; the configured level returns on its own. It does not turn on `trace`, which has to be configured as the log level. Debug and trace output is verbose and shortens how far back the lines below warning go.
- The ingestion health page shows administrators the errors and warnings of the last hour that are still in memory.
- Logs may contain sensitive information, such as titles at debug and trace level or values in a crash report. Review them before sharing.

##### TUNETRAIL_MUSICBRAINZ_URL

- Default: `https://musicbrainz.org`
- Description: The URL TuneTrail will use to contact MusicBrainz. Replace this value if you have your own MusicBrainz mirror.

##### TUNETRAIL_MUSICBRAINZ_RATE_LIMIT

- Default: `1`
- Description: The number of requests to send to the MusicBrainz server per second. Unless you are using your own MusicBrainz mirror, do not touch this value.

##### TUNETRAIL_CONFIG_DIR

- Default: `/etc/tunetrail`
- Description: The location of the database, `conf.toml`, import folders and image caches.
- Upgrades from `/etc/koito`: when no `*_CONFIG_DIR` variable is set, TuneTrail
  keeps using `/etc/koito` if it holds the database (`tunetrail.db` or
  `koito.db`), or if a volume is mounted there and not at `/etc/tunetrail`, and
  logs a notice to move the mount. If both directories hold a database it
  refuses to start; set `TUNETRAIL_CONFIG_DIR` or remove one of them. The old
  path keeps working until 2.0.

Automatic image downloads are limited to 10 MiB per image and 10 seconds per
request, with at most three redirects. Image-provider and MusicBrainz JSON
responses are limited to 8 MiB. A failed image download can fall back to the
default artwork; self-hosted HTTP(S) sources are supported. Images must be JPEG,
PNG or static WebP; animated images and other formats are not supported.

##### TUNETRAIL_FORCE_TZ

- Description: A canonical IANA database time zone name (https://en.wikipedia.org/wiki/List_of_tz_database_time_zones) that TuneTrail will use to serve all clients. Overrides any timezones requested via a `tz` cookie or `tz` query parameter. TuneTrail will fail to start if this value is invalid.

When this option is unset, a valid `tz` query parameter takes precedence over
a valid `tz` cookie; otherwise TuneTrail uses the process timezone. Activity and
streaks use local calendar days. Weekly activity begins on Monday.

##### TUNETRAIL_DISABLE_DEEZER

- Default: `false`
- Description: Disables Deezer as a source for finding artist and album images.

##### TUNETRAIL_DISABLE_COVER_ART_ARCHIVE

- Default: `false`
- Description: Disables Cover Art Archive as a source for finding album images.

##### TUNETRAIL_DISABLE_MUSICBRAINZ

- Default: `false`
- Description: Disables MusicBrainz lookups, including asynchronous searches for missing recording and artist IDs.

##### TUNETRAIL_SUBSONIC_URL

- Required: `true` if TUNETRAIL_SUBSONIC_PARAMS is set
- Description: The URL of your subsonic compatible music server. For example, `https://navidrome.mydomain.com`.

##### TUNETRAIL_SUBSONIC_PARAMS

- Required: `true` if TUNETRAIL_SUBSONIC_URL is set
- Description: The authentication parameters for requests to your subsonic server, in one of these formats:
  - `apiKey=XXX`, for servers that support OpenSubsonic API keys, such as recent versions of Navidrome. Use the key alone: servers refuse it together with `u`, `p`, `t` or `s`. Server configuration and `conf.toml` do not accept that combination.
  - `u=XXX&t=XXX&s=XXX`, for any Subsonic server. An easy way to find them is to open the network tab in the developer tools of your browser of choice and copy them from a request.

  A leading `?` is ignored. TuneTrail sets `v`, `c` and `f` itself: they are ignored in the environment variable and refused in Server configuration and `conf.toml`.
  :::caution
  Set the Subsonic URL and parameters together. If one is missing or malformed, TuneTrail starts without Subsonic and logs a warning that says what is wrong. Server configuration refuses to save such settings.
  :::
  :::note
  TuneTrail checks the connection in the background at startup and logs a warning with the reason if it fails, such as a refused connection or a wrong password. You can submit listens while the server is unavailable. Image and metadata lookups can use it again once it responds, without restarting TuneTrail.
  :::

##### TUNETRAIL_LASTFM_API_KEY

- Required: `false`
- Description: [Last.fm API key](https://www.last.fm/api/authentication) for artist and album images. The account that owns the key must have an active Last.fm Pro subscription. If Last.fm rejects the key with a Pro-required error, TuneTrail logs a warning and skips Last.fm image lookups until the next restart.

##### TUNETRAIL_SKIP_IMPORT

- Default: `false`
- Description: Skips running the importer on startup.

##### TUNETRAIL_DISABLE_RATE_LIMIT

- Default: `false`
- Description: When enabled, disables both sign-in limits (10 attempts per minute for each client and 100 for the whole server) and the request limits of the ListenBrainz and display APIs. Legacy `/apis/web/v1/login` has been removed; scripts must use the HTML login form and its CSRF cookie and token.

##### TUNETRAIL_TRUSTED_PROXIES

- Default: empty
- Description: The reverse proxies that TuneTrail trusts to say who the client is, as a comma-separated list of IP addresses and networks. Example: `127.0.0.1,172.18.0.0/16`. Without a reverse proxy, leave it empty. It is read only from the environment, not from `conf.toml`, and needs a restart.

Some limits are counted per client address: sign-in attempts, requests to the ListenBrainz and display APIs, and open live updates. Behind a reverse proxy, every connection comes from the proxy, so without this setting **everyone behind it shares one limit**. With it, TuneTrail reads the client address from the `X-Forwarded-For` header that the proxy sends.

- The header counts only when the connection comes from a listed address. It is read from the end, and the first address that is not a listed proxy is the client. With several proxies in a row, list all of them.
- `X-Real-IP`, `True-Client-IP` and `Forwarded` are always ignored.
- IPv6 clients are counted by network (`/64`), because one connection usually has a whole network of addresses.
- List only your proxies, not your whole home network: a device inside a listed network can choose the address it is counted under.
- An invalid item, or one that includes every address, such as `0.0.0.0/0`, stops the startup with a message.

If you do not know the address of your proxy, open TuneTrail through it once and look at the log: TuneTrail writes one warning with the address when the header arrives from a local or private address that is not listed. See [Behind a reverse proxy](/guides/installation/#behind-a-reverse-proxy) for an example.

##### TUNETRAIL_THROTTLE_IMPORTS_MS

- Default: `0`
- Description: The amount of time to wait, in milliseconds, between listen imports. Can help when running TuneTrail on low-powered machines.

##### TUNETRAIL_IMPORT_BEFORE_UNIX

- Description: A unix timestamp. If an imported listen has a timestamp after this, it will be discarded.

##### TUNETRAIL_IMPORT_AFTER_UNIX

- Description: A unix timestamp. If an imported listen has a timestamp before this, it will be discarded.

##### TUNETRAIL_BACKFILL_MEDIA_ON_STARTUP

- Default: `true`
- Description: At startup TuneTrail looks for missing artist images, album images and track durations, at most 100 items of each kind per start. Each start begins at a random pending item and wraps around the list, so items that keep failing do not stop the others from being tried. Set to `false` to skip these searches. Opening the page of an artist or album without an image still looks that image up in the background. Image searches wait while an image package from an import is unfinished. `KOITO_BACKFILL_MEDIA_ON_STARTUP` is accepted as a deprecated alias.

##### TUNETRAIL_CORS_ALLOWED_ORIGINS

- Default: No CORS policy
- Description: A comma separated list of origins to allow CORS requests from. The special value `*` allows CORS requests from all origins.

:::danger
Environment variables below this notice are deprecated, and will not work with current versions of TuneTrail.
:::

##### KOITO_SQLITE_ENABLED

- Deprecated as of: `v0.2.1`
- Deprecated because: SQLite is the only supported database as of `v0.2.1`.
- Default: `false` (will always be enabled in `v0.2.0` onwards)
- Description: Enables SQLite instead of PostgreSQL as the database engine. Automatically migrates data from PostgreSQL if `KOITO_DATABASE_URL` is also set on versions `v0.1.8` to `v0.1.10`.

##### KOITO_DATABASE_URL

- Deprecated as of: `v0.2.1`
- Deprecated because: PostgreSQL is no longer a supported database as of `v0.2.1`.
- Required: `true` if you have not yet migrated to SQLite (PostgreSQL support will be deprecated in `v0.2.0` onwards)
- Description: A Postgres connection URI. See https://www.postgresql.org/docs/current/libpq-connect.html#LIBPQ-CONNSTRING-URIS for more information. Having this set will cause automatic migration to SQLite on versions `v0.2.X`. On `v0.3.X` or higher, having this set will cause the application to fail to start.


### Contributing translations

Edit `langs/en.json` and `langs/pt-BR.json` together and restart TuneTrail. Message keys must match. Preserve every named placeholder such as `{{.Count}}`; do not translate placeholder names. Messages that depend on a quantity use JSON objects with `one` and `other` forms, for example:

```json
"quantity.plays": {
  "one": "{{.Count}} play",
  "other": "{{.Count}} plays"
}
```

Plural forms are selected using CLDR, with zero displayed in the plural. Keep user data, environment variable names, URLs, machine-readable timestamps and form values unchanged. Run `go test ./internal/i18n ./internal/webui` to validate the catalogs and presentation. Adding a third supported language also requires a code change.
