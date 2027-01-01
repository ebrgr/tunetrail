---
title: Setting up the scrobbler
description: Configure per-profile player API keys and optional ListenBrainz forwarding.
---

## Create a profile and get its key

Sign in at `/login`. Use the credentials configured at installation, and change
the initial password if you used the defaults.

For your own profile, open **My account → API keys**. An administrator creates
profiles for other people under **Administration → Accounts and profiles**, with
a display name, URL name and optional photo or icon. Each new profile receives
an initial API key. In **API keys** you can copy, label, create and revoke the
keys of that profile. A phone and music server can use different keys belonging
to the same person. Revoking a key preserves existing history.

Configure the player with the base URL `{your_tunetrail_address}/apis/listenbrainz/1`
and that person's TuneTrail API key as its ListenBrainz token. The submission endpoint
is `/apis/listenbrainz/1/submit-listens`; requests use
`Authorization: Token YOUR_KEY`. The key determines the destination profile.
Each request is limited to 1,000 listens and 10,240,000 bytes. Split larger
batches into smaller requests; an oversized body receives HTTP 400.

Listeners browse public profiles without signing in. The root `/` shows profile
selection; `/<slug>` opens a particular profile. See [Listening profiles](/guides/profiles)
for administration and upgrade details.

## Forward a profile to another server

Open **My account → Relay** (an administrator opens the profile in the administration):

1. Enter the destination base URL, such as `https://api.listenbrainz.org/1` or
   `https://another-server.example/apis/listenbrainz/1`. Do not append `/submit-listens`.
2. Enter that person's token from the destination server. This is a separate
   credential from the key supplied to the player; the tab shows it to the profile
   owner and to administrators.
3. Use **Test** to check the address and the token. The test does not save or submit a listen.
4. Choose **Save** to store both values and turn the relay on.

The tab shows whether the relay is on, off or not configured. Each profile forwards only
its own incoming player submissions. Different people can use the same server
with different external tokens; reusing one external token sends their listens
to the same external account. Do not configure a loop between TuneTrail instances.

To stop forwarding, choose **Turn off**, which keeps the configuration, or
**Delete**, which removes the saved URL and token. Both preserve local history and
discard deliveries still in the queue. Save to turn the relay on again.
Forwarding is asynchronous. Eligible listens use a persistent delivery queue;
playing-now notices are sent once on a best-effort basis. Historical imports,
edits and deletions are not synchronized to the destination.

Relays are configured only in the administration, one destination per profile. The
two network policies for all destinations are in the `[relay]` section of `conf.toml`;
see the [configuration reference](/reference/configuration). The former
`ENABLE_LBZ_RELAY`, `LBZ_RELAY_URL` and `LBZ_RELAY_TOKEN` variables, with either
prefix, were removed: the server ignores them and warns at startup. Relays already
saved keep working. After upgrading from a Koito that used them, save the address and
token on the profile before reconnecting players, because listens received before that are
not forwarded.

## Fill in missing MusicBrainz IDs

TuneTrail can look up missing recording and artist IDs for new player submissions.
After the player, catalog and configured Subsonic library, it searches MusicBrainz
for an unambiguous recording matching the artist, album and available duration.
This search works without a forwarding account and can be disabled with
`TUNETRAIL_DISABLE_MUSICBRAINZ`. It sends only artist, track and album names to
MusicBrainz; duration is checked locally. If an ID is still missing, approved
forwarding to `https://api.listenbrainz.org/1` enables a ListenBrainz lookup.

The ListenBrainz lookup uses the profile's forwarding token and sends the artist credit,
track title, and album title when available. A missing recording ID requires
the album title as matching evidence. For tracks with multiple artists,
TuneTrail matches each missing ID to a named credit.

Lookup happens after TuneTrail accepts the listen. TuneTrail leaves unresolved
IDs blank and retains matched IDs as ListenBrainz declarations with their
observation time in v2 exports. Stop forwarding for the profile to disable
this lookup. Custom forwarding servers do not enable this feature.

## NaviBeat statistics

Your existing player key can also read its own profile's statistics, including when the profile is private. New keys work the same way; there is no separate
read permission or token format. Keep every key safe like a password. Revoke a
lost device's key in **API keys**; that immediately stops both reading and sending.
Other profiles' private statistics remain inaccessible to that key.

To try it on your device:

1. Copy your existing profile key, or create another in **My account → API keys**
   (an administrator can select the profile under Administration).
