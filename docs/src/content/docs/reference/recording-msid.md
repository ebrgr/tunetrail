---
title: Recording MSID (derived)
description: How TuneTrail calculates the recording_msid returned by the ListenBrainz-compatible API.
---

The ListenBrainz API identifies a submitted recording by a `recording_msid`. The
public service assigns a random UUID and stores it. TuneTrail does not store
anything: it calculates the MSID from the track metadata, so the same
metadata always produces the same UUID, on any server and after any restart,
backup or restore.

These IDs belong to TuneTrail. They do not match the MSID that the public
ListenBrainz service assigned to the same track.

## Where it is returned

For `playing_now` submissions, any non-empty `return_msid` query value (including
`return_msid=false`, as upstream) makes `POST /apis/listenbrainz/1/submit-listens`
answer:

```json
{"status":"ok","recording_msid":"5756bfbd-26bb-5f6d-b7cf-3ee360ef3eb2"}
```

Without the parameter the answer is `{"status":"ok"}`. Historical submissions
(`single`, `import`) do not return an MSID. A `playing_now` request still writes
no history and no receipts.

`GET /apis/listenbrainz/1/user/{slug}/listens` also returns a calculated
`recording_msid` for each listen. Its inputs come from the returned catalog
metadata and use the same submission normalization. Submitting those same
metadata as `playing_now` yields the same MSID. Original metadata not retained
by TuneTrail (including absent versus empty values and track number formatting)
cannot be recovered; equality with an earlier original submission is therefore
not guaranteed. Catalog edits can change the MSID returned by history reads.
No MSID is persisted by this endpoint.

`POST /apis/listenbrainz/1/delete-listen` matches the submitted MSID against the
same calculation over the profile's listens at the submitted second, so a client
can delete exactly the listens it read from the history, in the same request
keyed to the same profile.

## Format

The result is a version 5 UUID (name-based, SHA-1), calculated with:

- Namespace (version 1): `99cd567d-43e0-59da-81df-dfc0f6da557e`
- Name: a JSON array of five values, written without whitespace:

```text
[track_name, artist_name, release_name, track_number, duration]
```

| Position | Source field | Normalization |
| --- | --- | --- |
| 1 | `track_metadata.track_name` | trimmed, lowercased |
| 2 | `track_metadata.artist_name` | trimmed, lowercased |
| 3 | `track_metadata.release_name` | trimmed, lowercased; `null` when the field is absent |
| 4 | `additional_info.tracknumber` | text as sent (`"01"` is not `"1"`), trimmed, lowercased; `null` when absent or null |
| 5 | `additional_info.duration` in seconds, otherwise `duration_ms` divided by 1000 (integer division) | whole seconds; `null` when absent or zero |

To reproduce the result elsewhere, keep these rules in mind:

- Absent is not empty. `null` and `""` are different values, so a missing
  release and an empty release give different UUIDs.
- Lowercasing is Unicode-aware, including final sigma (`ΟΣ` and `ος` match).
- JSON encoding follows the Go `encoding/json` defaults: UTF-8 text without
  escaping non-ASCII characters, `<`, `>` and `&` written as `<`, `>`
  and `&`.
- The array framing prevents collisions between neighbouring fields: `"a|b"` +
  `"c"` and `"a"` + `"b|c"` produce different UUIDs.
- Only these five values are used. MBIDs, ISRC, client name and timestamps do not
  change the result.

## Examples (fictional data)

| Input | Name sent to UUID v5 | MSID |
| --- | --- | --- |
| track `Fictional Track`, artist `Fictional Artist` | `["fictional track","fictional artist",null,null,null]` | `920e978b-2de3-5e5d-a2a1-f710290edb58` |
| the same plus release `Fictional Album`, track number `1`, duration `180` s | `["fictional track","fictional artist","fictional album","1",180]` | `5756bfbd-26bb-5f6d-b7cf-3ee360ef3eb2` |
| the same with spaces and capitals (`  FICTIONAL TRACK `, ` 1 `) | same as the line above | `5756bfbd-26bb-5f6d-b7cf-3ee360ef3eb2` |
| release sent as an empty string | `["fictional track","fictional artist","","1",180]` | `1bb6bbc1-bfe6-56ed-bf05-3368d8771d42` |
| track number `01` instead of `1` | `["fictional track","fictional artist","fictional album","01",180]` | `2ff638b1-3c10-5b69-a1ab-52e3d0139f69` |

The first row is frozen by the test `TestRecordingMSIDV1`
(`internal/listenbrainz/msid_test.go`). Python reproduces it with
`uuid.uuid5(uuid.UUID("99cd567d-43e0-59da-81df-dfc0f6da557e"), json.dumps(parts, separators=(",", ":"), ensure_ascii=False))`
for ASCII input.

## Changing the rules

The namespace identifies the normalization and the array layout. Any change to
either (for example adding a field) must use a new namespace, because the old
UUIDs must stay stable for clients that stored them. The code lives in
`internal/listenbrainz/msid.go`.

## Limits

- The MSID cannot be turned back into a track. To find the listen behind an MSID,
  calculate the MSID of the profile's listens and compare.
- Two different tracks with the same title, artist, release, track number and
  duration share an MSID, as in the public service.
- Editing a track's title, artist or release changes the MSID that new
  `playing_now` requests receive. A `delete-listen` sent with a previously read
  MSID then finds nothing to delete.
- Deleting a listen does not remember it: restoring an older export or backup
  can bring the listen back.

[Recording feedback](/reference/recording-feedback) accepts this derived MSID. A preference
stored by MSID can lose its catalog match after metadata edits; it remains saved.
