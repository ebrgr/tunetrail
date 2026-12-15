---
title: Listening history ingestion
description: How TuneTrail admits, resolves, reviews, and relays listens.
---

TuneTrail uses occurrence ingestion for ListenBrainz submissions and history
imports. Manual additions use the selected occurrence and report when a listen
already exists for the same profile, occurrence, and second.

For historical submissions, HTTP 200 means TuneTrail has saved the submission
for processing. The listen may take time to appear in the history. For a 503
response, respect `Retry-After` before resending. The import summary shows
**Pending** for submissions waiting on processing and **Duplicates** for
completed submissions the importer recognized. Duplicate review is on by
default. With review off, an indistinguishable repeat of the same track or
occurrence in the same second links to the existing listen. The occurrence
resolver keeps possible matches up to two seconds apart as separate listens.
In either mode it preserves distinct trusted event IDs from the same source
and identical rows at different positions in the same file.

For a non-file submission with the same trusted event ID and payload, the
original receipt keeps ownership of the key. When review is on and the
original already links to a listen, the first replay opens one review
receipt. Further replays reuse it.

## Review possible duplicates

In **Health → Pending reviews**, the profile owner or root can turn duplicate review on or off and open **View evidence** on a receipt.
Choose an existing listen and select **Accept as duplicate** to link the
receipt to it. **Keep as a separate listen** adds a listen at the submitted
time and queues relay delivery when eligible. Pending receipts do not count
toward listening statistics. Each decision records the signed-in account's ID
in the revision history.

At the top of **Health**, the counter shows the number of pending receipts for
the selected profile. **Accept all as duplicates** processes only receipts with
one recorded candidate that still exists. **Keep all as separate listens**
processes only receipts with a resolved occurrence and a valid submitted time.
Each action processes up to 25 eligible receipts in a single transaction. If
the batch changes while the page is open, refresh before submitting again.

Turning review off changes how new decisions are made. Receipts already in
the queue remain available. A submission conflict without a resolved track or
an existing candidate remains visible without decision buttons.

## Playback time

ListenBrainz submissions and imports can report playback time in
`track_metadata.additional_info`. TuneTrail uses `duration_played` (seconds)
if valid and otherwise converts `duration_played_ms` (milliseconds) to
seconds. The ListenBrainz fields accept JSON numbers and numeric strings.
TuneTrail ignores invalid values and still accepts the listen. Spotify imports
read `ms_played` for completed tracks. TuneTrail rounds down to whole seconds
and caps the stored value at the catalog track length when known.

A playback time of zero, or less than one second, is treated as unknown: some
clients send zero when they do not know the time, so the listen counts the whole
track in listening statistics and Rewind. The same applies when neither field
provides a valid measurement, a value is negative or not a number, or an older
export carries a zero: the stored value is `NULL` and the totals use the catalog
track length. If `duration_played` is zero and `duration_played_ms` has a valid
value, the milliseconds are used.

TuneTrail exports preserve the stored value for reimport. ListenBrainz relay
forwards the reported time in whole seconds so the destination can apply its
own catalog limit.

## Upgrade from Koito

Set aside a maintenance window. Pause submitting clients, finish import jobs,
and stop Koito before creating a backup on the same host. The upgrade goes from
Koito schema 2 directly to the current schema; see
[Multiuser operations](/guides/multiuser-operations) for the full procedure.

```sh
umask 077
sqlite3 /path/to/koito.db ".backup /private/path/tunetrail-before-upgrade.db"
sqlite3 -readonly /private/path/tunetrail-before-upgrade.db "PRAGMA quick_check;"
```

Expect `ok`. Start the new binary and confirm that existing history and totals
are visible. Submit one test listen and confirm it reaches the history. Resume
writers once the checks pass.

To roll back, stop TuneTrail, keep the upgraded database and its sidecars
together in a separate directory, and start the previous Koito release on the
untouched `koito.db` or on the verified backup restored in a clean directory.
Listens received after the upgrade stay in the upgraded database.

## Occurrence-based ingestion

The occurrence resolver preserves the album and track position supplied by the
source when there is enough evidence to identify the occurrence. It supports
ListenBrainz submissions and ZIP archives, Last.fm, Spotify, Maloja, and
TuneTrail/Koito imports.

