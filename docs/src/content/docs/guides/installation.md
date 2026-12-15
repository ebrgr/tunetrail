---
title: Installation
description: Guide on how to install TuneTrail to start tracking your listening history.
---

## Docker

Docker is the easiest way to run TuneTrail. Make a folder for it, save the
following file in that folder as `compose.yaml`, and change the password:

```yaml title="compose.yaml"
services:
  tunetrail:
    image: ghcr.io/ebrgr/tunetrail:latest
    container_name: tunetrail
    ports:
      - "127.0.0.1:4110:4110"
    environment:
      # Used only on the first start, to create the administrator "default".
      - TUNETRAIL_DEFAULT_PASSWORD=change-this-password
      - TZ=Etc/UTC
    volumes:
      - ./tunetrail:/etc/tunetrail
    restart: unless-stopped
```

Then start it from that folder:

```sh
docker compose up -d
```

Open <http://localhost:4110>. The first start creates the `tunetrail` folder next
to the file, which holds your database and settings. You should see the profile
directory with one profile, `default`.

![The TuneTrail profile directory after the first start, with the default profile](../../../assets/installation/directory.png)

Select **Sign in** and use the username `default` and the password from the file.
See [First sign-in](#first-sign-in) below.

Some things worth knowing:

- Change `TZ` to your own time zone, for example `America/Sao_Paulo`, so daily
  charts follow your day.
- The password in the file is read only while the database has no accounts.
  Changing it later does nothing; change it in **My account** instead.
- The port is published on `127.0.0.1`, so only this computer can open it. To
  reach TuneTrail from other devices, put a reverse proxy with HTTPS in front of it.
  Publishing `"4110:4110"` instead opens it to your whole network.
- TuneTrail is a prerelease. Copy the `tunetrail` folder before you update.

Useful commands, run in the same folder:

```sh
docker compose logs --tail=50   # what the server is doing
docker compose pull             # download the newest image
docker compose up -d            # restart on the new image
docker compose stop             # stop; your data stays in ./tunetrail
```

You can pin a version by replacing `latest` with a tag such as `0.0.219`.
The repository also ships `deploy/compose.yaml`, which reads its settings from a
`.env` file. Use it if you already have a deployment from an earlier version and
follow the [upgrade table](https://github.com/ebrgr/TuneTrail/blob/main/DEPLOYMENT.md#update-an-existing-deployment-environment).

You can find a full list of configuration options in the [configuration reference](/reference/configuration/).

## Build from source

If you don't want to use docker, you can also build the application from source.

**Note that no support is provided when running TuneTrail built from source.**

Install Go at the version declared in `go.mod` and `make`. The Go application
builds with `CGO_ENABLED=0` and does not require libvips or a C compiler. Node.js
is only needed for interface script tests and documentation; the optional Go race
detector needs a C compiler.

Then, clone the repository and execute the build command using the included Makefile:

```sh
git clone https://github.com/ebrgr/TuneTrail.git && cd TuneTrail
make build
```

When the build is finished, you can run the executable at the root of the directory.

```sh
./tunetrail
```

Then, navigate your browser to `localhost:4110` to enter your TuneTrail instance.

## First sign-in

Open `/login` and sign in as the administrator. With the file above that is `default`
and the password you set. With `deploy/compose.yaml`, it is the value of
`TUNETRAIL_ADMIN_USERNAME` and `TUNETRAIL_ADMIN_PASSWORD`. Do not use `admin`
as the username: it is a reserved word and the server refuses to start.

For a source build on a new database, the first startup creates the administrator `default` with the
password `changeme`, and its profile at `/default`. To use other values, set
`TUNETRAIL_DEFAULT_USERNAME` and `TUNETRAIL_DEFAULT_PASSWORD` before the first
startup (see [Configuration](/reference/configuration/)).

:::caution
Change the default password in **My account → Account → Password** after the first sign-in.
Until you do, the Account tab shows a warning.
:::

![The My account page right after the first sign-in, with the default password warning](../../../assets/installation/first-sign-in-account.png)

## Listening profiles and upgrades

The directory at `/` lists profiles. Sign in at `/login` to manage your
account and profile. Administrators can manage all accounts and profiles.

To add other people, see [Adding users](/guides/adding-users/). For profile settings and player keys, see [Listening profiles](/guides/profiles/).
For upgrading an existing Koito SQLite installation or restoring from backup,
follow [Multiuser operations](/guides/multiuser-operations).
