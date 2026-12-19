---
title: External collectors, Deezer and TIDAL
description: Send plays from Scrobblet, multi-scrobbler and other collectors to TuneTrail.
---

A collector watches a player or a streaming account and sends each play to
TuneTrail through the ListenBrainz API. TuneTrail has no built-in collector for
plays from Spotify, Deezer or TIDAL. To bring in Spotify history files, see
[Importing data](/guides/importing).

Every setup needs the API key of one profile (**My account → API keys**). The key
decides which history receives the plays. See [Setting up the scrobbler](/guides/scrobbler).

Examples below use `https://your-tunetrail.example`.

## multi-scrobbler

Tested with multi-scrobbler commit `9838aef` (after 0.21.6) running from source.
Use the `listenbrainz` client for public or private profiles.

Stop multi-scrobbler before updating TuneTrail. After updating, remove
`koito.json`, create `listenbrainz.json` below, then start multi-scrobbler again
and check that it connects and delivers a new play. The retired Koito reads return
404 without redirects; an old client cannot deliver plays reliably.

`listenbrainz.json`:

```json
[
  {
    "id": "tunetrail",
    "name": "tunetrail",
    "configureAs": "client",
    "data": {
      "url": "https://your-tunetrail.example/apis/listenbrainz/",
      "token": "PROFILE_API_KEY",
      "username": "PROFILE_URL_NAME"
    }
  }
]
```

Include any deployment subpath before `/apis`. The `username` must be the URL
name (slug) of the profile that owns the key: history uses this name, while
submissions use the key's profile. Do not run both client configurations.
`refreshEnabled: false` is unnecessary: preload and refresh history reads work
with this client. A revoked or invalid key cannot read a private profile.

## Scrobblet

Scrobblet reads Spotify or a WiiM device. Both its `koito` and `listenbrainz`
targets delivered plays to TuneTrail with one and with two profiles. This was
tested at commit `15c5157` with a simulated WiiM; a real WiiM device and Spotify
were not tested.

```bash
SCROBBLET_TARGETS=koito
KOITO_URL=https://your-tunetrail.example
KOITO_TOKEN=PROFILE_API_KEY
```

Add the source settings (`SCROBBLET_SOURCE` and its variables) as described in the
[Scrobblet documentation](https://github.com/degeens/scrobblet).

## Deezer

Deezer is not a TuneTrail source: its official developer API no longer accepts new
applications. These routes come from each project's documentation and were not
tested with TuneTrail:

- [Pano Scrobbler](/guides/pano-scrobbler) reads what the Deezer app is
  playing on the same Android or desktop device. This is the first option to try.
- multi-scrobbler's [Deezer source](https://docs.multi-scrobbler.app/configuration/sources/deezer/)
  reads the account history through an unofficial method. Its documentation warns
  that this likely breaks Deezer's terms, requires Premium and can stop working at
  any time.

## TIDAL

TuneTrail has no TIDAL source either. These routes were not tested with a
TIDAL account:

- [Pano Scrobbler](/guides/pano-scrobbler) reads what the TIDAL app is playing
  on the same device.
- [TIDAL Hi-Fi](https://github.com/Mastermindzh/tidal-hifi), an unofficial
  desktop app, sends ListenBrainz plays itself. In its ListenBrainz settings,
  enter the key as the token and the full submission address as the API URL:
  `https://your-tunetrail.example/apis/listenbrainz/1/submit-listens`.

A collector only records plays from the moment it runs, unless its documentation
says it reads past history.
