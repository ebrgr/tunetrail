# Server configuration field reference (draft)

Status: draft, generated from code for ISSUE-200. Every statement cites its source
file and line in the Go code. Anything that could not be confirmed from the code
is marked **not confirmed**. Example values are fictional.

The server configuration page (`/admin/settings`) renders **29 fields** grouped in
7 cards (the "rules" card has no fields; see the last category). The field list is
`internal/adminui/settings.go:74-105`; the card order and titles are
`internal/adminweb/return.go:17-22`. The task that requested this reference said
"12 fields"; the code manages 29 (17 enrichment fields plus 12 others). The "12"
matches the non-enrichment fields, which the existing user documentation also
calls "these twelve global settings" (`docs/src/content/docs/reference/configuration.md:124`).

## Rules that apply to every field

These rules hold for every field below; the per-field sections only repeat what
differs.

- **Precedence (environment vs file):** a non-empty direct environment variable
  wins over its `_FILE` form, then an explicitly present `conf.toml` value, then
  the built-in default (`internal/cfg/env_alias.go:8-15`,
  `internal/cfg/toml.go:437-449`). The relay fields are the exception: they have
  no environment override at all and resolve only from `conf.toml` or the default
  (`internal/cfg/toml.go:118-121`).
- **`_FILE` forms:** every environment variable also accepts a `_FILE` name whose
  content (trimmed) is used as the value; an explicitly selected empty `_FILE`
  does not fall back to TOML (`internal/cfg/env_alias.go:142-157`).
- **Deprecated `KOITO_` aliases:** the settings that predate the TUNETRAIL
  rename also accept their `KOITO_` name (`internal/cfg/env_alias.go:32-41`).
  Both prefixes set to different values is a startup error; the page shows the
  deprecated variable and the rename suggestion
  (`internal/cfg/env_alias.go:176-187`, `internal/adminui/settings.go:206-213`).
  The enrichment fields never had a `KOITO_` name; they are read under their
  literal `TUNETRAIL_ENRICHMENT_*` names (`internal/cfg/env_alias.go:162-166`).
- **Restart semantics:** a restart is needed whenever the effective value differs
  from the value the running process loaded at startup
  (`internal/cfg/settings_store.go:184`). The page marks such fields with
  "Restart needed" (`internal/adminui/settings.go:239-240`,
  `assets/templates/admin/settings.html:217`). The only exceptions are the
  enrichment switches and priorities, which are mirrored into the running
  database without a restart (`internal/adminui/settings.go:236-238`,
  `internal/cfg/settings_store.go:189-200`,
  `internal/adminui/settings.go:463-478`).
- **Secrets:** the page shows the saved, effective and running values in plain
  text inside the field details (`assets/templates/admin/settings.html:220-249`);
  there is no masking in the template. Two fields hold credentials and are
  marked "Secret: yes" below: `subsonic.params` and `images.lastfm_api_key`.
  The Navidrome password used to generate `subsonic.params` never reaches the
  server (`assets/templates/admin/settings.html:115`).
- **File constraints:** `conf.toml` must be at most 64 KiB
  (`internal/cfg/settings_store.go:228-230`), must declare `schema_version = 1`
  (`internal/cfg/toml.go:172-174`), and must not contain unknown keys
  (`internal/cfg/toml.go:175-177`). The editor on the page only rewrites the
  seven known sections and their known keys
  (`internal/cfg/settings_edit.go:190-229`) and canonicalizes values on save
  (`internal/cfg/settings_edit.go:78-97`).
- **Environment-controlled fields are locked:** a field whose effective value
  comes from an environment variable is disabled on the page and shows the
  controlling variable, including the `_FILE` suffix
  (`internal/adminui/settings.go:194-205`).
- **Origin of each value:** the details of every field show the conf.toml key
  and the origin (default, configuration file, environment, environment file) of
  the saved and effective values (`assets/templates/admin/settings.html:224-246`,
  `internal/adminui/settings.go:111-134`).

## Metadata sources (card: enrichment)

One-line explanation: controls identification and metadata enrichment — a global
switch, a history batch switch, and five controls per provider (Navidrome,
MusicBrainz, ListenBrainz) (`internal/adminui/settings.go:75-91`). The two global
fields sit at the top of the card; each provider's controls are grouped in its own
block (`internal/adminui/settings.go:247-257`).

### `enrichment.enabled` — Enable enrichment

