---
title: Dashboard reading API
description: Stable ListenBrainz reads and the TuneTrail statistics extension for external dashboards.
---

## Three contract layers

Use the profile's URL name (for example, fictional `casa`) as `{u}`.
Include any deployment subpath before `/apis`.

1. Stable ListenBrainz subset: `/apis/listenbrainz/1`. This layer follows
   upstream, with the deliberate differences below. It is not the complete API.
2. Stable TuneTrail extension: `GET /apis/tunetrail/v1/stats` by profile key.
   Together with `GET /apis/tunetrail/v1/listens`, this preserves the existing
   key-based statistics and history formats.
3. Unstable internal API: the remaining routes under `/apis/tunetrail/v1`,
   including `/profiles/{slug}/stats` and the three administrative relay operations. Sharing the
   namespace does not give these routes the stable layer 2 contract.

All former `/apis/web/v1` addresses return 404 without redirects, for every
method, including preflight. Update manually configured healthchecks and monitors
to `/apis/tunetrail/v1/health`. Browser URLs are unchanged.

## Keys and privacy

Create and label one profile API key per consumer, for example "Homepage"
and "Glance", in **My account → API keys** (or select the profile in Administration).
Revoke a consumer's key individually without deleting history or disconnecting
other consumers. Use HTTPS and keep dashboard configuration private.

Send `Authorization: Token YOUR_PROFILE_KEY`. There is no read-only key:
this same key can submit listens. A dashboard key has the profile's existing
player permissions; no extra credential or read scope is needed.

ListenBrainz reads of public profiles work without a key and ignore credentials.
Private profiles require their own key in that header; another profile's key,
a session cookie or `?token=` does not grant access. Denied and missing profiles
both return 404. Only `validate-token` also accepts the upstream `?token=`
fallback; prefer the header because external proxies may log URLs.

The TuneTrail extension resolves its profile from the key, even with multiple
profiles or a private profile. An explicit invalid/revoked key returns 401 and
never falls back to a cookie or public profile. Its existing header parsing
accepts case-insensitive `Token` and whitespace separators, but exactly one
Authorization header and a key of at most 1024 bytes are required.

For compatibility, omitting Authorization on `/stats` or `/listens` still uses the existing
single-profile/session path: multiple profiles return 409; one public profile
works anonymously; one private profile needs an authorized session or returns
404. This fallback is legacy behavior, not the stable dashboard contract.
A query token does not select a profile.

## Routes, formats and differences

All paths in layer 1 below are relative to `/apis/listenbrainz/1`.
For layer 3, abbreviated paths share the `/apis/tunetrail/v1` prefix.
All examples and numbers are fictional.

