---
title: Now-playing API
description: Read a listening profile's active track through ListenBrainz.
---

`GET /apis/listenbrainz/1/user/{slug}/playing-now` returns the active track.
Public profiles need no key; protected profiles require
`Authorization: Token YOUR_PROFILE_KEY`. A browser session does not authorize
this ListenBrainz read.

Both legacy routes, `/apis/web/v1/profiles/{slug}/now-playing` and
`/apis/web/v1/now-playing`, return 404 without redirects.

HTTP 200 uses the ListenBrainz envelope:

```json
{
  "payload": {
    "count": 1,
    "user_id": "casa",
    "playing_now": true,
    "listens": [{
      "user_name": "casa",
      "playing_now": true,
      "track_metadata": {
        "artist_name": "Example artist",
        "track_name": "Example track",
        "additional_info": {"duration_ms": 180000}
      }
    }]
  }
}
```

When nothing is playing, `payload.count` is zero and `payload.listens` is empty.
Check the count rather than the envelope's `playing_now`, which is always true.
The upstream shape has no `started_at`, local catalog ID or playback progress.
See [dashboard API compatibility](/reference/dashboard-api/).

A `playing_now` submission is answered without waiting for external sources. A
track that is new to the catalog is shown with the submitted title, artist and
album first. Its cover and links appear when the background lookup finishes, as
a new state of the same playback with the same start time. Live pages and
network displays receive that change by themselves.

The track is chosen and created by the same rules as a listen, including the
[metadata rules](/guides/metadata-rules/), so a notification and the listen that
follows it belong to the same track:

- The artist name and the title are kept as submitted. A guest written in the
  text, as in `Song (feat. Guest)`, is not turned into a separate artist. To
  credit several artists, the player sends a list, such as
  `additional_info.artist_names` or `mbid_mapping.artists`.
- A track submitted without an album stays without one, and has no cover.
- When a listen with the same data would wait for review, for example because two
  artists share the name or MusicBrainz contradicts the submitted IDs, the
  submitted names are shown and nothing is added to the catalog.

## Clear the current track

`POST /apis/listenbrainz/1/playing-now/delete` ends the current track at once,
for a player that pauses or stops. It requires
`Authorization: Token YOUR_PROFILE_KEY` and only affects that key's profile. The
web interface and network displays switch to "nothing playing" immediately.
Listening history does not change.

The JSON body is optional:

```json
{"client": "Example player"}
```

With `client`, a track submitted by a different `additional_info.submission_client`
is kept and the answer is `404`. Without a body or `client`, or when the player
that submitted the track did not send `submission_client`, the track is always
cleared.

| Status | Meaning |
| --- | --- |
| `200 {"status":"ok"}` | Cleared, or nothing was playing |
| `400` | The body is not a JSON object, or `client` is not a string |
| `401` | Missing or invalid key |
| `404` | The current track was submitted by another client |

To show the track again after a pause, submit `playing_now` again. The deletion
is not forwarded to relay destinations, where the track stays until it expires.

## Network displays

A network display, such as a 64×64 LED panel, can poll TuneTrail or keep an
event stream open for the current track and its cover. The device only makes
outbound requests, so it needs no port forwarding.

