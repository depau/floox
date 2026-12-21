# Floox implementation plan

Drafted 2026-12-20. Decisions live in [decisions.md](decisions.md); this file is the build order.
Items marked **open** need an answer before the milestone that depends on them starts.

## Shape

One Go binary, server-rendered HTML, a single CSS file and almost no JavaScript.

```mermaid
flowchart LR
  T[BOOX tablet] -- account API · OSS files · BLIP --> F[Floox]
  T -- Store JSON · catalogue WebView --> F
  B[Browser] -- OIDC session --> F
  M[MCP client] -- OAuth token --> F
  F -- OIDC --> I[dex or your IdP]
  F -- OPDS · kosync --> S[Grimmory / OPDS sources]
  F --> D[(database)]
  F --> O[(blob store)]
```

- **Multi-user from the first migration:** every table carries `user_id`. A tablet maps to a user
  through its device record (enrollment code, then device token or MAC). One replication
  database serves every user, separated by channels (`<uid>`, `<uid>-<dbId>`).
- **Storage (decided 2026-12-21):**
  - SQLite (WAL) by default, through the bun ORM so PostgreSQL also works; both run in CI.
  - Queried fields of the tablet's JSON documents are extracted into columns when a document
    arrives.
  - Files go in a local directory behind a small interface, so S3 can follow.
- **Licence (decided 2026-12-21):** Apache-2.0. Ported files keep their notices.

## Reuse from Alexandria

Port by copying and trimming, not by importing (Alexandria's `library` runtime is the source of
the per-request overhead).

| Floox package | From Alexandria | Change on the way |
|---|---|---|
| `device` (account API, enrollment, OSS, sessions, channels, BLIP sync endpoint) | `internal/boox/{service,oss,proxy,session,channels,config,identity,core_features}.go` | per-user lookups; generate the native UID when none is sent (the PowerSync fix) |
| `journal` (changes feed into projections, publication) | `internal/boox/{journal,publication}.go` | per-user; publication is what library sources and uploads use |
| `page` (notebook renderer) | `internal/booxpage` | render once on ingest and cache; draw a stroke as one path, not per segment |
| `books` (upload, fingerprint, cloud book records) | `internal/boox/book_upload.go`, `book_adopt.go` | drop the WebDAV and import paths |

Everything else in Alexandria is not ported.

## Web UI

- **Look:** the e-reader's.
  - Paper background, black ink, hairline rules, editorial type; getartcraft.com is the visual
    reference.
  - No shadows or motion, large tap targets, nothing that needs hover.
  - Colour is allowed but not required.
  - Pages shown on the tablet must read well on monochrome e-ink.
- **Navigation:** like the tablet launcher: Library, Notes, Store, Settings, with icons in the
  launcher's style, drawn by us.
- **Mockups** (all frames are drafts). Templates follow the mockups. They hold:
  - tokens: paper `#F2F1EE`, ink
    `#101014`, rules `#CECDCA`, plus a pure black-on-white `eink` theme for the tablet and a
    `dark` theme (see "dark mode" in `decisions.md`);
  - fonts: Archivo, Inter, Instrument Serif, Geist Mono;
  - shared components, plus a style guide with the copy and navigation rules;
  - frames:
    - sign-in;
    - Library: Books, Book page and Statistics;
    - Notes and the notebook viewer;
    - Store: catalogue and book page, on desktop and tablet;
    - Settings pages with side-panel editors;
    - Account; Help;
    - mobile versions of the main pages.
- **Tablet WebView size:** the Note Air 2 Plus is 1404×1872 at density 240 (pixel ratio 1.5), so
  the Store WebView is about 936×1248 CSS px. Tablet frames are laid out at that size.
