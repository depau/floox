# Moving to Floox

## From the Onyx cloud

Floox can't fetch a library from the Onyx cloud; a tablet uploads what it has.

## From Aragonite Alexandria

Tablets replicate with Floox itself; no Sync Gateway or Couchbase is needed. To move a library from
an existing Sync Gateway, run once:

```sh
floox import-gateway --gateway-admin-url http://sync-gateway:4985 --username Administrator \
  --password … --database floox
```
