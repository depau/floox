# Floox

A small, self-hosted server that BOOX tablets sync to instead of the Onyx cloud. Your notes, books
and reading progress stay on your own server, and you can see them in the browser.

It plugs into what a homelab already runs, such as an OIDC provider or an OPDS library, but needs
none of it: Compose and the Helm chart bring their own sign-in.

**What works**

- Notes sync between tablets, with every page on the web and PDF export
- Books: upload them, sync them with progress, highlights and reading statistics
- A Store on the tablet, filled from OPDS catalogues such as Project Gutenberg or your own library
- Templates, screensavers, and translation with Bing or Google
- Sharing: BOOX's QR codes, and sending books and notebooks to other users of the server

**What doesn't**

- BOOX's shared note groups, PushRead, BOOXDrop's cloud push and sending by email
- Moving an existing library out of the Onyx cloud: a tablet uploads what it has

**Tested with** one BOOX Note Air 2 Plus on firmware 4.2. Other models with a similar firmware
should work, but nobody has tried yet: reports are welcome. The tablet needs Android 11 or later.
Before you pair, back up your notes on the tablet: Notes → ⋮ → Notes Settings → Backup and Restore.

## Quick start

You need a server the tablet can reach. Put a reverse proxy with HTTPS in front of Floox: plain
HTTP works for syncing, but browsers allow pairing over USB only on HTTPS pages.

1. Get the files and set your address. Floox listens on `127.0.0.1:8080`; `FLOOX_BIND` changes that.

   ```sh
   git clone https://github.com/depau/floox && cd floox/deploy/compose
   cat > .env <<EOF
   FLOOX_PUBLIC_URL=https://floox.example.org
   FLOOX_OIDC_CLIENT_SECRET=$(openssl rand -hex 32)
   EOF
   docker compose up -d
   ```

   This runs the latest release. Set `FLOOX_IMAGE=ghcr.io/depau/floox:<version>` in `.env` to stay
   on one version.

2. Create your account, with a password of at least 12 characters:

   ```sh
   read -rs PASSWORD
   printf '%s\n' "$PASSWORD" | docker compose exec -T floox floox user add \
     --email you@example.org --name You --admin --password-stdin
   ```

   Sign in on the web with it. You can add other people under Settings → Users.

3. In Settings → Devices, choose Pair a tablet. It installs the Floox Companion app on the tablet,
   over USB or by download, and connects it.

4. The Store starts empty. Add a catalogue under Settings → Store catalogues, for example Project
   Gutenberg: `https://www.gutenberg.org/ebooks.opds/`.

On Kubernetes, use the [Helm chart](deploy/helm/floox/README.md).

## Configuration

Settings are environment variables; `deploy/compose/compose.yml` lists the optional ones.

### Database

SQLite in the data directory by default. For PostgreSQL set `FLOOX_DATABASE_URL=postgres://…`;
`FLOOX_DATABASE_PASSWORD`, when set, replaces the password in it, so the URL itself holds no secret.

### Sign-in

The bundled dex keeps passwords for the users an admin adds. To use your own OIDC provider, set
`FLOOX_OIDC_ISSUER`, `FLOOX_OIDC_CLIENT_ID` and `FLOOX_OIDC_CLIENT_SECRET`, register
`<public URL>/auth/callback` there, and leave out dex and the `FLOOX_DEX_*` variables.

With an external provider, everyone it lets in gets an account at their first sign-in. If
the provider is open to people you don't know, set the required claim. An account that already
exists is only linked to an email the provider marks as verified.
- `FLOOX_BOOTSTRAP_ADMIN_EMAIL` creates the first admin while there are no users. Set it, or the
  admin claim below: otherwise nobody is an admin.
- `FLOOX_OIDC_ADMIN_CLAIM` and `FLOOX_OIDC_ADMIN_VALUES` (comma-separated) make users admins
  when the claim holds one of the values, checked at every sign-in.