- **Environment variable:** `TUNETRAIL_ENRICHMENT_ENABLED` (plus `_FILE` form) (`internal/cfg/toml.go:83`, `internal/cfg/env_alias.go:142-157`).
- **Type and accepted values:** boolean (`true` or `false`) (`internal/cfg/settings_edit.go:43`, `internal/adminui/settings.go:75`).
- **Default:** `true` (`internal/cfg/toml.go:83`).
- **Validation:** must be `true` or `false` (`internal/cfg/toml.go:274-276`).
- **Restart needed:** no; the switch is mirrored to the running server after saving (`internal/adminui/settings.go:236-238`, `internal/cfg/settings_store.go:189-200`).
- **Precedence:** environment > `_FILE` > TOML > default (`internal/cfg/env_alias.go:8-15`).
- **Secret:** no.
- **Description:** turns on identification and metadata enrichment for the whole server (`internal/adminui/settings.go:75`). When disabled, the home and category rankings show a notice instead of the metadata charts (`docs/src/content/docs/reference/configuration.md:69`).

### `enrichment.history_enabled` — Enrich listening history

- **Environment variable:** `TUNETRAIL_ENRICHMENT_HISTORY_ENABLED` (plus `_FILE` form) (`internal/cfg/toml.go:84`).
- **Type and accepted values:** boolean (`internal/cfg/settings_edit.go:42`, `internal/adminui/settings.go:76`).
- **Default:** `true` (`internal/cfg/toml.go:84`).
- **Validation:** must be `true` or `false` (`internal/cfg/toml.go:271-273`).
- **Restart needed:** no (`internal/adminui/settings.go:236-238`, `internal/cfg/settings_store.go:189-200`).
- **Precedence:** environment > `_FILE` > TOML > default (`internal/cfg/env_alias.go:8-15`).
- **Secret:** no.
- **Description:** the batch that enriches existing listening history starts automatically; turn it off to pause historical enrichment without stopping new listens (`internal/adminui/settings.go:76`).

### Navidrome (provider fields)

The Navidrome provider is the Subsonic connection configured in the Subsonic card
(`internal/adminui/settings.go:250`, `assets/templates/admin/settings.html:83-85`).

#### `enrichment.navidrome_enabled` — Navidrome enabled

- **Environment variable:** `TUNETRAIL_ENRICHMENT_NAVIDROME_ENABLED` (plus `_FILE` form) (`internal/cfg/toml.go:85`).
- **Type and accepted values:** boolean (`internal/cfg/settings_edit.go:44`, `internal/adminui/settings.go:77`).
- **Default:** `true` (`internal/cfg/toml.go:85`).
- **Validation:** must be `true` or `false` (`internal/cfg/toml.go:277-279`).
- **Restart needed:** no (`internal/adminui/settings.go:236-238`, `internal/cfg/settings_store.go:189-200`).
- **Precedence:** environment > `_FILE` > TOML > default (`internal/cfg/env_alias.go:8-15`).
- **Secret:** no.
- **Description:** enables this enrichment source (`internal/adminui/settings.go:77`).

#### `enrichment.navidrome_priority` — Navidrome order

- **Environment variable:** `TUNETRAIL_ENRICHMENT_NAVIDROME_PRIORITY` (plus `_FILE` form) (`internal/cfg/toml.go:86`).
- **Type and accepted values:** integer, `0` to `1000000` (`internal/cfg/settings_edit.go:45`, `internal/cfg/toml.go:280-282`).
- **Default:** `100` (`internal/cfg/toml.go:86`).
- **Validation:** integer between `0` and `1000000` (`internal/cfg/toml.go:280-282`).
- **Restart needed:** no (`internal/adminui/settings.go:236-238`, `internal/cfg/settings_store.go:189-200`).
- **Precedence:** environment > `_FILE` > TOML > default (`internal/cfg/env_alias.go:8-15`).
- **Secret:** no.
- **Description:** order of the enrichment chains; lower values run first (`internal/adminui/settings.go:78`).

#### `enrichment.navidrome_rate` — Navidrome request limit

- **Environment variable:** `TUNETRAIL_ENRICHMENT_NAVIDROME_RATE` (plus `_FILE` form) (`internal/cfg/toml.go:87`).
- **Type and accepted values:** integer, `1` to `100` (`internal/cfg/settings_edit.go:46`, `internal/cfg/toml.go:283-285`).
- **Default:** `1` (`internal/cfg/toml.go:87`).
- **Validation:** integer between `1` and `100` (`internal/cfg/toml.go:283-285`).
- **Restart needed:** yes; only switches and priorities apply without a restart (`internal/adminui/settings.go:236-238`, `internal/cfg/settings_store.go:194-199`).
- **Precedence:** environment > `_FILE` > TOML > default (`internal/cfg/env_alias.go:8-15`).
- **Secret:** no.
- **Description:** maximum Navidrome enrichment requests per second (`internal/adminui/settings.go:79`).

#### `enrichment.navidrome_per_minute` — Navidrome requests per minute

