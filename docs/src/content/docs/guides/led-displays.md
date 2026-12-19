---
title: LED displays, Tuneshine and tune-display
description: Show the cover of the track playing in TuneTrail on a 64x64 LED panel.
---

A 64x64 LED panel can show the cover of whatever a profile is playing, a bit like
a small picture frame that follows your music. Two projects matter here:

- [Tuneshine](https://tuneshine.rocks) is a commercial 64x64 pixel display. It has
  a local HTTP API that other software can send covers to.
- [tune-display](https://github.com/ebrgr/tune-display) is an open source firmware
  (MIT) for an Adafruit Matrix Portal S3 with a 64x64 HUB75 panel. It is part of
  the TuneTrail family and is not affiliated with Tuneshine.

## What works with TuneTrail

tune-display reads TuneTrail directly. It has a cloud mode that asks a TuneTrail
server what a profile is playing and shows that cover, so no other software sits in
between. This needs TuneTrail 0.0.233 or newer. With 0.0.234 or newer the panel is
told about each change as it happens instead of asking over and over.

TuneTrail does not send covers to a Tuneshine on its own, and it has no setting
for that. tune-display answers to the same local API as a Tuneshine, so software
written for a Tuneshine can also send covers to a tune-display panel.

## Set up a tune-display panel

1. Build the firmware and upload it to the Matrix Portal S3. The
   [README](https://github.com/ebrgr/tune-display#build-and-upload) lists the
   hardware, the power supply it needs and the upload commands.
2. Join the open network `tunedisplay-setup` that the panel creates when it has no
   Wi-Fi, open `http://192.168.4.1/` and enter your Wi-Fi details. Choose the
   settings password the first time you open the page.
3. In TuneTrail, create an API key just for the panel under **My account → API
   keys** (see [Adding users](/guides/adding-users/#2-get-the-api-key)). Use a
   separate key rather than your player's: any TuneTrail key can also submit and
   delete listens, and the panel stores its key unencrypted. You can revoke it
   without touching your players.
4. On the panel's settings page, enter the address of your TuneTrail server, the
   profile's URL name (for `/maria`, enter `maria`) and the key. A public profile
   needs no key.

The panel shows a clock while nothing plays, and the cover while a track does.
The cover only appears if your player tells TuneTrail what is playing now. Players
that send only finished listens never trigger the display. See
[Setting up the scrobbler](/guides/scrobbler/).

The panel clears itself when the track ends. TuneTrail ends "now playing" after the
duration the player reports, or after the catalog duration when the player gives
none.

## The display endpoint

TuneTrail serves the display data under `/apis/tunetrail/v1/display`, for any
client that wants to build its own display. All routes take `user=<profile URL name>`.

| Route | Response |
| --- | --- |
| `GET /display` | JSON for the profile's current track, or 204 when `since` equals the token of the state you already have |
| `GET /display/events` | Server-Sent Events: a `track` event on connect and on every change, including when the track expires |
| `GET /display/cover` | The current track's cover as a 64x64 WebP, or 404 |

The JSON has `token` and `playing`. While a track plays it also has `trackName`,
`artistName`, `albumName`, `duration` (seconds), `startedAt` and `imageUrl`. The
image address is relative, and it names the image itself, so a panel never shows
old text with new artwork. The cover route never returns the SVG placeholder,
because a panel cannot decode it; a track without artwork gets 404.

Public profiles need no key. A private profile needs one of its own API keys in
`Authorization: Token YOUR_KEY`. A browser session does not count, and every
denial looks like "not found". These routes have their own request limit, so a
display never uses up the allowance that players need for submissions.

## Using a Tuneshine

A Tuneshine shows covers that another program sends to its local API.
TuneTrail is not that program, so something else has to deliver the cover. Collectors such
as [multi-scrobbler](https://github.com/FoxxMD/multi-scrobbler) support Tuneshine
as a destination; see [External collectors](/guides/collectors/) for how they
connect to TuneTrail. A Tuneshine has not been tested with TuneTrail.
