# Sync with Grimmory or BookOrbit

Both use separate logins for browsing (OPDS) and for reading progress (KOReader sync), besides your
normal one. Set up both there first.

## In Grimmory or BookOrbit

| | Grimmory | BookOrbit |
|---|---|---|
| **Create the OPDS user** | Settings → OPDS: turn on OPDS Server, then choose Add User. OPDS is off by default, and only admins can turn it on. | Settings → Devices → OPDS → OPDS Accounts → Add. OPDS itself is on by default. |
| **Set the sync login** | Settings → Devices → KOReader Sync Configuration: save a username and password, then turn on Enable KOReader Sync. | Settings → Devices → KOReader → Create credentials. |
| **OPDS URL** | `https://books.example.org/api/v1/opds` | `https://books.example.org/api/v1/opds` |
| **kosync server URL** | `https://books.example.org/api/koreader` | `https://books.example.org/api/v1/koreader` |
| **Accounts that aren't admins** | Need the permissions OPDS Feed Access and KOReader Sync. | Need the permissions OPDS access and KOReader sync, and access to the library. |

## In Floox

1. Open Settings → Library sources and choose Add source.
2. Enter the OPDS URL with the OPDS login.
3. Tick Add every book to my Library.
4. Under Progress sync (kosync), tick Send reading progress and enter the kosync server URL with the
   sync login.
5. Choose Test connection, then Save.

Good to know:

- Enter the OPDS URL without a slash at the end.
- Only books that came from this source are synced. The servers match the exact file, so the same
  book uploaded separately isn't recognised.
- If a book has several files, Floox takes the first one the server lists.
- Progress goes one way, from the tablet to the server, as a percentage. Highlights aren't sent.
- New books show up within 15 minutes.

Other kosync servers work the same way with their own URL.