- **Environment variable:** `TUNETRAIL_ENRICHMENT_NAVIDROME_PER_MINUTE` (plus `_FILE` form) (`internal/cfg/toml.go:82`).
- **Type and accepted values:** integer, `1` to `6000` (`internal/cfg/settings_edit.go:39`, `internal/cfg/toml.go:268-270`).
- **Default:** `60` (`internal/cfg/toml.go:82`).
- **Validation:** integer between `1` and `6000` (`internal/cfg/toml.go:268-270`).
- **Restart needed:** yes; the page description itself says "Restart to apply" (`internal/adminui/settings.go:80`).
- **Precedence:** environment > `_FILE` > TOML > default (`internal/cfg/env_alias.go:8-15`).
- **Secret:** no.
- **Description:** paced request ceiling per minute, within the service limit (`internal/adminui/settings.go:80`).

#### `enrichment.navidrome_timeout` — Navidrome timeout

- **Environment variable:** `TUNETRAIL_ENRICHMENT_NAVIDROME_TIMEOUT` (plus `_FILE` form) (`internal/cfg/toml.go:88`).
- **Type and accepted values:** integer, `1` to `60` (`internal/cfg/settings_edit.go:47`, `internal/cfg/toml.go:286-288`).
- **Default:** `5` (`internal/cfg/toml.go:88`).
- **Validation:** integer between `1` and `60` (`internal/cfg/toml.go:286-288`).
- **Restart needed:** yes (`internal/adminui/settings.go:236-238`, `internal/cfg/settings_store.go:194-199`).
- **Precedence:** environment > `_FILE` > TOML > default (`internal/cfg/env_alias.go:8-15`).
- **Secret:** no.
- **Description:** request timeout in seconds for this provider (`internal/adminui/settings.go:81`).

### MusicBrainz (provider fields)

The MusicBrainz provider uses the connection configured in the MusicBrainz card
(`assets/templates/admin/settings.html:83-85`).

#### `enrichment.musicbrainz_enabled` — MusicBrainz enabled

- **Environment variable:** `TUNETRAIL_ENRICHMENT_MUSICBRAINZ_ENABLED` (plus `_FILE` form) (`internal/cfg/toml.go:90`).
- **Type and accepted values:** boolean (`internal/cfg/settings_edit.go:48`, `internal/adminui/settings.go:82`).
- **Default:** `true` (`internal/cfg/toml.go:90`).
- **Validation:** must be `true` or `false` (`internal/cfg/toml.go:289-291`).
- **Restart needed:** no (`internal/adminui/settings.go:236-238`, `internal/cfg/settings_store.go:189-200`).
- **Precedence:** environment > `_FILE` > TOML > default (`internal/cfg/env_alias.go:8-15`).
- **Secret:** no.
- **Description:** enables this enrichment source (`internal/adminui/settings.go:82`).

#### `enrichment.musicbrainz_priority` — MusicBrainz order

- **Environment variable:** `TUNETRAIL_ENRICHMENT_MUSICBRAINZ_PRIORITY` (plus `_FILE` form) (`internal/cfg/toml.go:91`).
- **Type and accepted values:** integer, `0` to `1000000` (`internal/cfg/settings_edit.go:49`, `internal/cfg/toml.go:292-294`).
- **Default:** `150` (`internal/cfg/toml.go:91`).
- **Validation:** integer between `0` and `1000000` (`internal/cfg/toml.go:292-294`).
- **Restart needed:** no (`internal/adminui/settings.go:236-238`, `internal/cfg/settings_store.go:189-200`).
- **Precedence:** environment > `_FILE` > TOML > default (`internal/cfg/env_alias.go:8-15`).
- **Secret:** no.
- **Description:** order of the enrichment chains; lower values run first (`internal/adminui/settings.go:83`).

#### `enrichment.musicbrainz_rate` — MusicBrainz request limit

- **Environment variable:** `TUNETRAIL_ENRICHMENT_MUSICBRAINZ_RATE` (plus `_FILE` form) (`internal/cfg/toml.go:92`).
- **Type and accepted values:** integer, `0` to `100` (`internal/cfg/settings_edit.go:50`, `internal/cfg/toml.go:295-297`).
- **Default:** `0` (`internal/cfg/toml.go:92`).
- **Validation:** integer between `0` and `100` (`internal/cfg/toml.go:295-297`).
- **Restart needed:** yes; the page description itself says "Restart to apply" (`internal/adminui/settings.go:84`).
- **Precedence:** environment > `_FILE` > TOML > default (`internal/cfg/env_alias.go:8-15`).
- **Secret:** no.
- **Description:** `0` uses only the shared `musicbrainz.rate_limit`; a positive value adds an enrichment-only ceiling within that shared limit (`internal/adminui/settings.go:84`).

