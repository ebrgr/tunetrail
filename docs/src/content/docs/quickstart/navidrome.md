---
title: Navidrome Quickstart
description: How to set up TuneTrail to work with your Navidrome instance.
---

## Configure TuneTrail

This example uses Docker Compose.

```yaml title="compose.yaml"
services:
  tunetrail:
    image: ghcr.io/ebrgr/tunetrail:latest
    container_name: tunetrail
    environment:
      # Creates the administrator "default" on the first start only.
      - TUNETRAIL_DEFAULT_PASSWORD=${TUNETRAIL_ADMIN_PASSWORD:?Set TUNETRAIL_ADMIN_PASSWORD before starting}
    ports:
      - "127.0.0.1:4110:4110"
    volumes:
      - ./tunetrail:/etc/tunetrail
    restart: unless-stopped
```

Set `TUNETRAIL_ADMIN_PASSWORD` in the environment, run `docker compose up -d`
and open <http://localhost:4110>.

## Configure Navidrome

Navidrome needs two environment variables: one turns the ListenBrainz feature
on and one points it at TuneTrail. Where you set them depends on how you run
Navidrome. With Docker Compose they go under `environment`:

```yaml title="compose.yaml (Navidrome)"
    environment:
      - ND_LISTENBRAINZ_ENABLED=true
      - ND_LISTENBRAINZ_BASEURL=https://your-tunetrail.example/apis/listenbrainz/1
```

Replace the address with the one you use to open TuneTrail and keep the
`/apis/listenbrainz/1` ending. If Navidrome runs in a container on the same
machine, `localhost` points at the container itself, so use the host's address
or a Docker network name instead.

## Get an API key

Each Navidrome user needs a key from their own TuneTrail profile. A shared key
puts everyone's plays in one history.

Sign in to TuneTrail at `/login`, open **My account → API keys** and copy the
key, either with the **Copy** button or by selecting the text. An administrator
can do the same for another person under **Administration → Accounts and
profiles**, and [Adding users](/guides/adding-users/) covers creating the
account first.

![The API keys tab in TuneTrail with a key ready to copy](../../../assets/navidrome/tunetrail-api-key.png)

## Enable ListenBrainz in Navidrome

In Navidrome, open **Settings** at the top right and choose **Personal**. The
**Scrobble to ListenBrainz** switch is off. Turn it on and Navidrome asks for a
token. Paste the TuneTrail key there.

![Navidrome asking for the ListenBrainz token, with the TuneTrail key pasted in](../../../assets/navidrome/navidrome-token-filled.png)

Select **Save**. Navidrome checks the key against TuneTrail and confirms with
"ListenBrainz successfully linked and scrobbling enabled".

![Navidrome Personal settings with Scrobble to ListenBrainz turned on](../../../assets/navidrome/navidrome-enabled.png)

New plays now reach TuneTrail as you listen. If Navidrome rejects the key,
check the `ND_LISTENBRAINZ_BASEURL` value and that TuneTrail is reachable from
the machine that runs Navidrome.

## Optional: use Navidrome for covers and metadata

TuneTrail can also read covers and metadata from Navidrome. Sign in as the
administrator, open **Server configuration** (`/admin/settings`), enter the
Navidrome address in **Subsonic URL** and press
**Generate Navidrome credentials** next to **Subsonic parameters**. Enter a
Navidrome username and password, then **Generate parameters**, or
**Test connection** to check them first.

The password stays in your browser, which uses it to calculate a token
(`md5(password + salt)`). TuneTrail saves the token and the salt. Anyone who has
them can use Navidrome as that user until the password changes, so use a
dedicated user without administrator rights. The generator needs JavaScript and
is not offered when `TUNETRAIL_SUBSONIC_PARAMS` comes from the environment. See
[Configuration](/reference/configuration/).