- **Open design question:** shelf chips (the tablet's bookshelves) beyond about eight shelves:
  fall back to a `<select>`?
- **Tech:** `html/template` plus one stylesheet. Forms post and redirect. JavaScript only where a
  page can't work without it (upload progress). Fonts self-hosted (OFL).
- **Performance budget:**
  - static files cached for a year (versioned URLs) and gzip-compressed;
  - a session cookie, so no password hashing per request;
  - no per-request schema checks;
  - page images pre-rendered;
  - every list paginated in SQL.

## Milestones

Each milestone ends with its own check; nothing moves on with a red check.

1. **Skeleton.** Module, config, migrations, the blob store, OIDC login with a session cookie
   (dex in compose), the users list and the admin "add user" page (dex gRPC only when the issuer
   is the bundled dex). Check: log in through dex in compose; an unlisted user is refused.
2. **Tablet sync, Sync Gateway still behind it.** Port `device` and `journal`, pairing page,
   generated UID. Check: a signed-out tablet pairs with no Onyx account; notes and reading
   records arrive; a second user's tablet sees nothing of the first's.
3. **Notes.** Port `page`, render on ingest, list and viewer pages. Check: a 50-page notebook
   opens in under 300 ms from cache.
4. **Books.** Library view from the reading projection, web upload publishing a cloud book,
   tablet "Upload source file" landing in the library. Check: an uploaded book appears on the
   tablet without a manual sync and downloads on tap.
5. **Library sources and catalogue.**
   - OPDS client and per-user sources.
   - The catalogue page for desktop and for the Store WebView.
   - The Store endpoints: `modules/withBanner` banner, a signed per-device link from the `mac`
     header.
   - "Add to library" publishing a cloud book. Floox streams the file from the source on
     download and keeps no copy of external books.

   Check: from the tablet's Store, add a Gutenberg book, then tap it in the Library and read it.
6. **Progress to sources.** kosync push of NeoReader's percentage and finished state. Check:
   Grimmory shows the tablet's progress.
7. **Native extras**, each small and checked on the tablet:
   - translation (`userPowers` answers and CLOUD_CONFIG docs: Bing, plus Google with a key);
   - Template Hub with user uploads;
   - screensavers (upload, `push_screensaver`);
   - Settings → FAQ as Floox help;
   - reading statistics;
   - Notes cloud backup;
   - holiday data;
   - privacy and agreement timestamps;
   - per-user optional Onyx pass-throughs (off by default).
8. **AI assistant adapter.** Trace the request formats, then adapt them to an OpenAI-compatible
   endpoint. Check: dictionary "AI explanation" and NeoReader AI reading answer from the
   configured model.
9. **MCP.** The decided tool set. Check: an agent adds a book by URL and it appears on the
   tablet.
10. **Replace Couchbase and Sync Gateway.**
    - A Go passive replication peer on `go-blip`, with revision trees in the database.
    - Tests against `couchbase-lite-java` CE in CI, then on the tablet.
    - Migration: let tablets push into the new store from a fresh checkpoint, or import from
      Sync Gateway's changes feed.

    Check: the Alexandria-era library round-trips on two tablets.

    Status (2026-12-21): done in code. The built-in replicator is the only sync path; Sync
    Gateway and Couchbase are gone from Floox and its compose file. `floox import-gateway`
    copies an existing Sync Gateway database, tested against a disposable stack in `test/sg`.
    The two-tablet check is still pending.

Later (postponed 2026-12-21): a companion change (PowerSync fork) that calls ksync's
`downloadReaderBook` (binder transaction 13) for books added from the Store, so they download
without a tap.

## Testing

- Synthetic fixtures only; never a real library in tests.
- Device-facing endpoints: table tests built from the request shapes the tablet sends;
  Alexandria's `internal/boox/*_test.go` are the reference.
- Every milestone that touches the tablet ends with a check on the Note Air 2 Plus, using test
  books named "(delete me)" and cleaned up afterwards.

## Status (2026-12-21)

- All milestones are built in code, plus a Helm chart (`deploy/helm/floox`), demo data
  (`floox demo seed` / `floox demo purge`) and CI (`.github/workflows/ci.yml`).
- Checked with unit and table tests on SQLite and PostgreSQL, e2e tests against Docker Compose
  with CBL-java clients (`test/e2e`), the Sync Gateway import against a disposable stack
  (`test/sg`), a Helm install into a throwaway k3s, and screenshots of a test instance compared
  with the mockups.
- Checked on a Note Air 2 Plus on 2026-12-21: see "Real-tablet test" in
  [decisions.md](decisions.md).
- Known gaps and decisions: "Open questions" in [decisions.md](decisions.md).