| Layer | Method and path | Response / deliberate differences |
| --- | --- | --- |
| 1 | `GET /validate-token` | `{code:200,message:"Token valid.",valid:true,user_name:"casa"}`; header or upstream query fallback |
| 1 | `GET /search/users` | `{users:[{user_name:slug}]}`; case-insensitive slug substring, at most 10 users in stable slug order, no authentication; `%` and `_` are literal; private profiles appear by name only, their data keeps the key gate |
| 1 | `POST /delete-listen` | `{status:"ok"}`; removes the key's profile listens matching `recording_msid` and `listened_at` |
| 1 | `POST /playing-now/delete` | `{status:"ok"}`; clears the current track of the key's profile, also 200 when nothing is playing; 404 when `client` differs from the submitting client |
| 1 | `POST /submit-listens` | `{status:"ok"}`; durable admission with asynchronous resolution and local metadata allowlist; playing-now may include a derived MSID |
| 1 | `GET /user/{u}/listen-count` | `{payload:{count:123}}`; only dated history, private-profile key gate |
| 1 | `GET /stats/user/{u}/artists` | `payload.artists[]` with `artist_name, artist_mbid, listen_count`, count/offset/total and snapshot bounds; 204 without dated data |
| 1 | `GET /stats/user/{u}/recordings` | `payload.recordings[]` with track/artist/release names, available MBIDs and listen_count, pagination/snapshot fields; 204 without dated data |
| 1 | `GET /stats/user/{u}/releases` | `payload.releases[]` with release/artist names, available MBIDs, listen_count and total_release_count; same ranking pagination and 204 policy |
| 1 | `GET /stats/user/{u}/listening-activity` | `payload.listening_activity[]` with from_ts, to_ts, time_range and listen_count; UTC comparison periods, no pagination; 204 without dated data |
| 1 | `GET /stats/user/{u}/artist-evolution-activity` | `payload.artist_evolution_activity[]` with `time_unit, artist_name, artist_mbid, listen_count`; raw rows, no pagination; units follow the range (`week`/`this_week` weekdays, `month`/`this_month` month days, longer ranges month names, `all_time` calendar years); null `artist_mbid` when unknown; 204 without dated data |
| 1 | `GET /stats/user/{u}/daily-activity` | `payload.daily_activity` object with Monday..Sunday keys, 24 UTC hours each (`hour, listen_count`), always fully zero-filled; ranking calendar periods, no pagination (count/offset ignored); 204 without dated data |
| 1 | `GET /stats/user/{u}/genre-activity` | `payload.genre_activity[]` with `genre, hour, listen_count`; raw rows without zero-fill and without a `source` field; at most ten genres per hour (alphabetical tiebreak); 204 without data |
| 1 | `GET /user/{u}/playing-now` | `{payload:{count:0,user_id:"casa",playing_now:true,listens:[]}}`; at most one transient catalog projection; no listened_at or MSID |
| 1 | `GET /user/{u}/listens` | `payload.listens[]`, count, user_id, latest_listen_ts and oldest_listen_ts; catalog metadata, derived recording_msid, inserted_at=0 (unknown); only dated history |
| 2 | `GET /apis/tunetrail/v1/stats` | Flat object below, no LB payload wrapper; key selects profile; legacy 401/409/404/500 statuses retained, advisory rate headers |
| 2 | `GET /apis/tunetrail/v1/listens` | Existing paginated history; key selects profile, unchanged parameters and transport |
| 3 | `GET /apis/tunetrail/v1/config`, `/profiles`, `/profiles/{u}` | Existing configuration and profile discovery |
| 3 | `GET /apis/tunetrail/v1/health` | 200 when ready, 503 otherwise; image healthcheck |
| 3 | `GET /apis/tunetrail/v1/export`, `/profiles/{u}/export` | Existing export authorization and formats |
| 3 | `GET /apis/tunetrail/v1/profiles/{u}/stats` | Existing scoped reads, parameters and privacy |
| 3 | `/apis/tunetrail/v1/profiles/{u}/relay/permissions`: PUT, DELETE; `/relay/resume`: POST | Retain human session, instance administrator authorization and same-origin protection; collector keys are insufficient |