#### `enrichment.musicbrainz_per_minute` — MusicBrainz requests per minute

- **Environment variable:** `TUNETRAIL_ENRICHMENT_MUSICBRAINZ_PER_MINUTE` (plus `_FILE` form) (`internal/cfg/toml.go:81`).
- **Type and accepted values:** integer, `1` to `6000` (`internal/cfg/settings_edit.go:40`, `internal/cfg/toml.go:265-267`).
- **Default:** `60` (`internal/cfg/toml.go:81`).
- **Validation:** integer between `1` and `6000` (`internal/cfg/toml.go:265-267`).
- **Restart needed:** yes; the page description itself says "Restart to apply" (`internal/adminui/settings.go:85`).
- **Precedence:** environment > `_FILE` > TOML > default (`internal/cfg/env_alias.go:8-15`).
- **Secret:** no.
- **Description:** paced request ceiling per minute, within the service limit (`internal/adminui/settings.go:85`).

#### `enrichment.musicbrainz_timeout` — MusicBrainz timeout

- **Environment variable:** `TUNETRAIL_ENRICHMENT_MUSICBRAINZ_TIMEOUT` (plus `_FILE` form) (`internal/cfg/toml.go:93`).
- **Type and accepted values:** integer, `1` to `60` (`internal/cfg/settings_edit.go:51`, `internal/cfg/toml.go:298-300`).
- **Default:** `20` (`internal/cfg/toml.go:93`).
- **Validation:** integer between `1` and `60` (`internal/cfg/toml.go:298-300`).
- **Restart needed:** yes (`internal/adminui/settings.go:236-238`, `internal/cfg/settings_store.go:194-199`).
- **Precedence:** environment > `_FILE` > TOML > default (`internal/cfg/env_alias.go:8-15`).
- **Secret:** no.
- **Description:** request timeout in seconds for this provider (`internal/adminui/settings.go:86`).

### ListenBrainz (provider fields)

#### `enrichment.listenbrainz_enabled` — ListenBrainz enabled

- **Environment variable:** `TUNETRAIL_ENRICHMENT_LISTENBRAINZ_ENABLED` (plus `_FILE` form) (`internal/cfg/toml.go:94`).
- **Type and accepted values:** boolean (`internal/cfg/settings_edit.go:52`, `internal/adminui/settings.go:87`).
- **Default:** `true` (`internal/cfg/toml.go:94`).
- **Validation:** must be `true` or `false` (`internal/cfg/toml.go:301-303`).
- **Restart needed:** no (`internal/adminui/settings.go:236-238`, `internal/cfg/settings_store.go:189-200`).
- **Precedence:** environment > `_FILE` > TOML > default (`internal/cfg/env_alias.go:8-15`).
- **Secret:** no.
- **Description:** enables this enrichment source (`internal/adminui/settings.go:87`).

#### `enrichment.listenbrainz_priority` — ListenBrainz order

- **Environment variable:** `TUNETRAIL_ENRICHMENT_LISTENBRAINZ_PRIORITY` (plus `_FILE` form) (`internal/cfg/toml.go:95`).
- **Type and accepted values:** integer, `0` to `1000000` (`internal/cfg/settings_edit.go:53`, `internal/cfg/toml.go:304-306`).
- **Default:** `200` (`internal/cfg/toml.go:95`).
- **Validation:** integer between `0` and `1000000` (`internal/cfg/toml.go:304-306`).
- **Restart needed:** no (`internal/adminui/settings.go:236-238`, `internal/cfg/settings_store.go:189-200`).
- **Precedence:** environment > `_FILE` > TOML > default (`internal/cfg/env_alias.go:8-15`).
- **Secret:** no.
- **Description:** order of the enrichment chains; lower values run first (`internal/adminui/settings.go:88`).

#### `enrichment.listenbrainz_rate` — ListenBrainz request limit

- **Environment variable:** `TUNETRAIL_ENRICHMENT_LISTENBRAINZ_RATE` (plus `_FILE` form) (`internal/cfg/toml.go:96`).
- **Type and accepted values:** integer, `1` to `100` (`internal/cfg/settings_edit.go:54`, `internal/cfg/toml.go:307-309`).
- **Default:** `1` (`internal/cfg/toml.go:96`).
- **Validation:** integer between `1` and `100` (`internal/cfg/toml.go:307-309`).
- **Restart needed:** yes (`internal/adminui/settings.go:236-238`, `internal/cfg/settings_store.go:194-199`).
- **Precedence:** environment > `_FILE` > TOML > default (`internal/cfg/env_alias.go:8-15`).
- **Secret:** no.
- **Description:** maximum ListenBrainz enrichment requests per second (`internal/adminui/settings.go:89`).

