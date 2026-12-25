# Floox Helm chart

Deploys Floox and, by default, a bundled dex for sign-in on the same origin (`<publicUrl>/dex`),
like `deploy/compose`. The chart renders its objects with the
[bjw-s common library](https://bjw-s-labs.github.io/helm-charts/docs/common-library/), but its
values are Floox's own: see `values.yaml`. `values.schema.json` rejects unknown keys, so a
misspelt value fails at install time.

## Install

Each release publishes the chart, versioned like Floox, to `oci://ghcr.io/depau/charts/floox`:

```sh
helm install floox oci://ghcr.io/depau/charts/floox --version <version> \
  --set publicUrl=https://floox.example.org
```

Every push to `main` that passes CI publishes a nightly chart, `0.0.0-nightly.<n>`, which runs the
`nightly` image. The [nightly release](https://github.com/depau/floox/releases/tag/nightly) names the
current version:

```sh
helm install floox oci://ghcr.io/depau/charts/floox --version 0.0.0-nightly.<n> \
  --set publicUrl=https://floox.example.org
```

Nightlies sort below every release, and Helm skips them unless you ask for one. `--devel` instead
of `--version` picks the newest chart of any kind: the latest nightly only while there is no
release. All nightly charts use the same moving image tag; upgrading to another nightly chart
restarts the pod, which pulls it again.

From a checkout:

```sh
helm dependency build deploy/helm/floox
helm install floox deploy/helm/floox --set publicUrl=https://floox.example.org
```

This runs Floox on SQLite and dex on sqlite3, each on its own PVC (`<fullname>-data`,
`<fullname>-dex-data`). Pods run as non-root with a read-only root filesystem.

## Secrets

Secrets are `*SecretRef`s (`name`, `key`) to a Secret in the release namespace, which you create
yourself or through ExternalSecrets or Sealed Secrets. Only catalogue passwords and the Google
Translate key can also be given literally; the chart puts those in the Secret `<fullname>-env`.

| Value | Holds | Example |
|---|---|---|
| `oidc.clientSecretRef` | OIDC client secret (external IdP) | `kubectl create secret generic floox-oidc --from-literal=client-secret=…` |
| `dex.clientSecretRef` | OIDC client secret (bundled dex); optional, see below | `kubectl create secret generic floox-dex-client --from-literal=client-secret=$(openssl rand -hex 32)` |
| `bootstrapAdminPasswordSecretRef` | First admin's password (bundled dex); optional, see below | `kubectl create secret generic floox-admin --from-literal=password=…` |
| `database.postgres.passwordSecretRef` | PostgreSQL password | `kubectl create secret generic floox-db --from-literal=password=…` |
| `s3.accessKeySecretRef`, `s3.secretKeySecretRef` | S3 keys | `kubectl create secret generic floox-s3 --from-literal=access-key=… --from-literal=secret-key=…` |
| `catalogues.<key>.secretRef` | Catalogue URL, username, password; see [Store catalogues](#store-catalogues) | `kubectl create secret generic opds --from-literal=url=… --from-literal=password=…` |
| `googleTranslate.apiKeySecretRef` | Google Translate API key | `kubectl create secret generic floox-google --from-literal=api-key=…` |
| `secretKey.secretRef` | `secret.key`, exactly 32 bytes | `head -c 32 /dev/urandom > secret.key && kubectl create secret generic floox-secret-key --from-file=secret.key` |

`secret.key` signs sign-in cookies and seals stored settings. Without `secretKey.secretRef`, Floox
creates it on the data PVC on first start. Losing it signs everyone out and loses those settings.

## PostgreSQL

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

The URL is built from these fields; the password reaches Floox as `FLOOX_DATABASE_PASSWORD`, so
any character is safe. The bundled dex stores its users in the same database: its tables
(`password`, `keys`, `client`, …) do not overlap with Floox's.

## Files on S3 and running without a PVC

```yaml
s3:
  endpoint: https://s3.example.org
  bucket: floox
  accessKeySecretRef: {name: floox-s3, key: access-key}
  secretKeySecretRef: {name: floox-s3, key: secret-key}
```

`persistence.enabled: false` puts `/var/lib/floox` on an emptyDir. It needs all three of:
- `database.type: postgres`;
- `s3.endpoint`;
- `secretKey.secretRef.name`.

The chart refuses to render otherwise. With PostgreSQL, the bundled dex needs no PVC either.

To move an existing `secret.key` off the PVC, copy it from a pod that mounts the data PVC, for
example:

```sh
kubectl debug -it deploy/floox --image=busybox --target=app -- cat /proc/1/root/var/lib/floox/secret.key > secret.key
kubectl create secret generic floox-secret-key --from-file=secret.key
```

Check the copy is 32 bytes (`wc -c secret.key`) before setting `secretKey.secretRef.name`.

## Gateway API / Ingress

```yaml
httpRoute:
  enabled: true
  parentRefs: [{name: gateway, namespace: gateway, sectionName: https}]
  # hostnames default to publicUrl's host
```

```yaml
ingress:
  enabled: true
  className: nginx
  tls: true                    # uses the Secret <fullname>-tls
  # host defaults to publicUrl's host
```

## Sidecars and host aliases

`extraContainers` adds containers to the Floox pod, by name. `image` takes `repository`, `tag` and
an optional `pullPolicy`; `command`, `args`, `env`, `envFrom`, `ports`, `volumeMounts`, `resources`
and `securityContext` are the Kubernetes container fields:

```yaml
extraContainers:
  proxy:
    image: {repository: docker.io/library/caddy, tag: 2.10.0-alpine}
    args: [caddy, reverse-proxy, --from, ":8081", --to, "localhost:8080"]
    ports: [{name: proxy, containerPort: 8081}]
    resources:
      limits: {memory: 64Mi}
```

A sidecar gets none of Floox's environment, secrets or volumes. `volumeMounts` can name the pod's
own volumes: `data` (`/var/lib/floox`), `tmp` and, with `secretKey.secretRef.name` set,
`secret-key`. Sidecars run as the pod's user, 65532, unless their `securityContext` sets another.
The name `app` is taken by Floox.

`hostAliases` adds `/etc/hosts` entries to the Floox and dex pods, for example when a public name
must resolve to an internal address:

```yaml
hostAliases:
  - ip: 192.0.2.10
    hostnames: [sso.example.org]
```

## Store catalogues

`catalogues` adds OPDS catalogues to the Store. This one is served by a sidecar, and its URL, which
holds an access key, comes from a Secret:

```yaml
extraContainers:
  opds-bridge:
    image: {repository: registry.example.org/opds-bridge, tag: 1.0.0}
    ports: [{name: opds, containerPort: 8081}]
catalogues:
  bridge:
    name: Bridge
    secretRef:
      name: opds-bridge
      keys: {url: opds-url}    # opds-url holds http://localhost:8081/opds?key=…
```

`keys` says which key of the Secret holds `url`, `username` and `password`. A field left out of
`keys` can be set next to `name` instead: `url: https://books.example.org/opds`.

When the Secret holds only the access key, load it with `extraEnv` and put it in the URL. Catalogue
variables come after `extraEnv` in the container, so Kubernetes expands `$(VAR)` in `url`, `name`
and `username`:

```yaml
extraEnv:
  - name: OPDS_KEY
    valueFrom: {secretKeyRef: {name: opds-bridge, key: api-key}}
catalogues:
  bridge:
    url: http://localhost:8081/opds?key=$(OPDS_KEY)
```

The key must be URL-safe: it is inserted as is. Don't write an access key directly in `url`: anyone
who can read the Deployment sees it.

> **Warning:** Floox remembers the catalogue key (`bridge`) with every book added from it. Renaming
> or removing the key stops downloads of those books. `name` and the URL can change freely.

Keys are uppercased and `-` becomes `_`, so `my-books` and `MY_BOOKS` clash and the chart refuses
them.

## Google Translate

```yaml
googleTranslate:
  apiKeySecretRef: {name: floox-google, key: api-key}   # or apiKey: …
```

A user's own key wins over this one.

> **Warning:** this turns Google on for everyone and sends the key to their tablets, except for users
> who turn Google off or have their own key. In the Google Cloud console, restrict it to the Cloud
> Translation API and set a quota.

## Bundled dex

Create the first user once the pods run; an admin can add others on the web:

```sh
printf '%s\n' "$PASSWORD" | kubectl exec -i deploy/<fullname> -c app -- floox user add \
  --email you@example.org --name You --admin --password-stdin
```

Or set `bootstrapAdminEmail` and `bootstrapAdminPasswordSecretRef` when installing. They only work while
there are no users, so they never reset a password.

- **Storage:** Floox's PostgreSQL database when `database.type` is `postgres`, otherwise sqlite3
  on its own PVC (`dex.persistence`).
- **Other storage:** set `dex.storage` to a dex `storage` block, verbatim. Reference secrets as
  `$VARS` (dex expands them) and add the variables with `dex.extraEnv`:
  ```yaml
  dex:
    storage:
      type: mysql
      config: {host: mysql, database: dex, user: dex, password: $DEX_DB_PASSWORD}
    extraEnv:
      - name: DEX_DB_PASSWORD
        valueFrom: {secretKeyRef: {name: dex-db, key: password}}
  ```
  `type: kubernetes` needs RBAC and CRDs this chart does not create.
- **Client secret:** with `dex.clientSecretRef.name` empty, the chart creates
  `<fullname>-dex-client` once and keeps its value across upgrades with `helm lookup`. Under
  `helm template` (e.g. ArgoCD) lookup returns nothing and the value changes on every render:
  create the Secret yourself and set `dex.clientSecretRef.name`.

## External IdP

```yaml
dex:
  enabled: false
oidc:
  issuer: https://sso.example.org/realms/floox
  clientID: floox
  clientSecretRef: {name: floox-oidc, key: client-secret}
  providerName: Keycloak       # "Sign in with Keycloak"
  internalURL: ""              # issuer as reached from inside the cluster, when it differs
  adminClaim: groups           # admins: claim holds one of adminValues
  adminValues: floox-admins
  requiredClaim: ""            # sign-in only with one of requiredValues
  requiredValues: ""
```

Register `<publicUrl>/auth/callback` as the redirect URI.

Everyone the IdP lets in gets an account at their first sign-in; `requiredClaim` narrows that. Set
`adminClaim`, or `bootstrapAdminEmail` before the first sign-in: otherwise nobody is an admin.