Layer 1 rankings are computed on demand from SQLite (`source: "sqlite"`),
rather than upstream background snapshots. Metadata reflects the available
catalog, not a complete copy of submissions or the upstream enrichment cache.
Private-profile gating is a deliberate TuneTrail difference: the statistics
never answer for a protected profile without its own token, while the user
directory still lists the profile's slug, never its data. History lacks the
original insertion time and unknown metadata. See the
[scrobbler contract](/guides/scrobbler/#listenbrainz-api-contract) for submission
limits, ranking parameters and metadata details, and
[Recording MSID](/reference/recording-msid/) for the versioned derived identity
instead of a persisted random MessyBrainz UUID.

For rankings, use `range=this_week&count=1` for a current-week top item.
Ranges follow ListenBrainz UTC calendar boundaries, unlike the web extension's
legacy period parameters. History accepts `count` (25 default, 1000 maximum),
exclusive `min_ts`/`max_ts`; `count=1` without bounds reads the latest listen.
Pages are descending; timestamps alone cannot resume within the same second.
No matching history returns an empty array; handle empty playing-now and 204
rankings without assuming an item exists.

The flat `/stats?period=all_time` response is:

```json
{"listen_count":12,"track_count":4,"album_count":2,"artist_count":2,"minutes_listened":36,"days_active":3,"longest_streak":2,"avg_daily_plays":4,"tracks_per_artist":2,"albums_per_artist":1}
```

The extension preserves `period=day|week|month|year|all_time` (default all_time),
`year`, `month`, `week`, Unix-second `from`/`to` and `tz` parameters.
An unknown nonempty period keeps the legacy one-day fallback; omitted period
uses all_time. Legacy numeric parsing is also unchanged, without strict LB validation. All-time web totals retain undated legacy events, so they
can exceed the dated ListenBrainz count. `longest_streak` remains historical;
it is not a period-specific streak. The statistics response body and profile resolution
remain unchanged. `GET /apis/tunetrail/v1/listens` preserves the previous
history parameters (`period`, `year`, `month`, `week`, `from`, `to`, `tz`,
`page`, `limit`, `track_id`, `album_id`, `artist_id`) and paginated
`items` / `total_record_count` response. It retains its existing transport:
it does not gain the statistics protocol or advisory rate headers.

## Transport and refresh

Layer 1 and the `/stats` extension use JSON errors such as
`{"code":401,"error":"invalid API key"}`, permissive CORS, unauthenticated
OPTIONS, `Cache-Control: private, no-store` and `Vary: Authorization`.
The legacy session fallback also varies on Cookie.

ListenBrainz routes share a default budget of 30 requests per client IP (per
`/64` network for IPv6) per 10-second fixed window and return 429 when exhausted. Responses expose
`X-RateLimit-Limit`, `X-RateLimit-Remaining`, `X-RateLimit-Reset` (Unix seconds)
and `X-RateLimit-Reset-In` (seconds). Counters are per server process, reset on
restart, and are disabled by the existing `DISABLE_RATE_LIMIT` option.

Compatibility deviation: `/stats` keeps unlimited reads. Its same four
headers describe a separate, advisory 30-per-10-second budget; remaining reaches
zero but no 429 is introduced, and it does not consume ListenBrainz's budget.
The advisory headers remain available when enforcement is disabled.
OPTIONS does not consume either budget. Existing error statuses are retained,
including 500 on statistics failure rather than LB read failures' 503.

Refresh `/stats` every 60 seconds or more. Playing-now can refresh every
10 seconds. Account for all consumers sharing the same IP and back off on
429 using the reset headers.

## Homepage customapi

Example for `services.yaml`, using the documented
[customapi fields](https://gethomepage.dev/widgets/services/customapi/).
This configuration has not been run against a Homepage installation.

```yaml
- Music:
    - TuneTrail:
        href: https://music.example
        widget:
          type: customapi
          url: https://music.example/apis/tunetrail/v1/stats?period=week
          method: GET
          refreshInterval: 60000
          headers:
            Authorization: Token YOUR_HOMEPAGE_PROFILE_KEY
          mappings:
            - field: listen_count
              label: Weekly listens
              format: number
            - field: minutes_listened
              label: Weekly minutes
              format: number
```

To show the dated total, use
`https://music.example/apis/listenbrainz/1/user/casa/listen-count` and map
`payload.count` instead. Keep the header for a private profile.

## Glance custom-api (syntax not tested)

This is an illustrative configuration; Glance syntax is not tested.
Verify it against your installed version before relying on it. The example
uses a 1-minute cache and a separate labeled profile key.

```yaml
- type: custom-api
  title: TuneTrail
  cache: 1m
  url: https://music.example/apis/tunetrail/v1/stats?period=week
  headers:
    Authorization: Token YOUR_GLANCE_PROFILE_KEY
  template: |
    <div>{{ .JSON.Int "listen_count" }} weekly listens</div>
    <div>{{ .JSON.Int "minutes_listened" }} weekly minutes</div>
```

A playing-now widget can request
`/apis/listenbrainz/1/user/casa/playing-now` every 10 seconds. Check
`payload.count` before reading `payload.listens.0.track_metadata.track_name`.

## Change policy

Layer 1 follows the upstream ListenBrainz contract, with intentional differences
listed here. Layer 2 accepts only additive fields: clients must ignore
unknown fields; existing fields and their meaning remain compatible.
Layer 3 has no stability guarantee.

Removals are announced only through CHANGELOG, across two versions:
a `Deprecated` notice in one version, then `Removed` in a later version.
There is no extra dashboard action or acknowledgement flow.

Exception (decisions 028/029, option A): one release moves the two key-based reads
and all remaining web routes to `/apis/tunetrail/v1` and removes the old addresses with a Breaking notice,
without a prior Deprecated release. `GET` and `OPTIONS /apis/web/v1/stats` and
slugless `GET /apis/web/v1/listens` return 404 without redirects. Stop
multi-scrobbler before updating, then switch to its `listenbrainz` client.
Homepage, Glance and scripts must use the new URLs. Scrobblet needs no change.
The browser pages `/listens` and `/{profile}/listens` are unchanged.

## Legacy route equivalents

The legacy reads with ListenBrainz equivalents below now return 404 without redirects (ISSUE-333), and the removals below also apply under `/apis/tunetrail/v1` (ISSUE-351).
A ListenBrainz equivalent changes the parameters and response shape; update
clients accordingly. ListenBrainz paths below
are relative to `/apis/listenbrainz/1`.

| Old route under `/apis/web/v1` | ListenBrainz equivalent or TuneTrail status |
| --- | --- |
| `/stats`, `/listens` (without profile slug) | Already moved to `/apis/tunetrail/v1/stats` and `/apis/tunetrail/v1/listens` in ISSUE-342 |
| `/profiles/{u}/stats` | Retained at `/apis/tunetrail/v1/profiles/{u}/stats`; dated total: `/user/{u}/listen-count`; minutes and other local metrics: key-based `/apis/tunetrail/v1/stats` |
| `/profiles/{u}/listens` | `/user/{u}/listens` (timestamp pagination, different shape) |
| `/profiles/{u}/now-playing`, `/now-playing` | `/user/{u}/playing-now` |
| `/profiles/{u}/top/artists`, `/top/artists` | `/stats/user/{u}/artists` |
| `/profiles/{u}/top/tracks`, `/top/tracks` | `/stats/user/{u}/recordings` |
| `/profiles/{u}/top/albums`, `/top/albums` | `/stats/user/{u}/releases` |
| `/profiles/{u}/listen-activity`, `/listen-activity` | `/stats/user/{u}/listening-activity` (UTC calendar counts, no minutes) |
| `/profiles/{u}/first-activity` | Removed; `payload.oldest_listen_ts` in `/user/{u}/listens` provides a dated Unix timestamp (0 for empty history), not the legacy shape |
| `/profiles`, `/profiles/{u}` | Retained at the same relative path under `/apis/tunetrail/v1` |
| `/profiles/{u}/summary`, `/profiles/{u}/search` | Removed; use browser pages `/{u}/rewind` and `/{u}/search` |
| `/profiles/{u}/{artist,album,track}/{id}/interest` | Removed; use graphs on browser entity pages |
| `/profiles/{u}/{artist,album,track}/{id}`, child artists/aliases reads | Removed; use browser entity pages and their administration edit forms |

Scoped and slugless summary, search, first-activity and catalog reads (including
interest, aliases and album/track artists) return 404 without redirects.
For local numeric IDs, the retained key-based `/apis/tunetrail/v1/listens`
response includes catalog metadata. ListenBrainz rankings identify music through
names and MBIDs; they do not expose local catalog IDs.

GET/PUT/DELETE `/apis/tunetrail/v1/profiles/{u}/relay` and POST `/relay/test`
also return 404. Use **My account → Relay** or the selected profile's relay tab
in `/admin` to view, save, remove or test the destination. These forms require a
human session, current CSRF and submission tokens, and same-origin requests.
They use POST `/admin/profile/{id}/relay/{save,remove,test}`.
The three retained JSON operations are PUT/DELETE `/relay/permissions` and
POST `/relay/resume`, under `/apis/tunetrail/v1/profiles/{u}`. They require an
instance administrator's session. Save clears intervention pauses and enables
the relay; resume also clears temporary waits after checking the saved destination
and does not enable a relay the owner turned off.

This removal is an explicitly accepted exception to the two-version deprecation
policy above (ISSUE-351), announced with a Breaking changelog entry.
`/config`, profile discovery, both exports, `/health`, scoped `/stats`, key-based
`/stats` and `/listens`, and all `/apis/listenbrainz` routes keep their contracts.
Browser pages remain available independently of these JSON adapters.
ListenBrainz excludes undated legacy listens. Use `/apis/tunetrail/v1/stats` for
local totals and minutes; the browser rewind, search and entity graphs have no
complete JSON replacement in the implemented ListenBrainz subset.

### Activity and album snapshot limitations

Both new reads calculate snapshots on demand using SELECTs against SQLite.
They exclude undated legacy events; the upstream `all_time` snapshot window
starts on 1 January 2002. Releases with no album name are omitted;
local occurrence credits stand in for upstream's enriched album artist credits.
Unavailable cover-art and enriched artist fields are null, and unknown MBIDs
are never fabricated.

All nine ranking ranges are accepted: `all_time`, `week`, `this_week`,
`month`, `this_month`, `quarter`, `half_yearly`, `year`, `this_year`.
Releases use count (25 default, 1000 maximum) and non-negative offset.

Activity follows upstream's distinct comparison windows: week/month/year and
quarter/half_yearly compare the two previous periods; "this" ranges start in
the previous period and end at today's UTC midnight. Week/month/quarter buckets
are days, year/half_yearly buckets are months, and all_time buckets are years
with dated listens. Labels use English calendar names. Bucket to_ts is inclusive;
the snapshot to_ts is exclusive except for the all_time calculation timestamp.
Like upstream, activity ignores count and offset and has no count or total field.

The local calculation clock replaces Spark's latest ingested listen timestamp.
Thus bounds and last_updated can differ from upstream's delayed persisted
snapshots. Empty local data produces 204 rather than claiming a remote job
has run. A page beyond an existing release ranking returns 200 with an empty
array and its unchanged total.

`daily-activity` derives its weekday/hour grid from dated UTC events without
schema changes. `genre-activity` answers only from the profile's enriched
catalog metadata (`descriptive_metadata`, kind `genre`, with the same
preference rules as the web genre chart: manual values first, then
occurrence, release and artist scope, values lowercased): coverage is
limited to enriched items, the vocabulary mixes MusicBrainz tags, Navidrome
genres and manual corrections, and it deliberately does not match
ListenBrainz's external genre dataset — treat its rows as local labels, not
canonical genres.

Recording feedback and favorites are also supported; see the [feedback contract](/reference/recording-feedback/).