#### `enrichment.listenbrainz_per_minute` — ListenBrainz requests per minute

- **Environment variable:** `TUNETRAIL_ENRICHMENT_LISTENBRAINZ_PER_MINUTE` (plus `_FILE` form) (`internal/cfg/toml.go:80`).
- **Type and accepted values:** integer, `1` to `6000` (`internal/cfg/settings_edit.go:38`, `internal/cfg/toml.go:262-264`).
- **Default:** `60` (`internal/cfg/toml.go:80`).
- **Validation:** integer between `1` and `6000` (`internal/cfg/toml.go:262-264`).
- **Restart needed:** yes; the page description itself says "Restart to apply" (`internal/adminui/settings.go:90`).
- **Precedence:** environment > `_FILE` > TOML > default (`internal/cfg/env_alias.go:8-15`).
- **Secret:** no.
- **Description:** paced request ceiling per minute, within the service limit (`internal/adminui/settings.go:90`).

#### `enrichment.listenbrainz_timeout` — ListenBrainz timeout

- **Environment variable:** `TUNETRAIL_ENRICHMENT_LISTENBRAINZ_TIMEOUT` (plus `_FILE` form) (`internal/cfg/toml.go:97`).
- **Type and accepted values:** integer, `1` to `60` (`internal/cfg/settings_edit.go:55`, `internal/cfg/toml.go:310-312`).
- **Default:** `5` (`internal/cfg/toml.go:97`).
- **Validation:** integer between `1` and `60` (`internal/cfg/toml.go:310-312`).
- **Restart needed:** yes (`internal/adminui/settings.go:236-238`, `internal/cfg/settings_store.go:194-199`).
- **Precedence:** environment > `_FILE` > TOML > default (`internal/cfg/env_alias.go:8-15`).
- **Secret:** no.
- **Description:** request timeout in seconds for this provider (`internal/adminui/settings.go:91`).

## General and log (card: general)

One-line explanation: basic server behavior: log verbosity and automatic release-note opening.

### `logging.level` — Log level

- **Environment variable:** `TUNETRAIL_LOG_LEVEL` (deprecated alias `KOITO_LOG_LEVEL`; plus `_FILE` forms) (`internal/cfg/cfg.go:26`, `internal/cfg/env_alias.go:33`).
- **Type and accepted values:** string, one of `trace`, `debug`, `info`, `warn`, `error`, `fatal`; the page offers them in a select (`internal/cfg/toml.go:321-325`, `internal/adminui/settings.go:218-221`).
- **Default:** `info` (`internal/cfg/toml.go:98`).
- **Validation:** must be one of the six levels (`internal/cfg/toml.go:321-325`).
- **Restart needed:** yes (`internal/cfg/settings_store.go:184`).
- **Precedence:** environment > `_FILE` > TOML > default (`internal/cfg/env_alias.go:8-15`).
- **Secret:** no.
- **Description:** controls the detail written to the application log (`internal/adminui/settings.go:95`).

### `interface.show_news` — Open release notes automatically

- **Environment variable:** `TUNETRAIL_SHOW_NEWS` (also `_FILE`).
- **Type:** boolean, shown as a checkbox beside the log level.
- **Default:** `true`.
- **Restart needed:** yes; saving does not change the running process.
- **Precedence:** environment > `_FILE` > TOML > default. Overrides lock the checkbox.
- **Persistence:** written to `conf.toml` only when the value changes.
- **Effect:** disabled servers skip automatic requests and popups and advance each visiting browser's seen-version marker. About TuneTrail still opens the notes manually.

### `interface.check_updates` — Announce new versions

- **Environment variable:** `TUNETRAIL_CHECK_UPDATES` (also `_FILE`).
- **Type:** boolean, shown as a checkbox.
- **Default:** `true`.
- **Restart needed:** yes.
- **Precedence:** environment > `_FILE` > TOML > default. Overrides lock the checkbox.
- **Effect:** asks GitHub for the latest release at startup and once a day; signed-in accounts see a bar when it is newer. Disabled servers make no request.

## Time (card: time)

One-line explanation: the application-wide forced time zone (`internal/adminui/settings.go:104`).

### `time.force_tz` — Application time zone

- **Environment variable:** `TUNETRAIL_FORCE_TZ` (deprecated alias `KOITO_FORCE_TZ`; plus `_FILE` forms) (`internal/cfg/cfg.go:47`, `internal/cfg/env_alias.go:40`).
- **Type and accepted values:** string, an IANA time zone name such as `America/Sao_Paulo` (`internal/adminui/settings.go:104`).
- **Default:** empty (`internal/cfg/toml.go:101`).
- **Validation:** when non-empty it must be a loadable IANA time zone (`internal/cfg/toml.go:372-376`).
- **Restart needed:** yes (`internal/cfg/settings_store.go:184`).
- **Precedence:** environment > `_FILE` > TOML > default (`internal/cfg/env_alias.go:8-15`).
- **Secret:** no.
- **Description:** forces the application time zone; leave empty for automatic selection (`internal/adminui/settings.go:104`). The page explains that an empty value uses the request or process time zone (`assets/templates/admin/settings.html:53-59`).