With occurrence writing, a listen with an artist and track title can be accepted
without an album. It counts toward the recording and the profile total and
appears under **Unknown release** when tracks are grouped by release. Occurrence
writing leaves the release empty even when the recording has a known album.
Linked artist credits also count in that profile's artist rankings, statistics,
activity, discovery dates, and artist history, once per artist for each listen.
Track pages and history show all received credits; an unlinked name is displayed
without an artist link and does not count as a catalog artist. Reading these
credits does not create artists or link unresolved names.
When accepting a listen without an album, an unknown artist name creates
an artist and subsequent listens reuse it. Exact names shared by multiple artists
remain unlinked. Merging those artists links exact unresolved credits in the same
transaction when the remaining artist is unique for every listening profile;
owner-import aliases remain scoped to their profile. Other unresolved credits can
be linked by a catalog manager from the track's **Edit** page: search for the
artist, then enter its ID beside the received credit and select **Link**. The form
also works without JavaScript. TuneTrail archive restoration follows the same
name rules for credits exported without an artist ID.
A matching title or exact alias and the same ordered artist credits reuse an
existing release-less occurrence. An explicit recording MusicBrainz ID
identifies the recording, and multiple matching occurrences stay pending.
When that recording has no occurrence with the same title and credits, an exact
title and credit match elsewhere still wins, so a corrected track keeps
receiving listens from a player that repeats an old ID; a corrected track whose
listens declared that ID also wins when the ID is no longer in the catalog. An
ID unknown to the catalog otherwise creates its own recording, so a new version
with the same title stays apart.
A recording ID sent with a listen stays *declared* until a release confirms it.
When a release confirms the ID, tracks whose own listens declared the same ID
but present a different title or credits move together to a new recording
without ID (tracks joined by a merge stay); their
listens stay, receipts are revised with `recording_reconciled`, and the
metadata sources are asked again.
The Inbox reports the missing album as incomplete metadata. Accepted listens
are eligible for relay, and v2 history archives preserve the empty release.
An artist and track title are required.

Identity conflicts remain pending. With duplicate review enabled, a possible
duplicate can also wait for a decision. Pending items are excluded from totals.

## Ingestion health

**Health** shows what ingestion has done for one profile. Open it from the
**+** menu: root finds it under **Administration**, above **Server
configuration**, and profile owners find it with their account links. The page
is also at `/admin/health?profile=<id>`. Only the profile's owner and root can
open it, always signed in, even when the profile is public.

- **Pending reviews** shows submissions awaiting a duplicate decision and
  lets you turn review on or off for the active profile.
- **History quality** counts what the history can tell about itself, each
  number explained on the page: listens without a measured play time (the
  track length is the estimate), listens with no duration at all, receipts
  that arrived without a source time or claim a time more than one day in
  the future, repeated submissions that were not counted again, sources
  that send on their own and have been quiet for seven days or more, and the longest stretch without listens.
  These are plain facts, not alarms: one quiet day is not a fault, and long
  breaks are usually just time away from music.
- **Sources and last submission** lists the latest submission for each
  integration, source format and declared client, with the received time, time
  precision, and current relay delivery state. Use the next page to see older
  sources when the list spans multiple pages.
- **Relay queue and failures** shows the number of queued deliveries, the pause
  reason when the destination is paused, and the most recent open or failed
  deliveries with their attempt count and reason code.
- **Recent deduplication decisions** lists the latest 25 decisions with the
  mode, decision, reason code, rule version, time precision, and the recorded
  evidence: candidate count, time difference, matching recording ID, trusted
  external ID, and whether the album title differs from MusicBrainz.

The management page of a listen adds **Why is this listen here?** with its
source, received time, time precision, rule, reason code, and delivery state.
Listens saved before receipts existed show only their recorded origin, and the
missing fields read **Not recorded**. Times are shown in UTC.

The pages never show API keys, relay URLs or tokens, raw request bodies, or the
stored evidence documents. Deliveries and decisions of one profile never appear
on another profile's page.

## Durable ListenBrainz relay