- `FLOOX_OIDC_REQUIRED_CLAIM` and `FLOOX_OIDC_REQUIRED_VALUES` (comma-separated) refuse
  sign-in, even to existing users, unless the claim holds one of the values. Dex passwords
  carry no groups, so this is for external providers.

### File storage

Files are stored once per content, whoever uploaded them, under `$FLOOX_DATA_DIR/blobs`. Floox
deletes files no one references any more every hour; `floox gc` does it on demand.

To keep files in an S3-compatible bucket instead, set `FLOOX_S3_ENDPOINT` (`https://…`, or
`http://…`), `FLOOX_S3_BUCKET`, `FLOOX_S3_ACCESS_KEY` and `FLOOX_S3_SECRET_KEY` (or
`FLOOX_S3_SECRET_KEY_FILE`). Optional: `FLOOX_S3_REGION`, `FLOOX_S3_PREFIX` (key prefix),
`FLOOX_S3_BUCKET_LOOKUP=dns` for virtual-host-style buckets (path style is the default).
The data directory is still needed for the database, `secret.key` and caches.

`FLOOX_S3_DOWNLOADS=redirect` sends browser downloads straight to the bucket through 15-minute
signed links, instead of through Floox (`proxy`, the default). The bucket must then be reachable
from the browser. Tablets always download through Floox, because their storage client doesn't
follow redirects.

### Store catalogues and other server-wide settings

Catalogues can be set by the environment instead of Settings → Store catalogues. They show there as
"Set by the server" and can't be edited:

```sh
FLOOX_CATALOGUE_BOOKS_URL=https://books.example.org/opds
FLOOX_CATALOGUE_BOOKS_NAME="My books"   # optional, like the next two
FLOOX_CATALOGUE_BOOKS_USERNAME=reader
FLOOX_CATALOGUE_BOOKS_PASSWORD=...
```

`BOOKS` is yours to choose, one per catalogue. Books added from a catalogue remember it, so after
renaming or removing it tablets can't download them until it's back. A catalogue with the same URL
that was added in Settings is replaced, and its books move along.

`FLOOX_GOOGLE_TRANSLATE_API_KEY` turns Google translation on for everyone, except users who turn it
off or have a key of their own. Tablets call Google directly, so the key reaches the tablet of each
of those users: restrict it to the Cloud Translation API and set a quota.

## Troubleshooting

`FLOOX_LOG_LEVEL=debug` logs every tablet request (method, path, status, time). Failed tablet
requests are always logged.

`floox user pairing-code --email you@example.org` prints a pairing code without the web.

## Backups and upgrades

Back up the database and the files: the `floox-data` volume, or your PostgreSQL database, S3 bucket
and `secret.key`. With the bundled dex, also `dex-data`. Losing `secret.key` signs everyone out and
loses stored passwords and API keys.

Database changes are applied at startup. Back up before upgrading. Versions follow
[SemVer](https://semver.org): only a new major version needs changes to your setup, and its release
notes say which.

## Coming from Aragonite Alexandria

Tablets replicate with Floox itself; no Sync Gateway or Couchbase is needed. To move a library
from an existing Sync Gateway, run once:

```sh
floox import-gateway --gateway-admin-url http://sync-gateway:4985 --username Administrator \
  --password … --database floox
```

## More

- [Helm chart](deploy/helm/floox/README.md), [Floox Companion](companion/README.md)
- [Decisions](docs/decisions.md) and the original [plan](docs/plan.md)

Floox is a reduced rebuild of
[Aragonite Alexandria Server](https://github.com/jdkruzr/AragoniteAlexandriaServer), and Floox
Companion learned from [PowerSync](https://github.com/jdkruzr/AragonitePowerSync), both by jdkruzr
under Apache-2.0. Floox is licensed under [Apache-2.0](LICENSE); see [NOTICE](NOTICE). It is not
affiliated with Onyx International; BOOX is their trademark.