## MusicBrainz (card: musicbrainz)

One-line explanation: the connection to the MusicBrainz service — base address,
shared request rate and a kill switch (`internal/adminui/settings.go:96-98`).

### `musicbrainz.url` — MusicBrainz URL

- **Environment variable:** `TUNETRAIL_MUSICBRAINZ_URL` (deprecated alias `KOITO_MUSICBRAINZ_URL`; plus `_FILE` forms) (`internal/cfg/cfg.go:27`, `internal/cfg/env_alias.go:34`).
- **Type and accepted values:** string, an HTTP(S) base URL (`internal/cfg/toml.go:252-258`).
- **Default:** `https://musicbrainz.org` (`internal/cfg/cfg.go:15`, `internal/cfg/toml.go:98`).
- **Validation:** must parse as an HTTP(S) URL with a host, without userinfo, query or fragment; trailing `/` is trimmed (`internal/cfg/toml.go:252-258`, `internal/cfg/toml.go:326-330`). When the host is the official `musicbrainz.org` on its standard ports, `musicbrainz.rate_limit` must be `1` (`internal/cfg/toml.go:335-339`).
- **Restart needed:** yes (`internal/cfg/settings_store.go:184`).
- **Precedence:** environment > `_FILE` > TOML > default (`internal/cfg/env_alias.go:8-15`).
- **Secret:** no.
- **Description:** base URL of the MusicBrainz server used for lookups; replace it for a mirror (`internal/adminui/settings.go:96`).

### `musicbrainz.rate_limit` — MusicBrainz rate limit

- **Environment variable:** `TUNETRAIL_MUSICBRAINZ_RATE_LIMIT` (deprecated alias `KOITO_MUSICBRAINZ_RATE_LIMIT`; plus `_FILE` forms) (`internal/cfg/cfg.go:28`, `internal/cfg/env_alias.go:34`).
- **Type and accepted values:** integer, positive (`internal/cfg/toml.go:331-334`).
- **Default:** `1` (`internal/cfg/toml.go:99`).
- **Validation:** must be a positive integer (`internal/cfg/toml.go:331-334`); the official MusicBrainz server requires exactly `1` (`internal/cfg/toml.go:335-339`).
- **Restart needed:** yes (`internal/cfg/settings_store.go:184`).
- **Precedence:** environment > `_FILE` > TOML > default (`internal/cfg/env_alias.go:8-15`).
- **Secret:** no.
- **Description:** requests per second sent to MusicBrainz, shared by the resolver and the MusicBrainz enrichment source (`internal/adminui/settings.go:97`, `internal/adminui/settings.go:84`).

### `musicbrainz.disabled` — Disable MusicBrainz

- **Environment variable:** `TUNETRAIL_DISABLE_MUSICBRAINZ` (deprecated alias `KOITO_DISABLE_MUSICBRAINZ`; plus `_FILE` forms) (`internal/cfg/cfg.go:35`, `internal/cfg/env_alias.go:36`).
- **Type and accepted values:** boolean (`internal/cfg/settings_edit.go:60`).
- **Default:** `false` (`internal/cfg/toml.go:99`).
- **Validation:** must be `true` or `false` (`internal/cfg/toml.go:340-344`).
- **Restart needed:** yes (`internal/cfg/settings_store.go:184`).
- **Precedence:** environment > `_FILE` > TOML > default (`internal/cfg/env_alias.go:8-15`).
- **Secret:** no.
- **Description:** disables all uses of MusicBrainz (`internal/adminui/settings.go:98`). The enrichment card warns when the MusicBrainz enrichment source is unavailable because this switch is on (`assets/templates/admin/settings.html:86-89`).

## Images (card: images)

One-line explanation: artwork providers — toggles for Deezer and Cover Art
Archive and the Last.fm API key (`internal/adminui/settings.go:99-101`).

### `images.disable_deezer` — Disable Deezer images

- **Environment variable:** `TUNETRAIL_DISABLE_DEEZER` (deprecated alias `KOITO_DISABLE_DEEZER`; plus `_FILE` forms) (`internal/cfg/cfg.go:33`, `internal/cfg/env_alias.go:35`).
- **Type and accepted values:** boolean (`internal/cfg/settings_edit.go:61`).
- **Default:** `false` (`internal/cfg/toml.go:100`).
- **Validation:** must be `true` or `false` (`internal/cfg/toml.go:340-344`).
- **Restart needed:** yes (`internal/cfg/settings_store.go:184`).
- **Precedence:** environment > `_FILE` > TOML > default (`internal/cfg/env_alias.go:8-15`).
- **Secret:** no.
- **Description:** disables the Deezer artwork provider (`internal/adminui/settings.go:99`).