The submission acknowledgement means the local receipts are committed. Only
eligible ListenBrainz API listens received while the relay is on
can create delivery intents. Pending, invalid and duplicate decisions, file
imports, integrated sources, and playing-now updates do not create relay work.
Playing-now notices are forwarded separately, once and without waiting for a
response, only while the relay is on and its destination is available under the same network
policy.

The worker sends up to 100 events at a time. A destination that is unavailable
or rate-limited pauses independently. Shutdown preserves queued work for the
next run. Delivery is at least once, so a remote service can receive the same
event twice. This can happen after a crash following remote acceptance, a
failed local commit of the 2xx result, or cancellation while the remote
outcome is unknown. TuneTrail still tries to record a 2xx observed before
cancellation.

| Destination | Duplicate handling for an exact re-delivery |
| --- | --- |
| ListenBrainz | Unique combination of user, track, and `listened_at`. |
| Koito | Primary key on `track_id` and `listened_at`. |
| TuneTrail | A possible duplicate can be held for review. |
| Maloja and multi-scrobbler | To be confirmed in the relay trial. |

These keys describe receiver behavior. TuneTrail cannot guarantee that an
individual destination will suppress a re-delivery.
Changing the URL stops eligibility for the former destination. A response to
an old URL that arrives after the change leaves the item failed as
`destination_changed`, even if the old server accepted it. Explicit retry
can send it to the new destination.

On the **Relay** tab of the profile, type the server URL and the token. The
owner and administrators see the token on that tab, which is never cached.
**Test** checks the address and the token without saving. **Save** stores both
and turns the relay on; there is no approval step. **Turn off** keeps the
configuration and stops sending. **Delete** removes it, and no listen is sent.
The tab shows whether the relay is on, off or not configured.

Turning off or deleting discards the queue: waiting deliveries end as
`destination_changed`. Listens received while the relay is off are not queued,
and turning it on again sends only listens received from then on. A request
already sent to the destination is not undone.

Public HTTPS addresses are always allowed. HTTP and private, loopback and
link-local addresses need the two global options below. Cloud metadata and
other forbidden ranges stay blocked.

**Relay environment variables:** `ENABLE_LBZ_RELAY`, `LBZ_RELAY_URL` and
`LBZ_RELAY_TOKEN` are no longer read, with either prefix. The server warns at
startup if one is set. Save the destination on the profile's **Relay** tab.

Larger databases need more free disk space and may take longer to upgrade.
Budget for the live database, WAL, and physical backup to coexist, and plan a
maintenance window before serving requests.

**Server configuration → Network and relay** offers two instance-wide permissions.
Each defaults to false and requires restart. The saved and running values and
their origins are displayed in the panel. The file equivalent is:

```toml
[relay]
allow_http = false
allow_private_network = false
```

Both flags apply to **every profile, including non-root owners**. With
`allow_private_network` enabled, any profile owner can reach LAN services
via GET `{base}/validate-token` and POST `{base}/submit-listens`, including
loopback and link-local addresses. Permanently forbidden ranges remain blocked.

The dialer checks permissions in this order:

1. Forbidden endpoints and ranges always stay blocked, including cloud metadata
   and the blocked IPv6 translation ranges.
2. A global permission applies to its corresponding restriction.
3. An exception saved by an earlier version still allows HTTP or a reserved CIDR for its host and port.
4. Without permission, cleartext and reserved networks stay blocked.

The settings pages no longer edit exceptions. Relays saved before this version keep
working, and a relay that was waiting for approval is on after the upgrade, under
the same network rules. The root API still changes saved exceptions and resumes a
paused relay with PUT/DELETE `/apis/tunetrail/v1/profiles/{slug}/relay/permissions`
and POST `/apis/tunetrail/v1/profiles/{slug}/relay/resume`; it never turns on a relay
that was turned off.

Relay warnings include the configured scheme, host and port, a stable reason,
and the range category when applicable. They omit DNS answers, paths, queries
and credentials. The relay tab shows administrators the last pause reason and an
instruction. Non-root users receive only the policy or network
class.

Use the account/admin relay tab to view, save, remove and test a destination.
GET/PUT/DELETE `/apis/tunetrail/v1/profiles/{slug}/relay` and POST `/relay/test`
return 404. The tab displays the saved token to the owner and administrators.
Leave it blank to keep the same credential for the displayed URL, or supply a
new token when changing the URL.

