<p align="center"><img src="docs/brand/parcelus.svg" alt="Parcelus, the Parcel mascot: a classical bust with a cardboard box for a head" width="160"></p>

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

#### Or from the dashboard

Click **New project** on the dashboard, then pick a source:

- **Git repository**: paste a public repository URL (GitHub, GitLab,
  Codeberg, Gitea…) and a branch. Parcel clones and builds it on the
  server, which needs `git` installed. **Deploy latest** on the app
  page builds the branch's newest commit.
- **Docker image**: e.g. `nginx:alpine` or `ghcr.io/owner/app:tag`. The
  port is read from the image when it exposes one.

You can add environment variables in the same form; they're saved before
the first deploy starts.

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

### 6. Watch it run

```bash
parcel metrics                              # CPU, memory and network per app and database
parcel metrics --project hello --range 6h   # sparklines for one project
parcel system                               # server, disk, updates and upkeep
parcel system prune                         # remove unused images and old build cache now
```

The dashboard has the same charts under each app's **Usage** tab and on
the **Server** page. Host CPU and memory are read from `/proc`, so they show
on Linux only; apps and databases report theirs everywhere.

### 7. Alerts, people and the audit log

Parcel alerts on failed production deploys, crash loops, out-of-memory kills,
a disk over 85% full and failed scheduled backups.

```bash
parcel alerts add discord https://discord.com/api/webhooks/... --name ops
parcel alerts add email you@example.com
parcel alerts test ops                      # send a test alert
parcel alerts channels                      # where alerts go
parcel alerts                               # recent alerts
```

Email alerts need `PARCEL_SMTP_HOST` and `PARCEL_SMTP_FROM` (plus
`_USERNAME`/`_PASSWORD`).

```bash
parcel users add dev@example.com                 # a member; --owner for an owner. Prints their login command
parcel tokens create ci                          # a token for CI
parcel audit                                     # who changed what (owners only)
```

Members deploy and manage projects and databases. Owners also manage people,
alert channels and upkeep, read the audit log and delete databases.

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

Updating: `sudo parceld update` downloads the latest release, checks its
SHA-256, swaps the binary and restarts the service (`--check` only looks).
`parceld` checks for new releases daily and shows them on the Server page.

### Behind NAT: Cloudflare Tunnel

No public IP or open ports? Parcel can serve everything through a
Cloudflare Tunnel:

1. In Cloudflare Zero Trust, create a tunnel (Networks → Tunnels →
   Cloudflared) and copy its token. Don't add routes; Parcel manages them.
2. Create an API token with **Account · Cloudflare Tunnel · Edit**,
   **Zone · DNS · Edit** and **Zone · Zone · Read**.
3. Set `PARCEL_TUNNEL_TOKEN`, `PARCEL_CLOUDFLARE_API_TOKEN` and
   `PARCEL_APPS_DOMAIN` (ideally the zone apex, e.g. `example.com`, because
   Cloudflare's free certificate covers only one level of wildcard), then
   restart `parceld`.

Parcel runs `cloudflared` as a container, points the tunnel at Caddy and
keeps DNS records for the apps, the API host and custom domains. Cloudflare
terminates HTTPS, so `PARCEL_TLS` is ignored.

## Development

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

### Dashboard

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

## Roadmap

What comes after the MVP (multi-node, GitLab/Gitea, cron jobs, `parcel.json`,
templates and more) is in [ROADMAP.md](ROADMAP.md).
