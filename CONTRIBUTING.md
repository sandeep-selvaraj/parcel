# Contributing to Parcel

Parcel is Go (stdlib only) plus a dashboard in `web/`. To run it locally,
follow [docs/how-to-use.md](docs/how-to-use.md#run-it-locally).

## Tests

```bash
go test -race ./...                                          # unit tests
go test -tags=integration ./internal/runtime ./internal/services   # real Docker and databases
scripts/e2e.sh                                               # full end-to-end run (~2 min)
```

`scripts/e2e.sh` builds everything, starts Caddy with a fake GitHub, a fake
S3 and a webhook catcher, and checks deploys, previews, rollbacks, static
sites, git-URL deploys, the GitHub App, databases, alerts, roles and the audit log, metrics and
upkeep. `E2E_KEEP=1` keeps the work directory, `E2E_SKIP_DNS=1` skips the
custom-domain check, and `E2E_SKIP_DB=1` skips databases.

## Dashboard

The dashboard lives in `web/` (Astro, Tailwind and Preact). Its build output,
`internal/web/static`, is committed because `parceld` embeds it, and CI fails
if it is out of date. With Node 22.23 or later:

```bash
cd web
npm ci
npm run dev      # http://localhost:4321, talking to a parceld on :7070
npm run build    # writes internal/web/static; commit it with your change
```

`npm run dev` forwards `/api` to `http://127.0.0.1:7070` (set
`PARCEL_DEV_API` to use another parceld). The server's content security
policy allows no inline scripts or styles; the build checks for them.

## Design

The dashboard's visual system, components and logo rules are in
[DESIGN.md](DESIGN.md). Who Parcel is for and how it should feel is in
[PRODUCT.md](PRODUCT.md).