### `images.disable_cover_art_archive` — Disable Cover Art Archive

- **Environment variable:** `TUNETRAIL_DISABLE_COVER_ART_ARCHIVE` (deprecated alias `KOITO_DISABLE_COVER_ART_ARCHIVE`; plus `_FILE` forms) (`internal/cfg/cfg.go:34`, `internal/cfg/env_alias.go:35-36`).
- **Type and accepted values:** boolean (`internal/cfg/settings_edit.go:62`).
- **Default:** `false` (`internal/cfg/toml.go:100`).
- **Validation:** must be `true` or `false` (`internal/cfg/toml.go:340-344`).
- **Restart needed:** yes (`internal/cfg/settings_store.go:184`).
- **Precedence:** environment > `_FILE` > TOML > default (`internal/cfg/env_alias.go:8-15`).
- **Secret:** no.
- **Description:** disables the Cover Art Archive provider (`internal/adminui/settings.go:100`).

### `images.lastfm_api_key` — Last.fm API key

- **Environment variable:** `TUNETRAIL_LASTFM_API_KEY` (deprecated alias `KOITO_LASTFM_API_KEY`; plus `_FILE` forms) (`internal/cfg/cfg.go:38`, `internal/cfg/env_alias.go:37`).
- **Type and accepted values:** string (`internal/cfg/settings_edit.go:63`).
- **Default:** empty (`internal/cfg/toml.go:101`).
- **Validation:** no validation beyond TOML string typing; `validateManaged` does not check its content (`internal/cfg/toml.go:316-378`).
- **Restart needed:** yes (`internal/cfg/settings_store.go:184`).
- **Precedence:** environment > `_FILE` > TOML > default (`internal/cfg/env_alias.go:8-15`).
- **Secret:** yes; it is an API key and the page shows it in plain text when set (`assets/templates/admin/settings.html:220-249`).
- **Description:** enables Last.fm artwork lookup when set (`internal/adminui/settings.go:101`).

## Subsonic (card: subsonic)

One-line explanation: connection to a Subsonic-compatible server (for example
Navidrome) used to find artists, albums and artwork (`internal/adminui/settings.go:102-103`).

### `subsonic.url` — Subsonic URL

- **Environment variable:** `TUNETRAIL_SUBSONIC_URL` (deprecated alias `KOITO_SUBSONIC_URL`; plus `_FILE` forms) (`internal/cfg/cfg.go:36`, `internal/cfg/env_alias.go:36-37`).
- **Type and accepted values:** string, an HTTP(S) base URL; example `https://navidrome.example.net` (fictional) (`internal/cfg/toml.go:252-258`).
- **Default:** empty (`internal/cfg/toml.go:101`).
- **Validation:** must be set together with `subsonic.params`, or both empty; when set it must be an HTTP(S) base URL without userinfo, query or fragment (`validateSubsonicPair` in `internal/cfg/toml.go`). Saving refuses other values; at startup they only turn Subsonic off, with a warning (`checkSubsonic` in `internal/cfg/cfg.go`).
- **Restart needed:** yes (`internal/cfg/settings_store.go:184`).
- **Precedence:** environment > `_FILE` > TOML > default (`internal/cfg/env_alias.go:8-15`).
- **Secret:** no.
- **Description:** the server used to find artists, albums and artwork (`internal/adminui/settings.go:102`).

### `subsonic.params` — Subsonic parameters

- **Environment variable:** `TUNETRAIL_SUBSONIC_PARAMS` (deprecated alias `KOITO_SUBSONIC_PARAMS`; plus `_FILE` forms) (`internal/cfg/cfg.go:37`, `internal/cfg/env_alias.go:37`).
- **Type and accepted values:** string, URL-encoded query parameters (`internal/cfg/toml.go:354-370`).
- **Default:** empty (`internal/cfg/toml.go:101`).
- **Validation:** saving refuses values that break these rules, while startup only turns Subsonic off with a warning (`checkSubsonic` in `internal/cfg/cfg.go`); must be set together with `subsonic.url`, or both empty; must parse as a query; an optional leading `?` is ignored; must contain either `apiKey` alone, or `u` and either `p` or the pair `t`+`s`; `apiKey` together with `u`, `p`, `t` or `s` is rejected (`validateSubsonic` in `internal/cfg/toml.go`); the reserved keys `f`, `v`, `c`, `query`, `id`, `artistcount`, `songcount` and `albumcount` are rejected.
- **Restart needed:** yes (`internal/cfg/settings_store.go:184`).
- **Precedence:** environment > `_FILE` > TOML > default (`internal/cfg/env_alias.go:8-15`).
- **Secret:** yes; the API key (`apiKey`) gives access as its user until it is revoked, and the token (`t`) and salt (`s`) act as the user's credentials — anyone who has them can use Navidrome as that user (`assets/templates/admin/settings.html:131-134`). The page shows the parameters in plain text (`assets/templates/admin/settings.html:220-249`).
- **Description:** the query parameters used to access the server: `apiKey`, or `u`, `t` and `s` (`internal/adminui/settings.go:114`). The page can fill in an API key, or generate `u`, `t` and `s` from a Navidrome username and password entered in the browser; the password is never saved or sent to TuneTrail (`assets/templates/admin/settings.html:131-134`).

