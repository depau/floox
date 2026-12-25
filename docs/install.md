# Install

## Requirements

- A server the tablet can reach.
- A reverse proxy with HTTPS in front of Floox. Plain HTTP works for syncing, but browsers allow
  pairing over USB only on HTTPS pages.
- A BOOX tablet with Android 11 or later.

Tested with one BOOX Note Air 2 Plus on firmware 4.2. Other models with a similar firmware should
work, but nobody has tried yet: [reports are welcome](https://github.com/depau/floox/issues).

> [!IMPORTANT]
> **Back up your notes before you pair.**
> On the tablet: Notes → ⋮ → Notes Settings → Backup and Restore.

## Docker Compose

1. **Get the files and set your address.**

   ```sh
   git clone https://github.com/depau/floox && cd floox/deploy/compose
   cat > .env <<EOF
   FLOOX_PUBLIC_URL=https://floox.example.org
   FLOOX_OIDC_CLIENT_SECRET=$(openssl rand -hex 32)
   EOF
   docker compose up -d
   ```

   Floox listens on `127.0.0.1:8080`; `FLOOX_BIND` changes that. This runs the latest release: set
   `FLOOX_IMAGE=ghcr.io/depau/floox:<version>` in `.env` to stay on one version.

2. **Create your account, with a password of at least 12 characters.**

   ```sh
   read -rs PASSWORD
   printf '%s\n' "$PASSWORD" | docker compose exec -T floox floox user add \
     --email you@example.org --name You --admin --password-stdin
   ```

## One container

The all-in-one image has the bundled sign-in inside, for hosts that run a single container with one
port and one data folder. It has no shell and needs no privileges:

```sh
read -rs FLOOX_BOOTSTRAP_ADMIN_PASSWORD && export FLOOX_BOOTSTRAP_ADMIN_PASSWORD
docker run -d --name floox --restart unless-stopped -p 127.0.0.1:8080:8080 \
  --read-only --tmpfs /tmp --cap-drop ALL --security-opt no-new-privileges \
  -v floox-data:/var/lib/floox \
  -e FLOOX_PUBLIC_URL=https://floox.example.org \
  -e FLOOX_BOOTSTRAP_ADMIN_EMAIL=you@example.org \
  -e FLOOX_BOOTSTRAP_ADMIN_PASSWORD \
  ghcr.io/depau/floox:aio
```

This creates your account at the first start, with a password of 12 to 72 characters. Changing these
variables later does nothing: change your password in Settings → Account.

- `aio` is the latest release, `<version>-aio` stays on one version, `nightly-aio` follows `main`.
- The data folder must belong to the user the container runs as: 65532, or another one set with
  `--user`.
- Large uploads and downloads pass through `/tmp`, which `--tmpfs` keeps in memory.
- To sign in with your own OIDC provider, use the regular image.

To move here from the Docker Compose setup, copy dex's database next to Floox's and use that volume:

```sh
docker compose down
docker run --rm -v compose_dex-data:/dex -v compose_floox-data:/floox busybox \
  sh -c 'cp /dex/dex.db /floox/ && chown 65532:65532 /floox/dex.db'
```

Then run the command above with `-v compose_floox-data:/var/lib/floox` and the same public URL. The
bootstrap variables aren't needed, because your accounts are already there.

## Kubernetes

1. **Install the Helm chart, with your address.**

   ```sh
   helm install floox oci://ghcr.io/depau/charts/floox --version <version> \
     --set publicUrl=https://floox.example.org
   ```

   This runs Floox on SQLite with the bundled sign-in, each on its own volume.

2. **Expose it with Gateway API or an Ingress.**

   Helm values for Gateway API:

   ```yaml
   httpRoute:
     enabled: true
     parentRefs: [{name: gateway, namespace: gateway, sectionName: https}]
     # hostnames default to publicUrl's host
   ```

   Helm values for an Ingress:

   ```yaml
   ingress:
     enabled: true
     className: nginx
     tls: true                    # uses the Secret <fullname>-tls
     # host defaults to publicUrl's host
   ```

3. **Create your account once the pods run, with a password of at least 12 characters.**

   ```sh
   read -rs PASSWORD
   printf '%s\n' "$PASSWORD" | kubectl exec -i deploy/floox -c app -- floox user add \
     --email you@example.org --name You --admin --password-stdin
   ```

Secrets, sidecars and nightly charts are in the [chart README](../deploy/helm/floox/README.md).

## After installing

1. Sign in on the web with your account.
2. Add a Store catalogue under Settings → Store catalogues: the Store starts empty. Project Gutenberg
   and a few others are one click away. [More about catalogues](store-catalogues.md)
3. Add other people under Settings → Users.
4. Read [Pairing](pairing.md), then choose Pair a tablet in Settings → Devices. It installs the Floox
   Companion app on the tablet, over USB or by download, and connects it.
