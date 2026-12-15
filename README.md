# Parcel

A self-hosted Vercel alternative: one small Go binary for a Raspberry Pi, a
mini PC or a VPS. Push code (or run `parcel deploy`) and get a running app
behind Caddy. Parcel gives you preview URLs, instant rollbacks, env vars,
logs, custom domains, and managed Postgres, MySQL and Redis with backups.

- `parceld` is the daemon. It builds apps, runs them in Docker and configures
  Caddy through its admin API.
- `parcel` is the CLI. The dashboard is served by `parceld` itself.

## Run it locally

You need Go (version in `go.mod`), Docker and `openssl`. On macOS, use Docker
Desktop and turn on **Settings → Resources → Network → Enable host
networking**, because Caddy runs with `--network host` below.

### 1. Build

```bash
go build -o bin/parceld ./cmd/parceld
go build -o bin/parcel ./cmd/parcel
export PATH=$PWD/bin:$PATH
```

### 2. Configure

Parcel reads `PARCEL_*` environment variables. This setup keeps everything
under `~/.parcel-dev` and serves apps over plain HTTP on port 8080:

```bash
mkdir -p ~/.parcel-dev/{data,static}
openssl rand -hex 32 > ~/.parcel-dev/master.key

export PARCEL_DATA_DIR=~/.parcel-dev/data
export PARCEL_STATIC_DIR=~/.parcel-dev/static
export PARCEL_MASTER_KEY_FILE=~/.parcel-dev/master.key
export PARCEL_LISTEN=127.0.0.1:7070
export PARCEL_TLS=off
export PARCEL_HTTP_PORT=8080
export PARCEL_APPS_DOMAIN=localhost
export PARCEL_API_DOMAIN=parcel.localhost
```

`*.localhost` resolves to 127.0.0.1 in browsers and curl, so an app called
`hello` is served at <http://hello.localhost:8080>.

The master key encrypts env vars and database passwords. If you lose it, you
lose those secrets.

### 3. Start Caddy and parceld

```bash
docker run -d --name parcel-caddy --network host \
  -v ~/.parcel-dev/static:$HOME/.parcel-dev/static:ro caddy:2 caddy run

parceld
```

Leave `parceld` running. In a second terminal (with the same exports), create
an API token and log the CLI in:

```bash
TOKEN=$(parceld token create --email you@example.com --name laptop)
parcel login --server http://127.0.0.1:7070 --token "$TOKEN"
```

Open the dashboard at <http://127.0.0.1:7070> (or
<http://parcel.localhost:8080>) and paste the same token.

### 4. Deploy an app

Any directory with a `Dockerfile` works. Without one, Parcel builds with
[Railpack](https://railpack.com) if it's installed. The app should listen on
`$PORT` (3000 by default).

```bash
mkdir hello && cd hello
cat > server.js <<'EOF'
require("http").createServer((q, r) => r.end("hello from " + process.env.PARCEL_ENV + "\n"))
  .listen(process.env.PORT || 3000, "0.0.0.0");
EOF
printf 'FROM node:22-alpine\nCOPY server.js .\nCMD ["node", "server.js"]\n' > Dockerfile

parcel deploy --project hello
curl http://hello.localhost:8080
```

Day-to-day commands:

```bash
parcel deploy --preview my-branch          # preview at hello--my-branch.localhost:8080
parcel env set GREETING=hi && parcel redeploy
parcel logs -f
parcel ls                                  # deployments
parcel rollback                            # back to the previous deployment, no rebuild
parcel projects update --build-type static --output-dir dist   # serve a static build
```

Run `parcel help` for everything.

### 5. Add a database

```bash
parcel db create hello-db --kind postgres   # or mysql, redis
parcel db link hello-db --project hello     # injects DATABASE_URL (REDIS_URL for redis)
parcel redeploy --project hello             # restart with the new env, no rebuild
```

The database runs in its own container and volume. Only your apps can reach
it, by container name. Backups run every 24 hours by default.

```bash
parcel db backup hello-db                   # back up now
parcel db backups hello-db                  # list backups
parcel db restore hello-db <backup-id>      # takes a safety backup first
parcel db url hello-db                      # connection URL
parcel db help                              # all options (schedule, retention, scopes, ...)
```

To also copy backups offsite to S3-compatible storage (R2, B2, MinIO, AWS),
set `PARCEL_BACKUP_S3_ENDPOINT`, `_BUCKET`, `_ACCESS_KEY_ID` and
`_SECRET_ACCESS_KEY` before starting `parceld`.

### Stop and clean up

Stop `parceld` with Ctrl-C. Everything keeps its state, so running `parceld`
again picks up where you left off. To remove it all:

```bash
docker rm -f parcel-caddy
docker ps -aq --filter label=dev.parcel.managed | xargs -r docker rm -f        # apps and databases
docker volume ls -q --filter name=parcel-svc- | xargs -r docker volume rm      # database data
docker images -q 'parcel/*' | sort -u | xargs -r docker rmi -f                 # app images
docker network rm parcel
rm -rf ~/.parcel-dev
```

## Install on a server

On a Linux server (Debian, Ubuntu, Raspberry Pi OS), `install.sh` installs
Docker, Caddy, the binaries and a systemd unit. The settings live in
`/etc/parcel/parceld.env`; see
[`deploy/parceld.env.example`](deploy/parceld.env.example) for every option,
including HTTPS, the GitHub App for push-to-deploy and PR previews, and
offsite backups.

## Development

```bash
go test -race ./...                                          # unit tests
go test -tags=integration ./internal/runtime ./internal/services   # real Docker and databases
scripts/e2e.sh                                               # full end-to-end run (~2 min)
```

`scripts/e2e.sh` builds everything, starts Caddy with a fake GitHub and a fake
S3, and checks deploys, previews, rollbacks, static sites, the GitHub App and
databases. `E2E_KEEP=1` keeps the work directory, `E2E_SKIP_DNS=1` skips the
custom-domain check, and `E2E_SKIP_DB=1` skips databases.