2. In NaviBeat, open **Settings → Scrobbling & stats → Use my own server**.
   For the address, try `https://your-tunetrail.example/apis/listenbrainz`
   (include a deployment subpath before `/apis` if needed). Use your full key as
   the token, and the profile's URL name (slug) as the username, for example
   `maria` from `/maria`. A server display name can be `TuneTrail`.
3. Connect and enable **Your ListenBrainz shelf**. Check the listen count,
   top artists and top tracks against the same profile in TuneTrail. Try a private
   profile too; its own key should still work.
4. If it fails, inspect the server's debug log for `ListenBrainz request` and the
   requested `path`. This log excludes headers and query strings. Never share the
   token. Tell the maintainer the NaviBeat version and paths requested.

The address above assumes NaviBeat appends `/1`: its closed-source client does
not publish the exact URL contract. If logs show a duplicated or missing `/1`,
try the base ending in `/apis/listenbrainz/1` or adjust the entered base to obtain
`/apis/listenbrainz/1/validate-token`. Device compatibility remains unconfirmed;
no new key format is introduced. See the [NaviBeat own-server guide](https://navibeat.app/wiki/use-my-own-server).

NaviBeat's shelf is expected to read `GET /1/user/{slug}/listen-count` and
`GET /1/stats/user/{slug}/artists` and `/recordings`.
The mapping of NaviBeat's shelf to these three statistics routes is an assumption
based on its documentation, pending the device check. Recommendations are not
implemented.

Statistics accept `range` (`all_time` by default), `count` (25 by default) and
`offset` (0 by default). A count above 1000 is reduced to 1000; a count of zero
returns an empty array with the total. Offsets have no 10000-item ceiling.
Invalid negative or non-integer values return 400. Repeated parameters use the
first value, following ListenBrainz.

`week`, `month`, `year`, `quarter` and `half_yearly` select the previous complete
calendar period in UTC; `this_week`, `this_month` and `this_year` select the
current period. Snapshot `to_ts` is the exclusive period boundary. All-time
starts at 2002-01-01 UTC and ends at calculation time. Undated legacy events
remain in the web history and web totals, but are excluded from these rankings
and the ListenBrainz listen count.

## ListenBrainz API contract

The implemented subset is based on the [official server at
`f332f815`](https://github.com/metabrainz/listenbrainz-server/tree/f332f815fba7779aa5e433ab33ca695ba1e06651).
Use `/apis/listenbrainz/1` as the prefix. This is a subset of the ListenBrainz API.

| Method and path | Success | Authentication |
| --- | --- | --- |
| `POST /submit-listens` | `200 {"status":"ok"}`; optional derived MSID for playing_now | Profile key |
| `GET /validate-token` | `200 {"code":200,"message":"Token valid.","valid":true,"user_name":"casa"}` | Key in header, or legacy `?token=` |
| `GET /user/{slug}/playing-now` | `200` with `payload.count`, `user_id`, `playing_now` and `listens` | Public anonymously; private with its own key |
| `GET /user/{slug}/listens` | `200` with `payload.count`, `latest_listen_ts`, `oldest_listen_ts`, `user_id` and `listens` | Public anonymously; private with its own key |
| `GET /user/{slug}/listen-count` | `200 {"payload":{"count":123}}` | Public anonymously; private with its own key |
| `GET /stats/user/{slug}/artists` | `200` with `payload.artists`, pagination and snapshot fields | Same as listen-count |
| `GET /stats/user/{slug}/recordings` | `200` with `payload.recordings`, pagination and snapshot fields | Same as listen-count |
| `GET /stats/user/{slug}/releases` | `200` with `payload.releases`, pagination and snapshot fields | Same as listen-count |
| `GET /stats/user/{slug}/listening-activity` | `200` with `payload.listening_activity` | Same as listen-count |
| `POST /delete-listen` | `200 {"status":"ok"}`; see [Pano Scrobbler](/guides/pano-scrobbler/) | Profile key |
| `POST /playing-now/delete` | `200 {"status":"ok"}`; see [Clear the current track](/reference/now-playing/#clear-the-current-track) | Profile key |

Favorites use the three `feedback` routes described in
[Recording feedback](/reference/recording-feedback/).

Playing-now reads return at most one listen, with `track_metadata`, `user_name`
and `playing_now: true`; they omit `listened_at` and MSIDs, like the upstream
now-playing serializer. The payload always has `playing_now: true`, including
when `count: 0` and `listens: []`. The temporary cache expires playback without
adding history. `track_metadata` repeats what the player submitted, and
TuneTrail completes only the missing fields from its catalog.
Dashboards can poll every 10 seconds within the shared request budget.
Private profiles use their own key in `Authorization: Token YOUR_KEY`.

History reads accept `count` (default 25, capped at 1000; zero returns an empty
page), `min_ts` and `max_ts` as Unix seconds. Both timestamp bounds are exclusive;
when combined, `max_ts` must exceed `min_ts`. Without `min_ts`, pages select the
newest matching listens. With `min_ts`, they select the nearest newer listens.
Every page is returned in descending timestamp order, with stable local track
and event IDs breaking ties. Timestamp-only cursors cannot resume inside a tied
second: request enough items to include that second before advancing the cursor.
`latest_listen_ts` and `oldest_listen_ts` cover the entire dated profile history,
independently of the page; both are zero when that history is empty.

Each item has `listened_at`, `inserted_at`, `user_name`, `recording_msid` and
`track_metadata`. Metadata projects the current catalog: artist and track names,
release name and available recording/artist/release/track MBIDs (also in
`mbid_mapping`), duration in
milliseconds, track and disc numbers. Unknown optional fields are omitted.
Duration comes from the accepted listen's reported `duration` or `duration_ms`
when available, including listens without an album; otherwise it falls back to
the known catalog duration. Duplicate deliveries do not replace that value.
The TuneTrail extension `/apis/tunetrail/v1/listens` also includes `track.duration` in
whole seconds when known, omitting it when unknown.
TuneTrail does not retain the full original submission metadata or the history
insertion timestamp (`inserted_at` is zero, the upstream unknown value). It does
not reconstruct unknown metadata, original credits or numeric formatting such as
track number `01`.
The upstream MusicBrainz mapping cache and its enriched credits/artwork are unavailable. Legacy
undated events remain in web history but are excluded from this dated API.
The [derived recording MSID](/reference/recording-msid/) uses the same
normalization as submissions, applied to the returned metadata without storing
an ID. It matches a playing-now submission with those same metadata values;
subsequent catalog edits or lost original metadata can change that identity.

Examples use fictional names and keys. A submission looks like:

```json
{"listen_type":"single","payload":[{"listened_at":1700000000,"track_metadata":{"artist_name":"Fictional artist","track_name":"Fictional song","release_name":"Fictional album","additional_info":{"duration":180}}}]}
```

Send it with `Authorization: Token YOUR_PROFILE_KEY` and
`Content-Type: application/json`. Single and import listens require a timestamp
from 2002-10-01 onward, below the server time plus one hour. A request accepts
at most 1000 listens and 10,240,000 raw bytes, including whitespace; the raw
size must also fit 10,240 bytes multiplied by its listen count. Exceeding these
limits returns 400. All items are validated before admitting the batch.
Unknown metadata still follows TuneTrail's existing ingestion allowlist;
acknowledgement means durable admission, followed by asynchronous resolution.

For example, `GET /stats/user/casa/artists?count=1` returns this shape:

```json
{"payload":{"artists":[{"artist_name":"Fictional artist","artist_mbid":null,"listen_count":12}],"count":1,"total_artist_count":3,"offset":0,"range":"all_time","from_ts":1009843200,"to_ts":1700003600,"last_updated":1700003600,"source":"sqlite","user_id":"casa"}}
```

Recordings include `artist_name`, `artist_mbids`, `track_name`,
`recording_mbid`, `release_name`, `release_mbid` and `listen_count`. Unavailable
optional identifiers and cover-art fields are null, and artist IDs are an array.
The total field is `total_recording_count` instead of `total_artist_count`.
Rankings group by names and available identities rather than occurrence IDs.
TuneTrail calculates a consistent SQLite snapshot on demand and reports
`source: "sqlite"`, never `clickhouse`. `last_updated` is the completed
calculation time. No dated data for the selected range returns 204 with an empty body; an offset beyond an existing ranking returns 200 with an empty array and its total. TuneTrail does not maintain the upstream's delayed,
persisted statistics jobs or remote MusicBrainz artist/cover-art caches.

### Authentication, errors and transport

Public profile reads ignore Authorization, including another profile's key or
an invalid key, as the upstream public API does. Private profiles still require
a valid key belonging to the requested profile; another key, no key or a browser
session alone returns 404, matching an unknown profile. This privacy rule is
a deliberate TuneTrail deviation (decision-026). The key never grants access to
another private profile.

Token validation returns 200 with `valid: false` for an unknown or revoked
key. A missing/empty token returns 400. A header starting with `Token `,
case-insensitively, takes precedence; otherwise `?token=` supplies the legacy
fallback. TuneTrail's request loggers omit query strings and Authorization.
Prefer the header: an external reverse proxy or browser history can still retain
a query token. Accepting `?token=` is an approved change under decision-026,
matching the official contract rather than adding a new authentication scope.

Errors use JSON with `code` and `error`, for example:

```json
{"code":404,"error":"Cannot find user: casa"}
```

Invalid submissions and parameters return 400; absent/invalid submission keys
return 401; denied/missing read targets return 404; temporary history/statistics
storage failures and playing-now lookup failures return 503. Unexpected server failures return 500. HTTP 204
has no JSON envelope.

ListenBrainz routes use `Cache-Control: private, no-store`; profile reads also vary
by Authorization. This protects private and token-bearing responses. CORS allows
`*`, Authorization and Content-Type, with a 21600-second preflight lifetime.
`OPTIONS` succeeds without a token or rate-limit charge.

The default request budget is 30 per IP (per `/64` network for IPv6) per fixed
10-second window, shared by the ListenBrainz routes. Behind a reverse proxy, set
[`TUNETRAIL_TRUSTED_PROXIES`](/reference/configuration/#tunetrail_trusted_proxies);
otherwise everyone behind it shares one budget. Responses include `X-RateLimit-Limit`, `Remaining`, `Reset`
(Unix seconds) and `Reset-In` (seconds), with CORS exposure headers. Exceeding
the budget returns 429 in the same JSON error envelope. Follow `Reset-In`
before retrying. As with the official server's defaults, ordinary keys do not
change the IP budget. TuneTrail has no upstream token whitelist or Redis counter
service: counters are local to the server process and reset on restart. Separate
processes do not share a budget. `TUNETRAIL_DISABLE_RATE_LIMIT=true` disables
both this limit and the sign-in limits.

### Derived recording MSIDs

For `playing_now`, any nonempty `return_msid` value returns
`{"status":"ok","recording_msid":"…"}`. This matches the upstream's query
presence behavior, including `return_msid=false`. Without the parameter, the
response is only `{"status":"ok"}`. Historical submissions do not return an MSID.

The user-approved TuneTrail deviation is a calculated UUID v5, rather than
an upstream-assigned random UUID stored in a submissions table. It requires no
schema change and writes neither history nor ingestion receipts for playing_now.
It is stable across requests, processes, restarts and backups/restores.

Version 1 uses namespace `99cd567d-43e0-59da-81df-dfc0f6da557e` and a JSON array
of `[track_name, artist_name, release_name, track_number, duration]`, encoded in
UTF-8 without extra whitespace. Names and track number are trimmed and
lowercased. Optional absent/null values are distinct from explicitly empty
strings. Duration is whole seconds (`duration_ms` is divided by 1000); track
number retains its textual form, so `01` differs from `1`. Changing normalization
requires a new namespace. These IDs belong to TuneTrail; they do not identify
the same submission in the public ListenBrainz/MessyBrainz registry.

Two existing client extensions remain: explicit playback-start timestamps in
playing_now (ISSUE-189), and empty artist-MBID slots preserving Navidrome's
positional credits.

### Client compatibility

Pano sends its key on listen-count and chart requests, so its own private profile
continues to work. Requests for other public profiles also work with that key;
other private profiles remain hidden. Server-side request replay does not establish
compatibility on an actual phone.

multi-scrobbler uses the `listenbrainz` client with URL
`…/apis/listenbrainz/` and `username` equal to the key owner's profile slug.
Stop it before updating TuneTrail, then replace the old `koito` configuration
as described in the [collectors guide](/guides/collectors). The old
`GET /apis/web/v1/stats` and slugless `GET /apis/web/v1/listens` return 404
without redirects. Dashboard reads moved to `/apis/tunetrail/v1/stats` and
`/apis/tunetrail/v1/listens`. Browser history pages and Koito file imports remain
available. Navidrome and the
Jellyfin ListenBrainz plugin submit plays and validate keys; the inspected
versions do not request the count or ranking routes. None of these clients
requires making a private profile public.
