# Floox

A small, self-hosted server that BOOX tablets sync to instead of the Onyx cloud: notes, books and
reading progress. It is meant to plug into what a homelab already runs (an OIDC provider, an
OPDS library such as Grimmory, a CalDAV server) rather than reimplementing them.

Status (2026-12-21): every milestone of the [plan](docs/plan.md) is built and tested with
synthetic data, CBL-java clients and Docker Compose; nothing has been checked on a real tablet
yet. Open points are listed under "Open questions" in the [decisions](docs/decisions.md).
Kubernetes users can install the chart in `deploy/helm/floox`.

- [Decisions](docs/decisions.md)
- [Implementation plan](docs/plan.md)
- [BOOX cloud API feature matrix](docs/boox-cloud-api-matrix-20261220.md): what the tablet's
  apps ask the cloud for, and what Alexandria Server answers today.

Floox is a reduced rebuild of
[Aragonite Alexandria Server](https://github.com/jdkruzr/AragoniteAlexandriaServer) (Apache-2.0),
and uses [PowerSync](https://github.com/jdkruzr/AragonitePowerSync) (Apache-2.0) to point the
tablet at the server.

## Running

`deploy/compose/compose.yml` runs Floox with a bundled dex:

```sh
FLOOX_PUBLIC_URL=https://floox.example FLOOX_OIDC_CLIENT_SECRET=$(openssl rand -hex 32) \
  docker compose -f deploy/compose/compose.yml up -d
```

Tablets replicate with Floox itself; no Sync Gateway or Couchbase is needed. To move a library
from an existing Sync Gateway, run once:

```sh
floox import-gateway --gateway-admin-url http://sync-gateway:4985 --username Administrator \
  --password … --database floox
```
