---
title: "Sync with Grimmory or BookOrbit"
order: 4
---

Both use separate logins for browsing (OPDS) and for reading progress (KOReader sync), besides your
normal one. Create both there first.

In Grimmory:

1. Open Settings → OPDS, turn on OPDS Server and choose Add User. Only an admin can turn it on.
2. Open Settings → Devices. Under KOReader Sync Configuration save a username and password, then
   turn on Enable KOReader Sync.

In BookOrbit:

1. Open Settings → Devices → OPDS and add an OPDS account.
2. Open Settings → Devices → KOReader and choose Create credentials.

In Floox:

1. Open Settings → Library sources and choose Add source.
2. Enter the OPDS URL without a slash at the end, for example
   `https://books.example.org/api/v1/opds`, and the OPDS login.
3. Tick Add every book to my Library.
4. Under Progress sync (kosync), tick Send reading progress. Enter the kosync login and the kosync
   server URL: `https://books.example.org/api/koreader` for Grimmory,
   `https://books.example.org/api/v1/koreader` for BookOrbit.
5. Choose Test connection, then Save.

Good to know:

- Only books that came from this source are synced. The same book uploaded separately isn't
  recognised.
- Progress goes one way, from the tablet to the server. Highlights aren't sent.
- New books show up within 15 minutes.
- Accounts that aren't admins need permission for both: OPDS Feed Access and KOReader Sync in
  Grimmory, OPDS access and KOReader sync in BookOrbit.

Other kosync servers work the same way with their own URL.
