# Floox decisions and plan

Decisions are dated. "Proposed" items are not decided until confirmed; when they are, move them
up with the date.

## Context (2026-12-20)

Alexandria Server works but is about 56k lines of Go: a slow web UI, single-user HTTP Basic
auth, and many features beyond sync. Measured causes of the slow UI are design, not language:
per-request admission with a migration checksum pass, bcrypt on every request, no static caching
or compression, notebook pages rasterised inside the HTML request, unindexed JSONB scans. The
code that makes BOOX sync work is about 10.5k lines (device facade, Sync Gateway journal, page
renderer) and is worth porting rather than rewriting.

The main use is books and notes sync, including reading progress. Floox should stay generic by
plugging into third-party components users already run.

## Decided

- **2026-12-20: name Floox; written in Go.** Rust would not fix the measured bottlenecks; the
  reusable core is Go.
- **2026-12-20: multi-user with OIDC-only web login.** No local passwords. Ship an IdP out of
  the box for people without one (which one: see Proposed).
- **2026-12-20: no Onyx account needed to set up a tablet.** With Alexandria, PowerSync needs one
  (see "Why PowerSync needed an Onyx account"). Floox setup must not require it.
- **2026-12-20: replace Couchbase Server and Sync Gateway** with Floox's own Couchbase Lite
  replication endpoint, in a second phase after the core runs (Sync Gateway serves as the
  reference meanwhile). Measured: about 500 MiB RAM and 34m CPU idle for Couchbase alone; one
  tablet's whole replicated data is 15 MB.
- **2026-12-20: cut the calendar, tasks and CalDAV server.** The tablet's calendar (kmail 32332)
  has a two-way CalDAV client; users point it at their own CalDAV server.
- **2026-12-20: cut most AI features** (server-side recognition, search by meaning, minutes,
  note actions). Keep one **OpenAI-compatible adapter** for the BOOX AI assistant API, which
  covers NeoReader AI reading, the dictionary's AI explanation, the assistant chat and meeting
  minutes on the tablet.
- **2026-12-20: Onyx pass-throughs are optional, per user, and off by default.** They apply to:
  - the Template Hub catalogue;
  - online dictionary lookup;
  - any other anonymous Onyx endpoint that proves useful.
- **2026-12-20: Template Hub.** Users upload their own templates, plus the optional Onyx
  pass-through.
- **2026-12-20: screensavers.** Users upload their own; Floox serves them.
- **2026-12-20: holiday data.** Implement (one endpoint).
- **2026-12-20: books through OPDS, progress through kosync.** Floox pushes reading progress
  from the tablet to the external library over the KOReader sync protocol.
- **2026-12-20: MCP only for agents managing the library** on the user's behalf. Keep it very
  small, or drop it if no compelling use case shows up (scope: see Proposed).
- **2026-12-20: delegate to external apps** where they exist (Grimmory or another OPDS server for
  books, Nextcloud for notes), shipping at most a basic built-in fallback and never requiring
  an external component.
- **2026-12-20: scope is what BOOX does out of the box**, implemented simply, plus the plugs to
  external apps. No Alexandria additions (search by meaning, recognition, minutes, note
  actions, tasks, Alexandria Client sync).
- **2026-12-20: implement reading statistics** (cross-device reading time and distribution).
- **2026-12-20: serve Floox's own help through Settings → FAQ.**
- **2026-12-21: MCP has no read/unread tool.** This narrows the 2026-12-20 scope below,
  following the decision that reading status is read-only.
- **2026-12-21: the Book page has no "On these tablets" section.** Which tablet downloaded a file
  never reaches the server (the synced `READER_LIBRARY` record is shared by every tablet).
- **2026-12-21: Account is both a Settings tab (last) and the account button's page.**
- **2026-12-21: busy pages load in two steps**, with skeletons. The Store renders its shell and a skeleton at
  once; `store.js` (a few lines, no framework) fetches the same server templates as an HTML
  fragment. `?full=1` renders synchronously without JS. OPDS responses are cached in memory for
  10 minutes. The tablet's Store stays synchronous (no JS, fewer e-ink refreshes).
- **2026-12-21: library files are already stored for later sharing**: de-duplicated files in a
  shared area with a table assigning them to users. That is the existing
  layout: `boox/<sha256>` blobs shared by all users, and the `objects` table mapping each user's
  tablet keys to a digest. Sharing later means new rows pointing at existing digests. Added the
  missing piece: an hourly sweep (`floox gc`) deletes blobs no user references, after a 1-hour
  grace period.
- **2026-12-21: account deletion.** Everyone can delete their own account and library from
  Account (type the email; dex also asks for the current password). Admins delete other users
  from Users. The last admin can't be deleted or demoted. One purge serves admin delete, self
  delete and `floox demo purge`; shared blobs are left to the GC.
- **2026-12-21: optional required OIDC claim** (`FLOOX_OIDC_REQUIRED_CLAIM`/`_VALUES`) gates
  every sign-in, like the admin claim.
- **2026-12-21: notebooks download as PDF**, with or without the background (vector, via
  PDFium); book annotations download as Markdown. Highlights aren't embedded into book PDFs:
  the synced highlight rectangles use an unknown coordinate space.
- **2026-12-21: S3-compatible storage**, `FLOOX_S3_*`, with `FLOOX_S3_DOWNLOADS=proxy|redirect`.
  Redirect sends browsers a 302 to a 15-minute presigned URL. Tablet endpoints always proxy: the
  BOOX apps' Aliyun OSS SDK builds its OkHttp client with redirects turned off, and PowerSync's
  `sameOrigin` rejects any other host.
- **2026-12-20: MCP scope:** read the library (books,
  shelves, reading status, notebooks and their page images); add a book from a URL or an
  upload; move between shelves; mark read or unread. The agent reads handwriting from page
  images with its own model.
- **2026-12-20: make the dictionary's translate feature work.**
  - How it works: ksync gets the engine list and keys from CLOUD_CONFIG message documents, and
    checks a quota with `userPowers/useinfo` before every translation. Against Alexandria the
    quota call fails, and a fresh tablet would also have no config documents.
  - Floox answers the quota calls (unlimited) and publishes CLOUD_CONFIG docs.
  - Bing works with the key built into the firmware. Google, Baidu and Volcengine take the
    user's own key, set per user.
  - The firmware calls the vendors directly; an OpenAI-backed translator is not possible without
    changing the app.
