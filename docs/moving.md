# Moving to Floox

## Upload the books again

A tablet remembers which books it has uploaded, but not to which server. If it keeps its account when
it moves to Floox, it shows "The source file has been uploaded" for books that Floox never got, and
its own upload buttons do nothing.

After pairing, open Floox Companion on the tablet. If files are missing, it offers **Upload books**.
On the web, such a book shows "No source file" and an **Add file** button.

**Until the files are uploaded, don't delete these books on the tablet.** BOOX then deletes the file
for good instead of moving it to the recycle bin, because it counts on the copy on the server.

## From the Onyx cloud

Floox can't fetch a library from the Onyx cloud; a tablet uploads what it has.

## From Aragonite Alexandria

Tablets replicate with Floox itself; no Sync Gateway or Couchbase is needed. To move a library from
an existing Sync Gateway, run once:

```sh
floox import-gateway --gateway-admin-url http://sync-gateway:4985 --username Administrator \
  --password … --database floox
```

This brings the notes, books, highlights and reading progress, but not the book files:
[upload them again](#upload-the-books-again). Keep Alexandria's data until that is done.
