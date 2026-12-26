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
  <a href="docs/install.md">Install</a> ·
  <a href="docs/configuration.md">Configuration</a> ·
  <a href="deploy/helm/floox/README.md">Helm chart</a> ·
  <a href="companion/README.md">Companion app</a>
</p>

<picture><source media="(prefers-color-scheme: dark)" srcset="docs/images/library-dark.webp"><img src="docs/images/library.webp" alt="The Floox library in the browser: book covers with reading progress"></picture>

Floox plugs into what a homelab already runs, such as an OIDC provider or an OPDS library, but needs
none of it: Compose, the all-in-one image and the Helm chart bring their own sign-in.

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
connects the tablet to your server. It updates itself from your server, or through
[Obtainium](https://apps.obtainium.imranr.dev/redirect?r=obtainium://app/%7B%22id%22%3A%22eu.depau.floox.companion%22%2C%22url%22%3A%22https%3A%2F%2Fgithub.com%2Fdepau%2Ffloox%22%2C%22author%22%3A%22depau%22%2C%22name%22%3A%22Floox%20Companion%22%2C%22additionalSettings%22%3A%22%7B%5C%22includePrereleases%5C%22%3Afalse%2C%5C%22fallbackToOlderReleases%5C%22%3Atrue%2C%5C%22verifyLatestTag%5C%22%3Afalse%2C%5C%22sortMethodChoice%5C%22%3A%5C%22date%5C%22%2C%5C%22versionDetection%5C%22%3Atrue%2C%5C%22apkFilterRegEx%5C%22%3A%5C%22%5Efloox-companion%5C%5C%5C%5C.apk%24%5C%22%7D%22%7D):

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
| **Books** | Upload, download and move to shelves in the browser, also many at once | ✓ |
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

## Documentation

[Install](docs/install.md) Floox with Docker Compose, as a single container or with the
[Helm chart](deploy/helm/floox/README.md), then see [Configuration](docs/configuration.md) and
[Backups and upgrades](docs/backups-and-upgrades.md). [All pages](docs/README.md), also about using
Floox, are on the [website](https://depau.github.io/floox/docs/install.html) too.

## AI use

AI agents wrote most of the code, tests and documentation. The maintainer decided what Floox does,
made the main technical choices and tests it on his own tablet. Nobody has done an independent
security audit.

## Credits

Floox is a reduced rebuild of
[Aragonite Alexandria Server](https://github.com/jdkruzr/AragoniteAlexandriaServer), and Floox
Companion learned from [PowerSync](https://github.com/jdkruzr/AragonitePowerSync), both by jdkruzr
under Apache-2.0. Floox is licensed under [Apache-2.0](LICENSE); see [NOTICE](NOTICE). Why it works
the way it does is in the [decisions](docs/decisions.md) and the original [plan](docs/plan.md).

Floox is not affiliated with Onyx International; BOOX is their trademark. The screenshots show made-up
data, with book covers from [Project Gutenberg](https://www.gutenberg.org) and one by
@ThePracticalDev.