- **2026-12-20: bundled IdP is dex or dex-like, with users created by the admin.** No passkey-only
  provider in the box. Users who want more point Floox at their own OIDC provider.
- **2026-12-20: login design accepted** as described under "Login" below: Floox is a plain OIDC
  client, the only dex-specific code is the optional password page, and an issuer switch falls
  back to the verified email.
- **2026-12-20: the store is a web catalogue inside the Store's WebView** (see "Store: a web
  catalogue inside the Store"). The native download-and-adopt variant is not built.
- **2026-12-20: the web UI should look and feel like the e-reader**, taking getartcraft.com as
  the visual reference: paper background, black ink, thin rules, editorial type, no motion. See
  [plan](plan.md#web-ui).
- **2026-12-20: translation engines.** Bing by default; the tablet calls Bing directly with the key
  built into the firmware, and Floox only publishes the engine config. Google when an admin
  provides a key. No custom or local translation engines (the Baidu DNS-rewrite idea was
  dropped).

- **2026-12-21: storage.**
  - **bun ORM** with **SQLite (default) and PostgreSQL**, both run in CI. MySQL can be added on
    request, with CI.
  - The tablet's JSON documents are stored as text, with queried fields extracted into columns
    (see "ORM" below).
  - Files live in a local directory behind a small interface, so S3 can follow.
- **2026-12-21: licence Apache-2.0** (`LICENSE`, `NOTICE`), like Alexandria and PowerSync.
- **2026-12-21: web UI navigation mirrors the tablet launcher.** Separate Library (books) and Notes
  tabs. The catalogue is called **Store** in the web UI too. Rail icons look like the
  launcher's, redrawn as our own line icons; Onyx's assets are not copied.
- **2026-12-21: no numbering in breadcrumbs or section labels** ("Library", not "01 / Library").
- **2026-12-21: Settings is several pages:** Devices, Library sources, Templates, Screensavers,
  Dictionary & translation, Users (admin only).
- **2026-12-21: templates and screensavers get a browser** (grid, upload, preview, delete;
  screensavers also "send to tablets now"), not an on/off switch. The only switches are the
  per-user Onyx pass-throughs, off by default.
- **2026-12-21: translation engines are independent.** Bing (on by default) and Google (needs a
  key) can be enabled together: ksync builds the engine list from every CLOUD_CONFIG document,
  and the dictionary's translation screen offers a picker.
- **2026-12-21: pairing uses PowerSync.** The Devices page shows the server address and a pairing
  code to enter in PowerSync.
- **2026-12-21: companion auto-download is postponed.** Users tap the book in the Library.
- **2026-12-21: sign-in button says "Sign in"**, or "Sign in with {name}" only when the admin
  configured a provider display name.
- **2026-12-21: settings name the protocols users configure** (OPDS, kosync). The "no
  implementation details" copy rule does not apply to what a user has to set up.
- **2026-12-21: tablet uploads go to exactly one place per user**, because the tablet can't pick a
  destination: this server (the default) or one of the user's sources that accepts uploads.
- **2026-12-21: reading status is read-only and uses the tablet's terms:** Unread, Reading,
  Finished. The BOOX library filters by them (`filter_by_unread`, `filter_by_reading`,
  `filter_by_finish_read`); NeoReader computes them. Setting a status from the server
  (Alexandria's "marks") was an Alexandria addition and is dropped. The Books sort options follow
  the tablet's: name, author, time added, recently read, size.
- **2026-12-21: one navigation pattern.**
  - Books, Store books and notebooks open as full pages, with a breadcrumb at the top left.
  - Settings items (sources, catalogues, users) are edited in a side panel over their list.
  - The Books grid has no side panel.
- **2026-12-21: the Book page shows when reading started and total reading time** (read-only, from
  the tablets' statistics). Admins can grant or remove admin in Edit user.
- **2026-12-21: Reading statistics is a second view of Library** ("Books" / "Statistics"),
  using the tablet's labels (Today, This Week, This Month, daily averages) plus a breakdown by
  tablet.
- **2026-12-21: Help** is a page reached from the account menu, titled just "Help". Its articles
  are also what the tablet shows under Settings → Feedback → FAQ, through the kcb `faqs/*`
  endpoints.
- **2026-12-21: shelf filter** uses buttons up to eight shelves and a dropdown beyond that.
- **2026-12-21: Store results always name their source**, along with formats, year, language and
  series. The Store book page adds the rest of the OPDS metadata (publisher, subjects, size,
  ISBN, description) and "Also in" links when another source has the same book.
- **2026-12-21: no usernames, a display name per user.** People sign in with email.
  - The display name is shown in the account button and the Users list.
  - Bundled (dex) users: the name is set when the admin adds them, and the user can change it on
    the Account page, which also holds the password change.
  - External IdP: the name comes from the `name` claim, falling back to the part of the email
    before the @, and is read-only.
- **2026-12-21: with an external IdP, admin status can come from the IdP.**
  - Configured with `FLOOX_OIDC_ADMIN_CLAIM`, a claim name such as `groups` or `roles`, and
    `FLOOX_OIDC_ADMIN_VALUES`, a comma-separated list such as `floox-admins`.
  - When set, a user is admin if the claim contains one of the values, re-checked at every
    sign-in, and the web UI shows admin status read-only.
  - When unset, admins grant admin in the web UI.
  - The bundled dex has no groups for local users, so it always uses the web UI.
- **2026-12-21: colour is allowed but not required** in the web UI, since some tablets have colour
  e-ink. Pages shown on the tablet (the Store WebView) must stay fully legible on monochrome
  e-ink, so no meaning carried by colour alone.

- **2026-12-21: build plan choices** (approved with the build plan, 2026-12-21):
  - a Helm chart (`deploy/helm/floox`) next to the Docker Compose deployment, bundled dex
    optional;
  - `floox demo seed` and `floox demo purge` for synthetic demo data;
  - no MCP tool to mark a book read or unread. The 2026-12-20 MCP scope listed it; the
    2026-12-21 decision made reading status read-only (NeoReader computes it).

- **2026-12-21: go-blip pinned to its last Apache-2.0 commit.** `github.com/couchbase/go-blip`
  moved to the Business Source License on 2021-06-30. Floox's replicator pins
  `v0.0.0-20210617171055-3c4edeb16c47`; never upgrade it past that commit.

- **2026-12-21: dark mode:**
  - the "graphite" look: the light theme inverted, one near-black ground for toolbars and
    content alike, primary buttons light on dark. A "hybrid" (near-black toolbars and buttons
    over a softer content ground) was tried and dropped;
  - tablet pages (notebook pages and thumbnails, templates, screensavers) stay white with dark ink
    in every theme (`--color-sheet`, `--color-sheet-ink`);
  - each account picks System, Light or Dark on the Account page, stored on the account;
    System follows the browser's `prefers-color-scheme`. The tablet's Store stays on the eink
    theme.

- **2026-12-21: Helm chart on bjw-s common, secrets by reference only.**
  - built on the bjw-s common library, with Floox-specific typed values; no bjw-s values exposed;
  - secrets only as references to existing Secrets, never inline;
  - an HTTPRoute next to the Ingress;
  - with Postgres, S3 and a `secret.key` Secret, no PVC;
  - the bundled dex shares Floox's Postgres database when Floox uses Postgres, else sqlite3 on
    its own PVC, overridable by `dex.storage`;
  - the dex client secret comes from `dex.clientSecretRef`, or is generated once by the chart.

- **2026-12-25: a separate all-in-one image with dex inside.** For hosts that run one container with
  one port and one data folder, and for simpler self-hosting.
  - It is the regular image plus dex's official binary, Floox's dex theme and dex's licences: no
    shell, entrypoint script or gomplate. The regular image stays the default and doesn't change.
  - `floox serve` starts dex as a child process, on loopback only and without telemetry. When dex
    exits, Floox exits too and the container restarts; there is no supervisor.
  - `FLOOX_ALL_IN_ONE=true`, set in the image, switches it on. A variable instead of a command, so
    `docker exec … floox user` finds dex too.
  - The first admin comes from `FLOOX_BOOTSTRAP_ADMIN_EMAIL` and `FLOOX_BOOTSTRAP_ADMIN_PASSWORD`, which
    also work with Compose and the chart. There is no "create the admin" page: on a public host the
    first stranger would own the server.
  - Accepted cost: Floox and dex share a user and a data folder, so breaking into one gives the other,
    and a dex security fix needs a new Floox image.
- **2026-12-25: the separate dex container is distroless too** (dex's `-distroless` tag), in Compose and
  the chart. Compose's health check uses the image's gomplate, as there is no wget. Floox waits up to
  30 seconds for dex at startup.
- **2026-12-25: Renovate proposes dependency updates** weekly as pull requests, dex included. Nothing
  merges by itself.

## Proposed

### Two levels of sources (decided 2026-12-21)

- **Store catalogues (admin):** server-wide, browse-only OPDS catalogues shown in everyone's
  Store, such as Gutenberg, Standard Ebooks or Internet Archive. Usually no credentials.
  **Decided 2026-12-25:** Settings offers well-known catalogues in one click, only ones tested with
  Floox: Project Gutenberg, Wolne Lektury, Ebooks libres et gratuits, and Standard Ebooks, which
  needs a login. Open Library and the Internet Archive serve only OPDS 2.0; of those feeds the Store
  shows only books with a free file for a tablet. Both work when added by address but are not
  offered: Open Library is slow and 2 of 15 test searches failed, and the Internet Archive's lists
  are mostly scanned newspapers and documents. Standard Ebooks files linked by other catalogues are
  left out, because that site gives them out through a thank-you page and Floox doesn't skip it.
- **Library sources (per user):** the user's own libraries, such as a Grimmory instance, with
  their credentials. For each one the user can choose:
  - "Add every book to my Library";
  - "Show in the Store";
  - progress sync over kosync, with its own server URL and credentials (Grimmory's KOReader
    credentials are separate from its OPDS login).
- Each source is changed from its own edit page, reached from the list; the list itself has no
  toggles.

### ORM: bun, SQLite and PostgreSQL (decided 2026-12-21)

- **Bun** (`github.com/uptrace/bun`, BSD-2): SQL-first, with dialects for SQLite, PostgreSQL,
  MySQL and MSSQL, and migrations built in. GORM is heavier and does more behind your back. Ent's
  code generation is more machinery than this app needs.
- **Supported databases: SQLite (default) and PostgreSQL, both run in CI.** "Whatever the user
  wants" would hide breakage: upserts, JSON and locking differ per database, and only tested
  dialects are safe. MySQL can be added when someone asks, with CI for it.
- **Portable schema:** the tablet's JSON documents are stored as text, and the fields Floox
  queries (title, type, status, parent, fingerprint, path) are extracted into columns when a
  document arrives. Alexandria queried PostgreSQL JSONB directly instead; that does not port.

### No bundled CalDAV server

Bundling Radicale was considered. Proposed: don't. The tablet talks CalDAV
itself, so a bundled Radicale would only be a second CalDAV server to maintain.

### Notes to Nextcloud needs no Floox code

The Notes app already syncs and exports notes to WebDAV/Nextcloud (and Dropbox, OneDrive,
Notion, Readwise, Zotero), including an automatic PDF export on exit. Document it, build nothing.

### How the native BOOX library behaves (finding, 2026-12-20)

From PowerSync's notes on book-file sync (`docs/native-book-file-sync-static-20261009.md`) and
Alexandria's guide:

- The reading library (titles, shelves, progress, highlights, bookmarks) replicates to every
  tablet through `READER_LIBRARY`.
- A book's file follows only if it is in the cloud: uploaded from a tablet (**Upload source
  file**, or Bulk Management → Upload), or published by the server. Another tablet lists it as
  pending and downloads it when it is opened. Object key:
  `<uid>/reader/<documentId>/book/<file>`.
- Shop books and books from cloud-storage accounts are not eligible for file upload: that needs
  `fetchSource` 0 (local) and a path outside the shop folder. Shop books have `fetchSource` 4 and
  live in `/sdcard/Shop/`. WebDAV (Nextcloud) books have `fetchSource` 19 and live under
  `/sdcard/.ksync/NetDisk/WEBDAV/`.
- A record whose file is not in the cloud is still listed. The library shows **"No source
  file"**. Tapping it shows "The source file of this book has not been uploaded to ONYX Cloud.
  Please upload it first before downloading and opening it". A book whose cloud file exists
  starts downloading when tapped ("Start downloading").

### Library sources (replaces the earlier shop-only proposal)

The native flow for "a new or reset tablet shows my books" is cloud books in `READER_LIBRARY`,
not the shop. Shop downloads cannot become cloud books. So:

- **A library source** is an OPDS feed (a Grimmory shelf or magic shelf, a Calibre-Web or
  Kavita library) or Floox's own uploads. Floox publishes every book in it as a cloud book, so
  every tablet lists it.
- When a tablet opens a book, it fetches the OSS key. Floox streams the file from the source and
  keeps no copy of external books. **Changed 2026-12-21:** a book added from the Store is kept for
  a day in the blob storage, so the tablet doesn't wait for a slow source a second time. Books
  mirrored from a whole library source are still not copied. Downloads have no overall time limit;
  they stop when the source is silent for 2 minutes.
- Progress goes back to the source over kosync.
- Books uploaded from a tablet (Upload source file) go to Floox's own storage. Forwarding them
  to the external source (for example Grimmory's bookdrop) is optional and later.
- Existing offline library: run Bulk Management → Upload once on the tablet (native feature),
  or import the folder through the web UI.

### Store: browse what the library doesn't have, keep what you download

Goal (2026-12-20): the store browses external catalogues with content Floox does not already
have, and a download ends up in the Floox library or can be uploaded from the tablet. Two ways,
smallest first:

1. **"Add to library" from the web UI and MCP.** Browse or search a catalogue (the same OPDS
   adapters) in Floox's web UI. Adding a book makes Floox fetch it, store it and publish it as a
   cloud book, so every tablet lists it and downloads it when opened. No tablet-side tricks.
2. **The tablet's Store, with the download kept.** The Store's `downloadUrl` points at Floox,
   which streams the file to the tablet and stores a copy at the same time. The tablet files it
   as a shop book (`fetchSource` 4, `/sdcard/Shop/`), which it will never upload. When that
   record replicates, Floox rewrites it into a cloud book that points at the stored copy,
   keeping its progress. Alexandria already does this rewrite for WebDAV books
   (`fetchSource` 19); a shop book is the same operation with a different source. Risks to test
   on a device first:
   - whether the tablet re-creates a shop entry beside the rewritten record when it rescans
     `/sdcard/Shop/`, as it does when a WebDAV book is opened again from the WebDAV view;
   - whether it downloads the cloud copy a second time.

Recommendation: build (1) with the library sources, then add (2) only if a device test shows the
rewrite holds without duplicates. Making the tablet itself upload a shop book is not possible:
the eligibility rule is in the firmware.

**Better variant of (2), found 2026-12-20: let ksync adopt the shop copy.**
- When ksync pulls a library record whose file isn't present, it looks for a local book
  with the same fingerprint (`hashTag`). It searches every library entry under `/sdcard`,
  including `/sdcard/Shop`. If it finds one, it copies that file into its own synced book path
  (`.ksync/<uid>/reader/<doc>/book/…`) and marks the record as synced, with no download. MD5
  matching applies to records with `fetchSource` 0 outside the shop folder, which is what a
  published cloud book is, and needs enough free space.
- So when the Store download passes through Floox, Floox stores the file and publishes it as an
  ordinary cloud book with the same fingerprint, as Alexandria's upload already does
  (`bookFingerprint`, `book_upload.go`). On the next pull the tablet adopts its own shop copy: the
  book is in the main library, synced, and shows on every tablet. No record rewriting, no second
  download.
- What remains: the original shop entry and its file stay. That is a duplicate entry, and the file
  is on disk twice. Hiding the shop entry from the server (setting its record's `status` to
  removed) needs a device test first, because shop books bypass the recycle bin and may be
  deleted outright.
- **Tested on a Note Air 2 Plus, 2026-12-20: adoption works; the duplicate is real.**
  - Setup: a synthetic EPUB with a shop-style name was put at
    `/sdcard/Shop/FlooxAdoptionTest90001.epub` and opened once (local row, `fetchSource` 0).
    The identical file was then uploaded to the server.
  - Within a second the file appeared at `.ksync/<uid>/reader/<doc>/book/<doc>.epub`, MD5
    identical to the shop file, and ksync created the book-file record already done
    (`syncStatus` 0). With no local copy it would have been 4, pending download, and nothing was
    downloaded.
  - The library gained three entries: both test books plus the adopted cloud entry, so the
    shop-side entry stayed as a duplicate.
  - A first attempt with a non-shop name (`floox-adoption-test.epub`) showed the path rule
    instead: the tablet uploaded it as an ordinary book.

### Store UI (finding, 2026-12-20)

The international Store is native Android UI in the launcher. It is not an HTML page.

- **Book detail** has one main button: "Full Edition Download". It asks Floox for the file
  (`books/{bookid}/download`, with the account token), downloads it into `/sdcard/Shop/`, then
  turns into "Read Now".
- There is no visible "Add to my library" action.
- The file name in `/sdcard/Shop/` is sanitised, so a download can't be placed elsewhere.
- What makes a file a "shop book" is only a path rule.
  For the Onyx Store the rule is: under `/sdcard/Shop/`, an EPUB, and a base name ending in
  digits (`^(?=.*\D).*\d+$`), because the Store names files `<name><numeric id>.<format>`.
  Tested 2026-12-20: a synthetic `floox-adoption-test.epub` placed in `/sdcard/Shop/` was an
  ordinary local book (`fetchSource` 0). **Upload source file** sent it to the server (ksync
  record type 20). The Store's download-info call takes a numeric book ID, so real Store EPUBs
  always match the rule. PDFs in `/sdcard/Shop/` never do.
- **Banners can open any URL in an in-app WebView**, with JavaScript, DOM storage and cookies
  enabled. Banners come from `modules/withBanner`.
- Every Store request carries the device's `mac` header. Floox
  already binds that to an enrolled device, so the Store's JSON can be per user, and a banner link
  can carry a short-lived signed token for that device.

### Store: a web catalogue inside the Store (decided 2026-12-20; supersedes the native options above)

The idea: "add to library" without downloading on the tablet; the user then taps the book
in the Library tab, which downloads it as a normal cloud book. This works with no native
tricks:

- Floox's Store answer is mostly a banner, "Browse catalogues", linking to Floox's own web
  catalogue page with a per-device signed token.
- The page runs in the Store's WebView. It browses and searches the OPDS sources, and its "Add to
  library" button makes Floox fetch, store and publish the book as a cloud book.
- The user downloads it from the Library tab ("Start downloading"). No shop copy, no duplicate
  entry, no adoption.
- The page is the same catalogue the web UI and MCP need anyway, styled for e-ink.
- To verify on the device: the WebView behaviour with a Floox page, and whether a new cloud book
  shows up promptly in the Library without a manual sync.

The native variants above (download then adopt, or rewrite the shop record) stay as fallbacks.

### Getting the book onto the tablet without a tap (finding, 2026-12-20)

- **New cloud books appear on their own.** In the adoption test, the server's publish woke the
  tablet through the message channel, and the Library count updated within seconds with no
  manual sync.
- **Downloading needs a tap.** A new cloud book with no local file becomes "pending download"
  (`syncStatus` 4). Downloads start only from user actions: opening the book or exporting it.
  Both go through ksync's `downloadReaderBook`, binder transaction 13 on ksync 32128. No message
  type triggers a download.
- **The Store WebView has no hooks:** no JavaScript interface, every link loads inside the
  WebView, and `intent:` or custom schemes go nowhere.
- **Auto-download needs an app on the tablet.** PowerSync already calls ksync binder
  transactions (65, 80, 81). A companion could call transaction 13 for books Floox marks as
  "added from the catalogue", for example after polling Floox or receiving a message. This
  needs a companion app (see "Floox Companion") and is optional: tapping the book in the
  Library works without it.

### Send2BOOX: not needed (finding, 2026-12-20)

- Server-to-tablet pushes are MESSAGE documents (`msgType` 2). This launcher handles
  `push_screensaver` (downloads an image from a URL, so user-uploaded screensavers can be
  pushed), `system_message`, `sync_data`, `revoke_msg` and account messages. It has no handler
  for a plain pushed file (`digital_content`). Only the China JD shop variant and the
  parental-control variant are handled.
- The international Send2BOOX file transfer is **BOOXDrop**: the tablet runs a Wi-Fi transfer
  page for a PC or phone on the same network and saves files in `/sdcard/Push`. It needs no
  cloud.
- Remote delivery of books is covered by publishing into `READER_LIBRARY`.

### Sharing (decided 2026-12-22)

- BOOX's shared note groups are switched off inside current firmware, and no server setting enables
  them, so Floox doesn't implement them.
- **QR code sharing** works like BOOX's: anyone with the link can download that one file for 24
  hours. Links can be ended earlier on the Account page.
- **Send to…** gives another user of the server a copy, straight away and without accepting it
  first. The sender picks them from the list of users. Books go to their Library; notebooks go there
  as a PDF or to their Notes as an editable copy.
- An editable copy keeps the notebook's ID, because its files name it, so nobody can get the same
  notebook twice. Its link to a book or day, group and custom cover stay with the sender, like its
  folder, favourite mark and tags. "Sent by" shows on the web only: tablets drop fields they don't
  know. Tried on a real tablet on 2026-12-22 with a throwaway notebook: the copy arrives with its
  ink, and editing it leaves the sender's notebook as it was. QR codes work there too, as PDF and
  as BOOX's `.note` file.
- Ending a QR link stops downloads at once; the file goes when it is a day old. Unpairing a tablet
  doesn't end the links it made.
- Sending a Store or source book stores a permanent copy for the recipient. This is an exception to
  "Floox keeps no copy of external books".
- No live or two-way shared notebooks: Notes has no read-only mode, and a member could erase the
  owner's ink.

### Account changes from the tablet (decided 2026-12-22)

- Nickname and email changes are refused: the name is always "Floox" and an admin manages emails.
- Deleting the account from the tablet is refused too, because BOOX then wipes the local notes.
- Not implemented: PushRead, BOOXDrop's cloud push, sending by email.
- Own translation with Mozilla's models was measured and works inside Floox, at up to 600 MB of
  memory. Not built for now.

### Destructive actions (decided 2026-12-22)

- Every action must be undoable or ask first, on the web and in the app. The question names the
  thing and says what is lost. On the web, `data-confirm` on the submit button does it. Deleting a
  whole account needs its email typed.
- The app also asks before replacing a pairing with another server or user, over USB too. Pairing
  again with the same account doesn't ask.

### Settings from the environment (decided 2026-12-21)

- Store catalogues and a server-wide Google Translate key can come from the environment or the
  chart. Catalogues are named, not numbered, because books remember where they came from. They are
  locked in the UI and never become catalogue rows, but the Store's cache keeps links from their
  feeds, like for any catalogue. A user's own Google key wins over the server's. **Changed
  2026-12-22:** with a server key, Google is on for everyone who didn't turn it off.
- A mistake in these variables stops Floox at startup, naming the variable but not its value.
- Library sources, kosync and the Onyx options stay per user.

### Notes cloud backup

Recommended yes: native, cheap (4 metadata endpoints; the zip already arrives through OSS), and
a point-in-time snapshot is a different safety net from live note sync.

**Finding 2026-12-22:** current BOOX firmware (Notes 4.x) can only make local backups. It still
lists and restores cloud backups made by older firmware, so nothing new reaches Floox this way.

**Decided 2026-12-21:** Settings → Devices lists the backups with download and delete; creating and
restoring stay on the tablet. Floox keeps the last 3 per tablet, which is what the tablet's own
backup screen promises. Backups of tablets that are no longer paired stay listed, since a
replacement tablet cannot see them.

### Progress, both ways

- Tablet to library: NeoReader's percentage and finished state, sent over kosync. Works for
  every format. **Decided 2026-12-25:** for PDF, CBZ and CBR the position is the page number, which
  is what Grimmory and BookOrbit expect. Other formats send the percentage as the position too.
- Checked 2026-12-25 against Grimmory 3.7.0 and BookOrbit 3.13.0. Both match a book by the hash of
  its file, so only books that came from that source sync. When the server doesn't know the hash,
  Floox reads the file again once: Grimmory can write edited metadata into it.
- Library to tablet: works only for PDF and comics. NeoReader recomputes reflowable positions
  and status itself (Alexandria `docs/current-state.md`, reading marks). Do not promise EPUB.

### Login: Floox is a plain OIDC client; dex is only the default

- **Authentication** is the IdP's job; **authorisation** is Floox's. Floox keeps a user list
  (email, admin flag). **Changed 2026-12-21:** with an external IdP, everyone it lets in gets an
  account at their first sign-in; the required claim is the way to restrict that. With the bundled
  dex, an admin still adds each user.
- **Accounts can't be taken over by email.** Joining an existing account needs a verified email,
  and is refused while another identity of the same IdP uses it. Someone re-created in the IdP is
  a new identity: an admin releases the old one by changing the account's email in Users.
- **Bundled dex** with its password database. When the configured issuer is the bundled dex,
  Floox's "add user" form also sets the password through dex's gRPC API (`CreatePassword`,
  `UpdatePassword`, `DeletePassword`). That is the only dex-specific code. It is switched off,
  and the page says "manage users in your IdP", for any other issuer.
- **Switching IdP** means changing the issuer URL, client ID and secret. At login Floox looks the
  account up by `(issuer, sub)`. If there is no match, it falls back to the user with the same
  verified email (`email_verified` true) and stores the new `(issuer, sub)`. No admin step and
  no migration command. This trusts the configured IdP's verified emails, which is reasonable
  because the admin chose that IdP.
- **Not dex in front of everything:** chaining dex to an external IdP keeps dex running forever.
  It doesn't avoid re-linking either, because dex's `sub` changes with the connector.

Machine clients do not use OIDC:
- tablets keep enrollment codes made in the web UI;
- MCP clients register dynamically (DCR), which most IdPs do not support, so Floox keeps its
  own small OAuth server for MCP, with the consent page behind the OIDC login;
- other clients get revocable tokens made in the web UI.

### Real-tablet test (finding, 2026-12-21)

Note Air 2 Plus, ksync 32128, paired through PowerSync.

- **Works end to end:** sign-in and sync; web upload and Store add appear in the Library within
  seconds and download and open on a tap; reading progress syncs (`progress` `16/10000` shows as
  0%); a notebook written on the tablet renders on the web with its template; Floox templates
  download from the notes app's Template Hub into the Downloaded tab; "Send to tablets now"
  installs the screensaver; Bing translation (picked in the dictionary's engine list).
- **Server fixes found on the device:** `/api/v2` prefix; SQLite `_txlock=immediate`;
  commit and MESSAGE documents on publish, with `clusterLang` `powersync_<uid16>`; Store books in
  the OSS listing; book objects named `book/<docId>.<ext>` (ksync matches and downloads only that
  name); `Content-MD5` on streamed Store books (ksync deletes a file whose MD5 differs);
  screensaver title with an extension and presigned OSS GET; Template Hub reads the bearer from
  the notes app's `window.native` bridge; a cached Store banner link reopens the live session;
  noreply `proposeChanges`; every tablet request, OSS included, logged at debug level.
- **Still open:**
  - the dictionary's default "ONYX" engine calls `service/translateViaStream`, which Floox
    answers 501 ("error connecting to the server"); Bing in the same list works. **Decided
    2026-12-21:** answer it later with a Mozilla translation model (Firefox Translations /
    Bergamot) behind Floox; not now;
  - **2026-12-22:** tablets now read the engine list Floox sends (it has to be encoded), so they
    offer Bing and Google and no longer the "ONYX" engine that Floox can't serve yet;
  - after a "Restart Library sync" in PowerSync, or a server restart, the continuous MESSAGE
    replicator sometimes stays down until the tablet's network changes; pushes wait until then.
- **Tablet-side workarounds needed with PowerSync** (reversible):
  `device_config package_manager_service package_query_filtering_enabled false` (PowerSync's
  manifest lacks `<package android:name="com.onyx.kreader"/>`); the BOOX freezer keeps disabling
  PowerSync (`pm enable dev.aragonite.powersync.client`).

### Floox Companion (decided 2026-12-21)

- **A slim new app replaces PowerSync for pairing**: package `eu.depau.floox.companion`,
  named "Floox Companion", with a nicer e-ink UI (the BOOX SDK is optional, for proper display).
  It is a separate install from PowerSync, so a tablet must be paired again. PowerSync's code is a
  reference (Apache-2.0).
- **Two pairing paths, download first:**
  1. the tablet downloads the app from Floox, which opens it with the server address and
     pairing code filled in;
  2. a Floox page in a Chromium browser on a computer, over WebUSB (ADB): explains how to
     enable USB debugging, installs the app, passes address and code, and applies the BOOX
     fixes (freezer, battery). ADB is for setup and repairs only.
- **2026-12-21, follow-ups:**
  - a tablet already signed in to an Onyx account keeps its account ID: Floox adopts it when
    the user has none yet, so existing notebooks stay in the library;
  - the BOOX freezer: setup asks the user to exempt the app in the BOOX freeze settings, and the
    app warns while it is frozen; Floox never turns auto-freeze off device-wide;
  - `http://` server addresses are accepted, with a warning;
  - debug signing for now; the release key is decided before the first public release;
  - UI mockups on the design canvas first (Pair, Paired, Needs attention), in the e-ink style of
    the Store banners; the app lives in `companion/` in this repository so Floox serves the
    matching APK.
- **2026-12-21, after the mockups (approved):**
  - unpair removes Floox's server entry, plus PowerSync or Alexandria leftovers only where they
    would get in the way; other servers' entries stay;
  - ADB setup shows its warnings on the web page beforehand and pairs straight away, without
    showing or confirming the code; the tablet only asks to confirm switching away from an Onyx
    account when one is signed in. Other apps must not be able to trigger that path;
  - the app keeps its saved pairing encrypted with the Android Keystore;
  - unfreezing on BOOX: Apps tab of the Home screen, snowflake icon at the top right.
- **2026-12-21, ADB setup and serving the app:**
  - ADB setup grants every permission the app needs and unfreezes it when the tablet allows it;
    otherwise it shows the snowflake steps;
  - Floox does not host the APK: it fetches it from the GitHub release matching the server's
    version (the `nightly` pre-release on nightly images) and serves it at `/companion.apk`. When
    that file is missing, or the version is unknown, it uses the latest release instead, so the
    app must stay compatible with older servers. (Revised the same day: a redirect first, then a
    proxy, so a missing release can fall back.)
- **2026-12-21, pairing pages and releases:**
  - the USB path is offered wherever the browser has WebUSB, phones included; the button is
    disabled only when WebUSB is missing (feature check, not a browser list);
  - BOOX tablets have no browser, so the on-tablet path first asks the user to install one
    (e.g. from Google Play);
  - the companion's version is shown only when the server knows it;
  - links use `releases/latest/download/…`, so no GitHub API calls;
  - the other device is never assumed to be a phone ("from this device"); the "already have the
    app? type this code" hint is shown on that device's page, not on the tablet, whose link
    already carries the code;
  - the app's release key exists and is stored as repository secrets for CI;
  - CI builds the app; the release flow follows the same pattern as the owner's other app
    (nightly from `main`, tagged releases). The nightly Docker image points at the nightly app,
    chosen at build time;
  - tagged releases also publish the Helm chart as an OCI artifact on ghcr.io, versioned like the
    app. **Approved 2026-12-21:** `main` publishes a nightly chart too, `0.0.0-nightly.<commits>`,
    which runs the nightly image and sorts below every release.
- **2026-12-22, versions:** SemVer instead of dates, starting at `1.0.0`: `vX.Y.Z` tags, one version
  for the image, the app and the chart. A major version is one whose upgrade needs changes to the
  setup (settings, chart values, manual steps). Nightlies of the app are `0.0.0-nightly.<commits>`
  too. Android orders the app by its versionCode, the number of commits on `main` (it was the
  commit time). Nightlies from before this have higher codes and must be uninstalled first.
- **2026-12-23, lists and catalogues:**
  - every list has page numbers with the first and last page; beyond seven pages also "Go to
    page". The Store links only the pages found so far: catalogues don't say how many there are,
    and a far page needs all the ones before it;
  - "All sources" lets the catalogues take turns;
  - browsing stays on a catalogue's host. A catalogue whose sections live on another host shows
    only what is on its own.
- **2026-12-23, Onyx Template Hub pass-through:** the Hub page lists Onyx's public templates (15)
  after the user's own. Onyx's newer hub lists more, but answers their downloads only for an Onyx
  account, which a paired tablet doesn't have; Floox would need the user's Onyx login.
- **2026-12-21, findings while building the pairing pages:**
  - browsers offer WebUSB only over HTTPS (or on localhost), so an `http://` server can pair only
    on the tablet, and the USB page says so;
  - the app asks about leaving Onyx before it redeems the code, so the USB page shows "confirm on
    the tablet" when the code stays unused for a few seconds;
- **2026-12-21, first pairing of a real tablet with the companion:**
  - BOOX shows only the notes of the signed-in account, so pairing under a new account ID hides
    the tablet's notes. **Pairing must never do that without asking:** the app offers Floox the ID
    of the account the tablet's notebooks belong to, even when nobody is signed in, and Floox
    adopts it when the user has none yet. **Extended 2026-12-22:** an account can have an ID before
    its first tablet, for example from adding a book on the web. While no other tablet is paired,
    Floox moves the whole library to the tablet's ID. When another tablet already uses the account,
    the app stops before changing anything and asks whether to hide the notes. **Extended
    2026-12-22:** it can also move them to the Floox account, on the tablet: the app marks them as
    notes made while signed out, and BOOX takes those over at the next sign-in. Unpairing gives
    them back to the account they came from. The first tablet still uses the server-side move,
    which leaves its notes alone;
  - BOOX freezes every new app, so the notices say it *will* freeze it. Android blocks an app from
    leaving the freeze list by itself; the USB setup does it through ADB, for good. After pairing
    on the tablet, the app still shows the snowflake steps;
  - the move was tried on a real tablet on 2026-12-22 with a throwaway notebook: ask, move,
    upload, confirm, and back again on unpairing. Notes that belong to another user of the same
    server are never offered for moving;
  - BOOX turns note sync off at every sign-in, so after pairing the app asks the Notes app to
    upload, like its Sync button;
  - switching accounts several times within seconds can hang BOOX's sync service until the tablet
    restarts;
  - a tablet that pairs again replaces its earlier entry, keeping its name and reading history;
  - the USB setup upgrades an older app and keeps a newer one, since the app works with older
    servers. An app with another signature is only replaced after asking: uninstalling it forgets
    the server the tablet used before.

### Optional, small, later

- Answer the privacy and agreement update checks with a fixed timestamp.

## Why PowerSync needed an Onyx account (finding, 2026-12-20)

PowerSync always sends `preserveNativeIdentity: true` at enrollment (`ServerClient.redeem`), with
an empty `nativeUid` when no account is signed in. Alexandria refuses that combination with 409
`native_identity_required` while the library has no bound UID yet (`internal/boox/service.go`,
enroll). So the first tablet of a new library must be signed in to an Onyx account. A signed-out
tablet joins fine once the library has a UID, which is the case the PowerSync docs recorded on
the Palma.

Floox fix, server-side only: when no UID is supplied, generate one, whatever the flag says.
PowerSync then signs the tablet in with the server-issued account through ksync `loginOnyx`
(transaction 65, the same on this tablet's ksync 32128). The generated-UID path (`ps_<library>`
in Alexandria) has never run against a real first tablet, so it needs a device qualification.

## Website and license (decided 2026-12-25)

- The website, https://depau.github.io/floox/, has a static home page in `site/` that only presents
  Floox. Its docs are rendered from the Markdown in `docs/` by `go run ./scripts/site`, so they are
  written once; `docs/README.md` sets which pages and their order. They are split into using and
  running Floox. The usage docs cover what is involved or surprising because of the tablet, not what
  the app already makes obvious.
- The website is published from release tags, because `main` documents unreleased features.
- Floox stays under Apache-2.0. AGPL was considered and not chosen.

## Books on the web (decided 2026-12-26)

- **The book page** has a File row and a Shelf row under the title. The shelf is plain text with a
  Change button, and "Send to…" is a button; both open a dialog. No always-open dropdowns. The top bar
  keeps "Library / title".
- **A book whose file Floox lacks says "No source file"** and offers Add file, instead of hiding the
  download. Floox accepts only the file with the book's fingerprint. For a PDF it first cuts off what
  the tablet appended to it: notes saved into a PDF don't change the fingerprint BOOX keeps.
- **Adding a file never rewrites the book's record**, only a commit point: the tablet's progress can be
  newer than the server's, and a rewrite would push the old one back.
- **Bulk actions on the Library page** are in a select mode, so the grid shows no checkboxes otherwise:
  download, download annotations, move to shelf, send, remove. "Select all" follows the filter.
- **Removing books has Undo instead of a question.** Undo restores what was removed between two
  times, so nothing is stored for it.
- **Tablets that synced with another server before** (finding): ksync keeps "uploaded" per account in its
  own database (`KReaderRecordDatabase`, record type 20), never checks it against the server, and refuses
  to upload such a book again. Floox adopts the account of an Alexandria or Onyx tablet, so the marks
  survive the move. Deleting such a book on the tablet erases the file, as BOOX counts on the cloud copy.
  Floox Companion therefore uploads the missing files itself, after asking, with the file access it
  already has. Clearing the marks would need root.
- **Catalogue addresses never reach the log**, only their host: some hold a key in the query or the path.

## Reading positions and statistics from Floox Companion (decided 2026-12-26)

- **Finding: BOOX loses positions when a tablet sleeps.** On waking, the reader takes the current page as
  the synced one (`CheckPullPointAction`), so closing the book finds nothing to send. The library
  sync (`SYNC_*_LIBRARY_TREE`) then sends the new `lastAccess` and `updatedAt` with the old `progress`
  and `extraAttributes`. "Sync all" sends nothing either. Floox can't tell from what it receives.
- **The companion asks BOOX for a full sync of such books**, in the background every 15 minutes and on
  opening. It uses the reader's exported sync service, so no root and no record written by Floox.
- **Running in the background needs one BOOX setting.** BOOX force-stops an app five minutes after the user
  leaves it, which cancels its jobs. The user sets Optimize → Others → "Stay active in the background" to
  Unlimited, and the companion shows how while the limit is on. Setting it over USB when pairing was
  tried: the service accepts the call and keeps the old value.
- **Only this tablet's reading log proves that it read a book last.** A library pull copies another
  tablet's `lastAccess` but keeps the local `progress`, so comparing times alone would push an old
  position over a newer one.
- **Statistics come from the companion too.** BOOX syncs them only when the cluster's region is China.
  Floox doesn't claim that region: it would send translation, handwriting and speech to Chinese
  services. There is therefore no sync setting to explain, only a notice on the empty Statistics page.
- **Another Floox user of the same tablet starts with an empty history.** The log doesn't tell Floox
  users apart, as all sign in with the same numeric BOOX account ID.

## Updating Floox Companion (decided 2026-12-26)

- **The app updates itself from its Floox server**, after the user confirms. One notification per version
  and an Update button on the status page. No silent updates: Android 11 doesn't allow them, and a bad one
  would stop syncing unseen.
- **The server names the version its tablets need**, so a tablet is asked only after its server was updated,
  and only when the app itself changed. Tablets never contact GitHub.
- **Pairing over USB also grants the permission to install**, as it does file access.
- Obtainium is documented as an alternative, with a link that adds the app.

## Open questions

1. **Answered 2026-12-21: a Floox companion app or PowerSync changes** (a `shopBookUrl` pointing
   at Floox, new models): Floox Companion, see above.
2. Licence for Floox. Ported Alexandria code is Apache-2.0 and keeps its notices.
3. **2026-12-21, answered 2026-12-21: email of an existing bundled (dex) user.** Migrate
   the user to a new dex entry. Dex's gRPC API cannot change a password entry's email and does
   not return the hash, so the admin sets a new password with the new email; Floox creates the
   new dex entry with the same dex user ID (same OIDC subject) and deletes the old one.
4. **2026-12-21: notebook pages over an imported PDF render on plain paper.** Alexandria drew the
   PDF under the ink by running poppler's `pdftoppm`; Floox's renderer leaves that external
   program out. Wanted (2026-12-21). Done 2026-12-21 with PDFium
   compiled to WebAssembly (go-pdfium on wazero): no cgo, the static image stays, +11 MB binary,
   ~31 MB resident once the first PDF page is rendered, ~45 ms per page on ingest.
5. **2026-12-21, answered 2026-12-21: PowerSync pairs only with an HTTPS server.** Its
   `SafeURL.base` and `sameOrigin` reject `http://` addresses, so Floox must be served over
   HTTPS with a certificate the tablet trusts (a reverse proxy, or `tailscale serve` for a
   private test instance).
6. **2026-12-21: tablet uploads go only to this server for now.** Grimmory's upload API is
   BookDrop, `POST /api/v1/files/upload/bookdrop` (multipart `file`), authorised by a JWT from
   `POST /api/v1/auth/login` (`{"username","password"}`). Grimmory's OPDS credentials are
   separate OPDS-only accounts and cannot upload. Option: an optional Grimmory account username
   and password per source (stored sealed), with Floox logging in for each upload. Maybe later
   (2026-12-21). "Tablet uploads go to" lists only "This server"; the list is built
   from data, so upload-capable sources can be added later.

## References

- [Aragonite Alexandria Server](https://github.com/jdkruzr/AragoniteAlexandriaServer): device facade `internal/boox/{service,oss,proxy,session,channels,config}.go`,
  journal `internal/boox/journal.go`, renderer `internal/booxpage`.
- [PowerSync](https://github.com/jdkruzr/AragonitePowerSync): `client/src/main/java/dev/aragonite/powersync/client/TransitionController.java`
  (enroll and connect), `NativeBridge.java` (ksync binder calls).
