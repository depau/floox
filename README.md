<p align="center">
  <picture><source media="(prefers-color-scheme: dark)" srcset="docs/images/logo-dark.svg"><img src="docs/images/logo.svg" alt="Floox" height="96"></picture>
</p>

<p align="center"><b>A small, self-hosted server that BOOX tablets sync to instead of the Onyx cloud.</b><br>
Your notes, books and reading progress stay on your own server, and you can see them in the browser.</p>

<p align="center">
  <a href="https://github.com/depau/floox/releases/latest"><img src="https://img.shields.io/github/v/release/depau/floox?style=flat-square&label=release&labelColor=101014&color=5E5E5C" alt="Latest release"></a>
  <a href="https://github.com/depau/floox/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/depau/floox/ci.yml?branch=main&style=flat-square&label=CI&labelColor=101014" alt="CI status"></a>
  <a href="LICENSE"><img src="https://img.shields.io/github/license/depau/floox?style=flat-square&labelColor=101014&color=5E5E5C" alt="License: Apache-2.0"></a>
</p>

<p align="center">
  <a href="#quick-start">Quick start</a> ·
  <a href="docs/configuration.md">Configuration</a> ·
  <a href="deploy/helm/floox/README.md">Helm chart</a> ·
  <a href="companion/README.md">Companion app</a>
</p>

<picture><source media="(prefers-color-scheme: dark)" srcset="docs/images/library-dark.webp"><img src="docs/images/library.webp" alt="The Floox library in the browser: book covers with reading progress"></picture>

Floox plugs into what a homelab already runs, such as an OIDC provider or an OPDS library, but needs
none of it: Compose and the Helm chart bring their own sign-in.

## What it does

<table>
<tr>
<td width="50%" valign="top">
<picture><source media="(prefers-color-scheme: dark)" srcset="docs/images/note-dark.webp"><img src="docs/images/note.webp" alt="A handwritten notebook page in the browser"></picture>
<br><b>Notes</b><br>
They sync between tablets, with every page on the web and PDF export.
</td>
<td width="50%" valign="top">
<picture><source media="(prefers-color-scheme: dark)" srcset="docs/images/book-dark.webp"><img src="docs/images/book.webp" alt="A book page with reading progress and highlights"></picture>
<br><b>Books</b><br>
Upload them, and they sync with progress and highlights.
</td>
</tr>
<tr>
<td width="50%" valign="top">
<picture><source media="(prefers-color-scheme: dark)" srcset="docs/images/stats-dark.webp"><img src="docs/images/stats.webp" alt="Reading time per day, per tablet and per book"></picture>
<br><b>Reading statistics</b><br>
By week, month and year, and by tablet.
</td>
<td width="50%" valign="top">
<picture><source media="(prefers-color-scheme: dark)" srcset="docs/images/store-dark.webp"><img src="docs/images/store.webp" alt="The Store in the browser with books from Project Gutenberg"></picture>
<br><b>Store</b><br>
Filled from OPDS catalogues, such as Project Gutenberg or your own library.
</td>
</tr>
</table>

**On the tablet**, the Store opens in BOOX's own Store tab, and the small Floox Companion app
connects the tablet to your server:

<p align="center">
  <img src="docs/images/tablet-store.webp" alt="The Store on the tablet" width="40%">
  &nbsp;&nbsp;
  <img src="docs/images/companion.webp" alt="Floox Companion, asking for the server address and pairing code" width="40%">
</p>

### Features

| | | |
|---|---|:---:|
| **Notes** | Sync between tablets | ✓ |
| | Every page in the browser, and PDF export | ✓ |
| | Share by QR code, or send a copy to another user of the server | ✓ |
| **Books** | Upload in the browser | ✓ |
| | Progress, highlights and bookmarks | ✓ |
| | Reading statistics, and highlights as Markdown | ✓ |
| | Your own OPDS library, with progress synced back | ✓ |
| **Store** | Project Gutenberg and other OPDS catalogues | ✓ |
| **Tablet** | Note templates and screensavers | ✓ |
| | Translation with Bing or Google | ✓ |
| | BOOXDrop over Wi-Fi | ✓ |
| | BOOXDrop from anywhere (upload books to Floox instead) | – |
| | PushRead | – |

Tested with one BOOX Note Air 2 Plus on firmware 4.2. Other models with a similar firmware should
work, but nobody has tried yet: [reports are welcome](https://github.com/depau/floox/issues). The
tablet needs Android 11 or later.

Floox can't fetch a library from the Onyx cloud; a tablet uploads what it has.

> [!IMPORTANT]
> Before you pair, back up your notes on the tablet: Notes → ⋮ → Notes Settings → Backup and
> Restore.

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

Settings are environment variables, and the defaults work without any:

| | Default | Or |
|---|---|---|
| **[Database](docs/configuration.md#database)** | SQLite | PostgreSQL |
| **[Sign-in](docs/configuration.md#sign-in)** | Bundled, with passwords | Your own OIDC provider |
| **[Files](docs/configuration.md#file-storage)** | On disk | An S3-compatible bucket |
| **[Store catalogues](docs/configuration.md#store-catalogues-and-other-server-wide-settings)** | Added on the web | Set by the server |

[Troubleshooting](docs/configuration.md#troubleshooting) and
[moving from Aragonite Alexandria](docs/configuration.md#coming-from-aragonite-alexandria) are on the
same page.

## Backups and upgrades

Back up the database and the files: the `floox-data` volume, or your PostgreSQL database, S3 bucket
and `secret.key`. With the bundled dex, also `dex-data`. Losing `secret.key` signs everyone out and
loses stored passwords and API keys.

Database changes are applied at startup. Back up before upgrading. Versions follow
[SemVer](https://semver.org): only a new major version needs changes to your setup, and its release
notes say which.

## Credits

Floox is a reduced rebuild of
[Aragonite Alexandria Server](https://github.com/jdkruzr/AragoniteAlexandriaServer), and Floox
Companion learned from [PowerSync](https://github.com/jdkruzr/AragonitePowerSync), both by jdkruzr
under Apache-2.0. Floox is licensed under [Apache-2.0](LICENSE); see [NOTICE](NOTICE). Why it works
the way it does is in the [decisions](docs/decisions.md) and the original [plan](docs/plan.md).

Floox is not affiliated with Onyx International; BOOX is their trademark. The screenshots show made-up
data, with book covers from [Project Gutenberg](https://www.gutenberg.org) and one by
@ThePracticalDev.
