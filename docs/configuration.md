# Configuration

Settings are environment variables, and the defaults work without any.
[`compose.yml`](../deploy/compose/compose.yml) lists the optional ones; the Helm chart has a value for
each setting below.

| | Default | Or |
|---|---|---|
| **[Database](#database)** | SQLite | PostgreSQL |
| **[Sign-in](#sign-in)** | Bundled, with passwords | Your own OIDC provider |
| **[Files](#file-storage)** | On disk | An S3-compatible bucket |
| **[Store catalogues](#store-catalogues)** | Added on the web | Set by the server |

## Database

SQLite in the data directory by default. For PostgreSQL set `FLOOX_DATABASE_URL=postgres://…`;
`FLOOX_DATABASE_PASSWORD`, when set, replaces the password in it, so the URL itself holds no secret.

Helm values:

```yaml
database:
  type: postgres
  postgres:
    host: floox-db-rw          # CloudNativePG cluster "floox-db"
    user: app
    database: app
    sslMode: require
    passwordSecretRef: {name: floox-db-app, key: password}
```

## Sign-in

The bundled dex keeps passwords for the users an admin adds. The first admin can come from the
environment, instead of from `floox user add`:

- `FLOOX_BOOTSTRAP_ADMIN_EMAIL` and `FLOOX_BOOTSTRAP_ADMIN_PASSWORD` (or
  `FLOOX_BOOTSTRAP_ADMIN_PASSWORD_FILE`) create that account while there are no users. With users,
  they do nothing, so they can't reset a password. Floox doesn't start with a password it would
  refuse on the web: use 12 to 72 characters.

The [all-in-one image](install.md#one-container) sets up its own sign-in, so it needs no `FLOOX_OIDC_*`
or `FLOOX_DEX_*` variables and refuses to start with them.

To use your own OIDC provider with the regular image, set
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

Helm values:

```yaml
dex:
  enabled: false
oidc:
  issuer: https://sso.example.org/realms/floox
  clientID: floox
  clientSecretRef: {name: floox-oidc, key: client-secret}
  providerName: Keycloak       # "Sign in with Keycloak"
  adminClaim: groups           # admins: claim holds one of adminValues
  adminValues: floox-admins
  requiredClaim: ""            # sign-in only with one of requiredValues
  requiredValues: ""
```

With the chart, `bootstrapAdminEmail` and `bootstrapAdminPasswordSecretRef` are the values for the first
admin.

## File storage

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

Helm values:

```yaml
s3:
  endpoint: https://s3.example.org
  bucket: floox
  accessKeySecretRef: {name: floox-s3, key: access-key}
  secretKeySecretRef: {name: floox-s3, key: secret-key}
```

### Kubernetes without a volume

`persistence.enabled: false` needs all three of `database.type: postgres`, `s3.endpoint` and
`secretKey.secretRef.name`. The chart refuses to render otherwise.

## Store catalogues

Catalogues can be set by the environment instead of Settings → Store catalogues. They show there as
"Set by the server" and can't be edited:

```sh
FLOOX_CATALOGUE_BOOKS_URL=https://books.example.org/opds
FLOOX_CATALOGUE_BOOKS_NAME="My books"   # optional, like the next two
FLOOX_CATALOGUE_BOOKS_USERNAME=reader
FLOOX_CATALOGUE_BOOKS_PASSWORD=...
```

Helm values:

```yaml
catalogues:
  books:
    name: My books
    url: https://books.example.org/opds
    secretRef:
      name: opds
      keys: {username: username, password: password}
```

`BOOKS`, or the key `books` in the chart, is yours to choose, one per catalogue. Books added from a
catalogue remember it, so after renaming or removing it tablets can't download them until it's back. A
catalogue with the same URL that was added in Settings is replaced, and its books move along.

## Google translation

`FLOOX_GOOGLE_TRANSLATE_API_KEY` turns Google translation on for everyone, except users who turn it
off or have a key of their own. Tablets call Google directly, so the key reaches the tablet of each
of those users: restrict it to the Cloud Translation API and set a quota.

Helm values:

```yaml
googleTranslate:
  apiKeySecretRef: {name: floox-google, key: api-key}   # or apiKey: …
```