## Network and relay (card: network)

One-line explanation: instance-wide network policy for the ListenBrainz relay;
both options exist only in `conf.toml` with no environment variables
(`internal/cfg/toml.go:118-121`, `internal/adminui/settings.go:93-94`).

### `relay.allow_http` — Allow relay over HTTP

- **Environment variable:** none; `RELAY_ALLOW_HTTP` shown on the page is an internal identifier, not a variable name (`internal/cfg/toml.go:118-121`, `internal/adminui/settings.go:93`).
- **Type and accepted values:** boolean (`internal/cfg/settings_edit.go:66`).
- **Default:** `false` (`internal/cfg/toml.go:101`).
- **Validation:** must be `true` or `false` (`internal/cfg/toml.go:340-344`).
- **Restart needed:** yes; the page description itself says "Restart to apply" (`internal/adminui/settings.go:93`).
- **Precedence:** TOML > default only; environment variables do not apply (`internal/cfg/toml.go:118-121`).
- **Secret:** no.
- **Description:** lets every profile send its relay over unencrypted HTTP (`internal/adminui/settings.go:93`).

### `relay.allow_private_network` — Allow relay on private networks

- **Environment variable:** none; `RELAY_ALLOW_PRIVATE_NETWORK` shown on the page is an internal identifier, not a variable name (`internal/cfg/toml.go:118-121`, `internal/adminui/settings.go:94`).
- **Type and accepted values:** boolean (`internal/cfg/settings_edit.go:67`).
- **Default:** `false` (`internal/cfg/toml.go:101`).
- **Validation:** must be `true` or `false` (`internal/cfg/toml.go:340-344`).
- **Restart needed:** yes; the page description itself says "Restart to apply" (`internal/adminui/settings.go:94`).
- **Precedence:** TOML > default only; environment variables do not apply (`internal/cfg/toml.go:118-121`).
- **Secret:** no.
- **Description:** lets every profile owner use a relay on this server or the local network through `GET /validate-token` and `POST /submit-listens`; cloud metadata addresses stay blocked (`internal/adminui/settings.go:94`).

## Metadata rules (card: rules) — no fields

One-line explanation: server-wide metadata rules. This card has no setting
fields and its forms post to their own actions; it is rendered by its own
handler (`internal/adminweb/return.go:20-21`, `internal/adminui/settings.go:70-71`,
`internal/adminui/settings.go:150-152`, `internal/adminui/settings.go:344-345` —
ISSUE-270).

## conf.toml keys the code reads that are not on the page

- **`schema_version`** (top-level): required and must be exactly `1`; a file
  without it, or with another value, fails to load
  (`internal/cfg/toml.go:32-33`, `internal/cfg/toml.go:172-174`). It is a
  format version marker, not a setting: it has no environment variable, no
  default, no validation range, and no field on the page. When the editor
  creates a `conf.toml` that did not exist, it writes `schema_version = 1`
  (`internal/cfg/settings_edit.go:161`).

No other TOML keys are read: decoding rejects any unknown option
(`internal/cfg/toml.go:175-177`), and every other key of the TOML schema maps
to one of the 29 page fields above (`internal/cfg/toml.go:32-77`,
`internal/cfg/toml.go:181-250`).

## Not confirmed

- The exact user-visible effects of `images.lastfm_api_key` beyond enabling the
  Last.fm artwork provider (`internal/adminui/settings.go:101`): **not
  confirmed** in this draft (the lookup code paths were not audited here).
- A precise list of which log lines each `logging.level` value emits: **not
  confirmed**; the page only states that it controls the detail written to the
  application log (`internal/adminui/settings.go:95`).
- Which internal component consumes `enrichment.*_rate` versus
  `enrichment.*_per_minute` at request time: **not confirmed**; the draft only
  records the accepted ranges and the restart semantics from the code above.