Every physical SQLite backup or full database copy is as sensitive as the
live database. It preserves password hashes, API keys, and any configured
relay token in plaintext, where present in the source schema. TuneTrail creates
automatic backups alongside the database with owner-only permissions
(`0600`), including `koito.db.pre-tunetrail-*.bak`. Preserve those permissions on copies. Keep
backups out of shared locations, do not send them to third parties, and protect
or delete them using the same procedures as the live database. History exports and relay diagnostics omit the token.

Deleting history removes the relay work for those events, including the record
that a listen was sent.

Shutdown stops new delivery claims and gives in-flight HTTP a bounded grace
period. The supplied Compose deployment allows 30 seconds for shutdown.
Outside Compose, Docker's default 10-second stop can interrupt shutdown if the
host is slow. Configure a longer stop timeout when deploying that way.

### Relay configuration recovery

The relay editor saves a canonical URL. Scheme and host are lowercase, the
default port is omitted, and the endpoint path is preserved. The admin GET
returns the saved form. Use TuneTrail's relay editor to repair the saved URL or
revoke the relay. If the application cannot be recovered, restore a verified
backup into a clean data directory; local changes made after the backup are
rolled back with it.

## Permanent failures

The active resolver makes up to five automatic attempts for transient failures,
with waits of 1, 2, 4, and 8 minutes. After the fifth failure it parks the
receipt and keeps the original submission and its idempotency key. Each
resolution attempt has a 100-second deadline within its 120-second lease.
Occurrence proof has a 20-second deadline within the attempt. A timeout follows
the same retry schedule. On worker shutdown, the lease can be recovered without
spending a retry. An unreadable listen time or snapshot is recorded as invalid
and closes without further automatic attempts.

Open **Health** in the administration menu and look under **Permanent failures**.
The heading shows the total and the list shows the 25 most recently parked
receipts. The profile owner can view their own queue, and root can select any
profile. After correcting the cause, select **Reprocess** to queue the receipt
immediately, or **Reprocess all** to queue every parked receipt for the selected
profile. Both actions grant a fresh five-attempt budget and append an audit revision with the
account ID and time. The receipt also stores these details for its latest
reprocessing.

The displayed attempt count tracks all claims for that receipt, including
recoveries after an interrupted attempt. If a receipt still needs processing
after 25 claims, the resolver parks it with the reason `lease_exhausted`.
Reprocessing a receipt parked for `lease_exhausted` allows five more claims.
Reprocessing a receipt parked for `retry_exhausted` restores the full 25-claim
budget.

### Inbox and Outbox

Open **Ingestion health** for your profile. The **Inbox** groups stored receipts
by API key and client. Use the source and time filters to see the last 24 hours,
7 days, or 30 days. File imports have their own group. Receipts recorded before
key attribution appear under **Unknown key**. If you delete a key, existing
receipts show **Removed key** with its internal ID. The Inbox displays key
labels and internal IDs.

Expand a group to see the current outcomes for receipts in the selected window.
The window uses the time TuneTrail received the record. A replay that reuses a
receipt still counts as one receipt. Requests rejected before a receipt is
created are outside these totals. Missing metadata means the title or artist
is absent. Incomplete metadata means the title and artist are present but the
album, duration, or a MusicBrainz recording, release, or artist ID is missing.
Each category can show one example with its title, artist, receipt time, and
client. Use the review and permanent failure sections to resolve pending reviews
or reprocess parked receipts.

The **Outbox** shows relay delivery status, including queued deliveries, pauses,
and failures.

### Discard receipts without a listen

Profile owners and root can use **Discard** in **Ingestion health** to remove
parked, pending, or invalid receipts that have no listen and no active resolution
lease. For a single receipt, open it and select **Confirm discard**. To
discard all eligible receipts for the profile, open **Discard all eligible
receipts**, check the displayed total, and select **Confirm discard** once.

The server deletes the confirmed set in transactions of up to 500 receipts.
If the queue changes, the operation stops and completed transactions stay
discarded. Reload the page to review the remaining receipts before confirming
again.

