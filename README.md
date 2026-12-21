# Floox

A small, self-hosted server that BOOX tablets sync to instead of the Onyx cloud: notes, books and
reading progress. It is meant to plug into what a homelab already runs (an OIDC provider, an
OPDS library such as Grimmory, a CalDAV server) rather than reimplementing them.

Status (2026-12-21): every milestone of the [plan](docs/plan.md) is built and tested with
synthetic data, CBL-java clients and Docker Compose, and sync, books, notes, the Store and the
extras work on a real tablet. Open points are listed under "Open questions" in the
[decisions](docs/decisions.md).
Kubernetes users can install the chart in `deploy/helm/floox` (see its README).

- [Decisions](docs/decisions.md)
- [Implementation plan](docs/plan.md)

Floox is a reduced rebuild of
[Aragonite Alexandria Server](https://github.com/jdkruzr/AragoniteAlexandriaServer) (Apache-2.0),
and uses [PowerSync](https://github.com/jdkruzr/AragonitePowerSync) (Apache-2.0) to point the
tablet at the server.

## Running

`deploy/compose/compose.yml` runs Floox with a bundled dex:

```sh
FLOOX_PUBLIC_URL=https://floox.example FLOOX_OIDC_CLIENT_SECRET=$(openssl rand -hex 32) \
  docker compose -f deploy/compose/compose.yml up -d
```

`FLOOX_DATABASE_PASSWORD`, when set, replaces the password in a `postgres://` `FLOOX_DATABASE_URL`, so the URL itself holds no secret.

Tablets replicate with Floox itself; no Sync Gateway or Couchbase is needed. To move a library
from an existing Sync Gateway, run once:

```sh
floox import-gateway --gateway-admin-url http://sync-gateway:4985 --username Administrator \
  --password … --database floox
```

### Sign-in

With an external OIDC provider, everyone it lets in gets an account at their first sign-in. If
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
off or have a key of their own. Tablets call Google directly, so the key reaches the tablet of each of those users:
restrict it to the Cloud Translation API and set a quota.

## Troubleshooting

`FLOOX_LOG_LEVEL=debug` logs every tablet request (method, path, status, time). Failed tablet
requests are always logged.
