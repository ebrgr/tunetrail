---
title: Setting up Pano Scrobbler
description: Use Pano Scrobbler (Android and desktop) as a TuneTrail player, and its known limitations.
---

## Server-side address and key

Pano Scrobbler accepts a custom ListenBrainz server, but its login screen adds the
trailing slash to the root and the adapter appends `1/` to every route. Configure
it with the base URL without the final `1`:

```text
https://your-tunetrail.example/apis/listenbrainz/
```

Use a person's TuneTrail API key as the token. Create and copy the key in
**My account → API keys**, or select the profile in the administration; see
[Setting up the scrobbler](/guides/scrobbler) and [Listening profiles](/guides/profiles).
Each key sends to exactly one profile, so different people and devices stay separate.

## What the server accepts

The behavior below was verified against the Pano Scrobbler client code
(commit `f87001c`, 09/12/2026) with contract tests that replay its exact
requests; the device test itself is still pending.

- Login calls `GET /apis/listenbrainz/1/validate-token` and requires a
  `user_name` in the response. TuneTrail returns the profile slug there for a
  valid key. A revoked key still answers HTTP 200 with `"valid": false` and no
  `user_name`, so Pano reports an invalid token, and every submission with it
  receives 401 immediately.
- Now playing posts `listen_type: "playing_now"` with `?return_msid=true`
  and no timestamp. TuneTrail answers `{"status": "ok", "recording_msid": "…"}`
  (a [derived MSID](/reference/recording-msid)), shows the track in the
  profile's now-playing view, and stores nothing in history. Reading
  `user/{user}/playing-now` echoes the submitted `track_metadata` verbatim,
  including every `additional_info` and `mbid_mapping` key the app sent, as
  ListenBrainz does, and completes only the missing fields from the resolved
  catalog (album title, duration, recording MBID, artist names). On a public
  profile, anyone reading now-playing sees all the fields the app submitted.
- Single listens and import batches from the offline queue are accepted
  with their original timestamps. Resending the same listen never creates a
  duplicate in history: the repeat is decided as a duplicate or waits in the
  review queue, depending on the profile's duplicate-review setting. A repeated
  request with the same `Idempotency-Key` header replays the original receipt.
- Deleting a listen uses `POST /1/delete-listen` with the same key. The body
  is `{"listened_at": <epoch seconds>, "recording_msid": "<uuid>"}`, where the
  MSID is the one returned by the history reads. Every listen of the profile
  that matches the MSID at that exact second is removed immediately, including
  repeats that share the second, and the server answers `{"status": "ok"}`
  (404 when nothing matched). Pano Scrobbler sends this request from its own
  history view.
- Profile isolation is enforced by the key: the same music sent with two
  keys lands in two independent histories.

## What Pano reads back

With the same key, Pano also reads the profile through the ListenBrainz API.
Every route is scoped to the key's own profile and follows the profile's
privacy rules (a private profile needs its own key).

- History (`user/{user}/listens`) pages by exclusive `max_ts` and returns
  `recording_msid`, `mbid_mapping` (`recording_mbid`, `release_mbid`,
  `artist_mbids`) and `latest_listen_ts`/`oldest_listen_ts`. Album art in the
  history list comes from `mbid_mapping.release_mbid`.
- Charts (`stats/user/{user}/artists`, `releases`, `recordings`) answer
  with `range`/`offset`/`count` pagination, the `total_*_count` and 204 when
  there is nothing to rank. Artist rows carry both `artist_mbid` (upstream
  shape) and `artist_mbids` (what Pano reads).
- Listening activity (`stats/user/{user}/listening-activity`) returns
  year/month/day buckets per `range`, as Pano expects.
- The listen count in the side menu comes from `user/{user}/listen-count`.
  See the [dashboard API reference](/reference/dashboard-api/) for the full
  response shapes.

## Known limitations

- Love/unlove uses `feedback/recording-feedback` with `score: 1` or `0` and
  a recording MBID or TuneTrail's [derived MSID](/reference/recording-msid).
  If a heard MSID has an MBID, the preference is saved by MBID; otherwise it
  remains an MSID preference. Metadata edits can change a derived MSID.
- These routes remain unavailable (404): `user/{user}/following` and
  `metadata/lookup`.
- Deleting a listen does not remove it from a relay destination: the other
  server keeps its copy, and TuneTrail does not propagate deletions. Delete it
  there too if the destination is another player.
- Restoring an export or backup made before a deletion brings the listen
  back: the API does not remember deletions, so old exports still contain the
  listen.
- Editing a track's title, artist or release changes its
  [derived MSID](/reference/recording-msid), so a deletion sent with the MSID
  read before the edit no longer matches (404).
- Anyone with the profile key can delete its listens. The delete shares the
  submission rate limit, and deletions cannot be undone; keep the key private.
- The ISRC sent by Pano is currently ignored by the server; the listen is still
  recorded normally.