Discarding permanently deletes the receipt and keeps one audit entry per
discard, including for trusted replays of the same receipt ID. Each entry
contains the receipt ID, previous state and reason codes, discard time, and
acting account ID. After a successful discard, up to 500 entries older than
90 days are removed from that profile. Deleting the profile or purging all
data also removes these entries.

Use listen deletion for receipts linked to a listen. Listens already sent to
a relay remain at the destination.

## Origins in the Health Inbox

**Health → Inbox** groups receipts by API key (or file import) and client.
The **Client / player** filter matches the exact group label, including case,
in the selected profile and 24-hour, 7-day, or 30-day window. When a player is
reported, that player is the group label; otherwise the submission client is
used. This filter does not search for the submission client behind a player.
Key and client filters apply together, including the missing-metadata count.

Each group shows the origin declared in its most recent receipt. Different
versions or submission clients may share the same group. These labels are
unverified declarations from the sender, not authenticated identities. Display
labels are limited to 120 characters and omit control and invisible formatting
characters. The Inbox projects only the selected fields; it does not display
raw snapshots, API key values, request headers, or arbitrary extension URLs.

| Source | Client / player group | Separate declarations available |
| --- | --- | --- |
| ListenBrainz API with `media_player` (for example, Pano forwarding Navidrome playback) | `media_player` | New receipts retain `media_player`, `submission_client`, and `submission_client_version` (stored as `client_version`) when supplied. |
| ListenBrainz API without `media_player` (including Pano configurations that omit it) | `submission_client`, or empty | New receipts retain `submission_client` and its version when supplied; no player is inferred. |
| ListenBrainz file import | Same selection as the API | The same declarations are retained when present in the file. |
| Last.fm import | `lastfm` | No separate player or submission-client version. |
| Maloja import | `maloja` | No separate player or submission-client version. |
| Spotify import | `spotify` | No separate player or submission-client version. |
| Koito import | The imported listen's `client`, when present | No separate player or submission-client version is inferred. |
| TuneTrail archive import | The exported listen's `client`, when present | Separate original receipt declarations are not reconstructed from the listen. |
| History carried over by the schema-v2 upgrade | No Inbox receipt | The upgrade preserves the listen's `client` but does not create receipts. This history is absent from Inbox counts. |

Older receipts only retain the mixed `client` label and, when provided, the
submission client's `client_version`. That label could mean a player or a
submission client; TuneTrail does not guess which. **Partial origin** means
the receipt retains a mixed `client` label without a separate
`submission_client`, as in older receipts. A declared submission client is
complete origin information even when no player is supplied. **Origin not
provided** means neither client nor player was recorded. A version is displayed when supplied, even if the
sender omitted both names. Historical receipts are not rewritten.

New receipt snapshots use digest version `sha256-json-v4` because the separate
origin declarations change the snapshot bytes. Keyed retries against older
receipts use the original v1, v2, or v3 projection, so adding these declarations
does not turn an identical retry into a conflicting submission. The legacy
`client` field, generated health grouping, daily counts, and database schema
remain unchanged.

## Discoveries in Rewind

Monthly and yearly Rewind show the number and percentage of artists, known
releases and recordings first heard in that profile’s history. Each category
also links to its most played discovery, even when it falls outside the overall
top five. Equal play counts are resolved by identity ID for a stable result.

These percentages use distinct items heard during the selected period, rather
than the number of plays. Unknown releases do not count as albums; artists and
recordings remain visible when album metadata is absent. A category with no
items shows “No data”; a category with no discoveries shows 0% without a leader.

A listen before January 1, 1971 UTC has no reliable date. Any such listen of an
item anywhere in this profile’s history prevents assigning its discovery to a
month or year. Dated plays still count in that period. The profile’s selected
timezone defines its calendar boundaries; the UTC cutoff also applies, and an
ongoing period ends at the captured current time. Another profile’s history has
no effect. Retroactive imports, deletions and identity merges may change these
results. This differs from “New” in rankings, which compares the previous period.

## Administration API removal

The legacy `POST /apis/web/v1/profiles/{slug}/import` and manual listen editing routes have been removed and return 404. Import and edit history through `/admin` or **My account → History**. ListenBrainz submissions, file imports at startup, export and authenticated relay routes keep their existing behavior.