| Method and path | Response |
| --- | --- |
| `GET /apis/tunetrail/v1/display?user={slug}&since={token}` | Current state, or `204` while nothing changed |
| `GET /apis/tunetrail/v1/display/events?user={slug}` | [Event stream](#event-stream) of the same state |
| `GET /apis/tunetrail/v1/display/cover?user={slug}` | The current track's cover as a 64×64 WebP |

Public profiles need no key. Private profiles require one of their own API
keys in `Authorization: Token YOUR_PROFILE_KEY`; a browser session does not
authorize these routes. A missing profile, a private profile without a valid key
and another profile's key all return the same `404`.

There is no read-only key: a key stored on a device can also submit and delete
listens. Create a separate key for the device so you can revoke it, and use
HTTPS over untrusted networks.

```json
{
  "token": "v1b2…-….7",
  "playing": true,
  "trackName": "Example track",
  "artistName": "Example artist",
  "albumName": "Example album",
  "duration": 180,
  "startedAt": 1766000000,
  "imageUrl": "/apis/tunetrail/v1/display/cover?image=…&user=casa"
}
```

- Send the last `token` back as `since`. The answer is `204` with no body until
  the state changes. A repeated `playing_now` submission also changes the token.
- When nothing is playing, the body is `{"token":"none","playing":false}`.
- `albumName`, `duration` (seconds) and `imageUrl` are omitted when unknown.
- `imageUrl` is relative to your TuneTrail address and needs the same key as the
  state. It stays the same while the artwork does, so a device can skip the
  download. It returns `404` once another cover is playing; poll again.
- The cover route answers `404` when the track has no artwork. Artwork added
  after the track started shows up with the next change of token.

Limits per IP address count a whole `/64` network as one address for IPv6. Behind a
reverse proxy, set [`TUNETRAIL_TRUSTED_PROXIES`](/reference/configuration/#tunetrail_trusted_proxies);
otherwise everyone behind it shares them.

These routes share a limit of 30 requests per 10 seconds per IP address, separate
from the ListenBrainz limit used by submissions. Over the limit they return
`429`; polling every 2 or 3 seconds is enough.

### Event stream

`GET /apis/tunetrail/v1/display/events?user={slug}` tells the display as soon as
the state changes, as [Server-Sent Events](https://html.spec.whatwg.org/multipage/server-sent-events.html).
Access and the `Authorization` header are the same as for `/display`.

```text
retry: 5000

event: track
data: {"token":"none","playing":false}

: ping
```

- Each `track` event carries the same JSON as `GET /display`. The first one is the
  current state; another follows each new notification and the end of a track.
- A `: ping` comment arrives every 25 seconds. If nothing arrives for about a
  minute, reconnect.
- The server ends every stream after 5 minutes; reconnect. It also ends it when
  access is withdrawn: at once when the key is revoked or the profile turns
  private in the web interface.
- At most 4 streams per IP address and 16 in total are open at a time,
  counted apart from the web interface's. Over the limit the answer is `503` with
  `Retry-After`; poll `/display` meanwhile. Each connection also counts toward
  the request limit above.

Behind a reverse proxy, the events route must not be buffered, cached or
compressed, and its read timeout must be longer than 25 seconds. TuneTrail
sends `X-Accel-Buffering: no`, which nginx honours unless configured to ignore it.

## Internal playback lifetime

Players submit `playing_now` to `/apis/listenbrainz/1/submit-listens` with the
profile's API key.

The duration of a playback is the positive `additional_info.duration`
(seconds) or `duration_ms` (at least 1000) the player submitted, otherwise the
catalog's. The same value sets the expiry and is shown in the browser and in the
network display state. When neither source has one, the duration is omitted and
the entry lasts 10 minutes.

The optional `listened_at` supplies the playback start in Unix seconds.
TuneTrail accepts it only if it is no more than 5 seconds ahead of receipt
time, and no older than the duration (10 minutes when unknown). An implausible
value falls back to receipt time. Without `listened_at`, a new track starts at
receipt time.

A notification that repeats the submitted track, or leads to the same catalog
track, while the profile's cache entry is still live, is ignored, as in
listenbrainz-server: the start, the
deadline, the submitted metadata and the display token do not change, whatever
its `listened_at`. Changing tracks starts a new playback; returning to a previous
track also starts a new playback. A notification received after expiration starts
a new playback even if the track is the same.

The entry expires at start plus duration, or when a player
[clears it](#clear-the-current-track). Because repeats are ignored, a
pause is not accounted for: a paused track can leave before it ends. Playback
state is isolated per profile and stored only in memory; a server restart clears
it. Missing or deleted tracks are cleared on read.

The internal start controls cache expiry and the browser's playback state;
it is not exposed by the ListenBrainz response. Clients cannot estimate progress
from this read. Notifications do not report pauses, seeks or playback speed.

`playing_now` updates the catalog and temporary playback state, without creating
a historical listen. Finalized `single` and `import` submissions continue through
the existing durable listening-history ingestion process.
