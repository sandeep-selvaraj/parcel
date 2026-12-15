#!/usr/bin/env bash
# End-to-end test: runs parceld against real Docker and Caddy and checks
# every user-facing feature through the CLI, HTTP and a fake GitHub API.
#
#   scripts/e2e.sh
#
# Needs: Docker with buildx, Go, curl, openssl, python3. Works on Linux and
# macOS (Docker Desktop/OrbStack with host networking). Uses ports 8080
# (apps), 7171 (API), 7999 (fake GitHub), 7998 (fake S3) and 2019 (Caddy
# admin), and only touches Docker objects it creates (named parcel-e2e-*,
# parcel-svc-e2e-*, parcel/e2e-*).
#
# Options (environment variables):
#   E2E_KEEP=1      leave everything running afterwards for poking around
#   E2E_SKIP_DNS=1  skip the custom-domain check (needs public DNS for
#                   *.localtest.me → 127.0.0.1)
#   E2E_SKIP_DB=1   skip managed databases (pulls postgres and redis images)

set -euo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
WORK=$(mktemp -d "${TMPDIR:-/tmp}/parcel-e2e.XXXXXX")
# Docker Desktop/OrbStack share $HOME more reliably than /var/folders.
if [[ "$(uname)" == Darwin ]]; then
	rm -rf "$WORK"
	WORK=$(mktemp -d "$HOME/.cache/parcel-e2e.XXXXXX" 2>/dev/null || { mkdir -p "$HOME/.cache" && mktemp -d "$HOME/.cache/parcel-e2e.XXXXXX"; })
fi
HTTP=127.0.0.1:8080
API=127.0.0.1:7171
CADDY=parcel-e2e-caddy
HOOK_SECRET=e2e-hook-secret
# shellcheck disable=SC2034 # used in cleanup()
NETWORK_EXISTED=$(docker network inspect parcel >/dev/null 2>&1 && echo 1 || true)

# ---------- output ----------

PASS=0
FAILED=()
step() { printf '\n\033[1m== %s\033[0m\n' "$*"; }
ok() { PASS=$((PASS + 1)); printf '  \033[32m✓\033[0m %s\n' "$*"; }
fail() { FAILED+=("$*"); printf '  \033[31m✗ %s\033[0m\n' "$*"; }
check() { # check "description" command...
	local what=$1
	shift
	if "$@"; then ok "$what"; else fail "$what"; fi
}

# get HOST PATH → body; code HOST PATH → status code
get() { curl -s --max-time 10 -H "Host: $1" "http://$HTTP$2"; }
code() { curl -s -o /dev/null --max-time 10 -w '%{http_code}' -H "Host: $1" "http://$HTTP$2"; }
body_is() { [[ "$(get "$1" "$2")" == "$3" ]] || { echo "    got: $(get "$1" "$2" | head -c 200)"; return 1; }; }
code_is() { local c; c=$(code "$1" "$2"); [[ "$c" == "$3" ]] || { echo "    got HTTP $c"; return 1; }; }
export -f get code body_is code_is
export HTTP

wait_for() { # wait_for SECONDS command...
	local deadline=$((SECONDS + $1))
	shift
	until "$@" >/dev/null 2>&1; do
		# Out of time: run once more with output, to show what was wrong.
		((SECONDS < deadline)) || { "$@"; return; }
		sleep 0.5
	done
}

# ---------- setup and teardown ----------

start_parceld() {
	# A daemon left over from an earlier run would answer our health
	# checks instead of this one.
	if curl -s "http://$API/healthz" -o /dev/null; then
		echo "e2e: something is already listening on $API; stop it first" >&2
		exit 1
	fi
	nohup "$WORK/bin/parceld" >>"$WORK/parceld.log" 2>&1 &
	echo $! >"$WORK/parceld.pid"
	wait_for 20 curl -sf "http://$API/healthz" -o /dev/null || {
		cat "$WORK/parceld.log"
		echo "parceld didn't become healthy" >&2
		exit 1
	}
	kill -0 "$(cat "$WORK/parceld.pid")" 2>/dev/null || {
		echo "e2e: parceld exited, yet $API answers" >&2
		exit 1
	}
}

stop_parceld() {
	[[ -f "$WORK/parceld.pid" ]] || return 0
	local pid
	pid=$(cat "$WORK/parceld.pid")
	kill "$pid" 2>/dev/null || true
	# Shutdown waits for draining containers (up to ~20s).
	wait_for 40 bash -c "! kill -0 $pid 2>/dev/null" || kill -9 "$pid" 2>/dev/null || true
	rm -f "$WORK/parceld.pid"
}

cleanup() {
	local status=$?
	if [[ -n "${E2E_KEEP:-}" ]]; then
		echo
		echo "E2E_KEEP set; left running. Work dir: $WORK"
		echo "  source $WORK/env.sh   # then use parcel / parceld"
		return
	fi
	stop_parceld
	pkill -f "$WORK/bin/parceld" 2>/dev/null || true # backstop: only this run's binary
	[[ -f "$WORK/fakegh.pid" ]] && kill "$(cat "$WORK/fakegh.pid")" 2>/dev/null || true
	[[ -f "$WORK/fakes3.pid" ]] && kill "$(cat "$WORK/fakes3.pid")" 2>/dev/null || true
	[[ -f "$WORK/fakehook.pid" ]] && kill "$(cat "$WORK/fakehook.pid")" 2>/dev/null || true
	[[ -f "$WORK/gitsrv.pid" ]] && kill "$(cat "$WORK/gitsrv.pid")" 2>/dev/null || true
	ids=$(docker ps -aq --filter name='^/parcel-svc-e2e-' || true)
	[[ -n "$ids" ]] && docker rm -f $ids >/dev/null 2>&1 || true
	ids=$(docker volume ls -q --filter name='^parcel-svc-e2e-' || true)
	[[ -n "$ids" ]] && docker volume rm -f $ids >/dev/null 2>&1 || true
	docker rm -f "$CADDY" >/dev/null 2>&1 || true
	local ids
	ids=$(docker ps -aq --filter name='^/parcel-e2e-' || true)
	[[ -n "$ids" ]] && docker rm -f $ids >/dev/null 2>&1 || true
	ids=$(docker images --format '{{.Repository}}:{{.Tag}}' | grep '^parcel/e2e-' || true)
	[[ -n "$ids" ]] && docker rmi -f $ids >/dev/null 2>&1 || true
	[[ -z "$NETWORK_EXISTED" ]] && docker network rm parcel >/dev/null 2>&1 || true
	if ((status != 0)) && [[ -f "$WORK/parceld.log" ]]; then
		echo "--- last parceld log lines"
		tail -40 "$WORK/parceld.log"
	fi
	rm -rf "$WORK"
}
trap cleanup EXIT

for tool in docker go curl openssl python3 git; do
	command -v "$tool" >/dev/null || { echo "e2e: $tool is required" >&2; exit 1; }
done

step "Build"
mkdir -p "$WORK"/{bin,cfg,data,static,apps,gh}
(cd "$ROOT" && go build -o "$WORK/bin/parceld" ./cmd/parceld && go build -o "$WORK/bin/parcel" ./cmd/parcel)
openssl rand -hex 32 >"$WORK/master.key"
openssl genrsa -out "$WORK/gh.pem" 2048 2>/dev/null
ok "built parceld and parcel"

cat >"$WORK/env.sh" <<EOF
export PARCEL_DATA_DIR=$WORK/data PARCEL_STATIC_DIR=$WORK/static PARCEL_MASTER_KEY_FILE=$WORK/master.key
export PARCEL_LISTEN=$API PARCEL_TLS=off PARCEL_HTTP_PORT=${HTTP##*:}
export PARCEL_APPS_DOMAIN=localhost PARCEL_API_DOMAIN=parcel.localhost
export PARCEL_PUBLIC_IPS=127.0.0.1 PARCEL_KEEP_DEPLOYMENTS=2
export PARCEL_GITHUB_APP_ID=1 PARCEL_GITHUB_PRIVATE_KEY_FILE=$WORK/gh.pem
export PARCEL_GITHUB_WEBHOOK_SECRET=$HOOK_SECRET PARCEL_GITHUB_API=http://127.0.0.1:7999
export PARCEL_BACKUP_S3_ENDPOINT=http://127.0.0.1:7998 PARCEL_BACKUP_S3_BUCKET=e2e
export PARCEL_BACKUP_S3_ACCESS_KEY_ID=e2e-key PARCEL_BACKUP_S3_SECRET_ACCESS_KEY=e2e-secret
export PARCEL_METRICS_INTERVAL=2
export XDG_CONFIG_HOME=$WORK/cfg PATH=$WORK/bin:\$PATH
EOF
# shellcheck source=/dev/null
source "$WORK/env.sh"

step "Start Caddy, fake GitHub and parceld"
docker rm -f "$CADDY" >/dev/null 2>&1 || true
docker run -d --name "$CADDY" --network host -v "$WORK/static:$WORK/static:ro" caddy:2 caddy run >/dev/null
wait_for 30 curl -sf http://127.0.0.1:2019/config/ -o /dev/null
ok "caddy admin API up"

python3 -I "$ROOT/scripts/fakegithub.py" "$WORK/gh" >"$WORK/fakegh.log" 2>&1 &
echo $! >"$WORK/fakegh.pid"
wait_for 10 curl -s http://127.0.0.1:7999/ -o /dev/null
ok "fake GitHub API up"
python3 -I "$ROOT/scripts/fakes3.py" 7998 >"$WORK/fakes3.log" 2>&1 &
echo $! >"$WORK/fakes3.pid"
wait_for 10 curl -s http://127.0.0.1:7998/_list -o /dev/null
ok "fake S3 up"
python3 -I "$ROOT/scripts/fakehook.py" 7997 >"$WORK/fakehook.log" 2>&1 &
echo $! >"$WORK/fakehook.pid"
wait_for 10 curl -s http://127.0.0.1:7997/ -o /dev/null
ok "webhook catcher up"

start_parceld
TOKEN=$(parceld token create --email e2e@example.com --name e2e 2>/dev/null)
parcel login --server "http://$API" --token "$TOKEN" >/dev/null
check "healthz reports database, docker and caddy ok" \
	bash -c "curl -s http://$API/healthz | grep -q '\"caddy\":\"ok\".*\"database\":\"ok\".*\"docker\":\"ok\"'"

hooked() { curl -s http://127.0.0.1:7997/_list | grep -q "$1"; }
step "Alert channel"
check "add a webhook channel" bash -c "parcel alerts add webhook http://127.0.0.1:7997/parcel --name e2e-hook >/dev/null"
check "test alert is delivered" bash -c "parcel alerts test e2e-hook >/dev/null"
check "catcher got the test alert" wait_for 10 hooked '"event":"test"'

# ---------- container app ----------

APP=$WORK/apps/hello
mkdir -p "$APP"
cat >"$APP/Dockerfile" <<'EOF'
FROM node:22-alpine
WORKDIR /app
COPY server.js .
CMD ["node", "server.js"]
EOF
version() {
	cat >"$APP/server.js" <<EOF
require("http").createServer((q, r) => r.end("hello $1 env=" + process.env.PARCEL_ENV + " greeting=" + (process.env.GREETING || "") + "\n"))
  .listen(process.env.PORT || 3000, "0.0.0.0");
EOF
}
# shellcheck disable=SC2120 # called via check with --preview
deploy() { (cd "$APP" && parcel deploy --project e2e-hello "$@" >"$WORK/last-deploy.log" 2>&1); }
H=e2e-hello.localhost

step "Deploy a Dockerfile app"
version v1
check "first deploy succeeds" deploy
check "production serves v1" body_is $H / "hello v1 env=production greeting="

step "Zero-downtime redeploy under load"
version v2
(
	ok=0 bad=0
	while [[ ! -f "$WORK/stop-load" ]]; do
		if [[ "$(code $H /)" == 200 ]]; then ok=$((ok + 1)); else bad=$((bad + 1)); fi
		sleep 0.05
	done
	echo "$ok $bad" >"$WORK/load-result"
) &
LOAD=$!
check "redeploy succeeds" deploy
touch "$WORK/stop-load"
wait $LOAD
read -r LOAD_OK LOAD_BAD <"$WORK/load-result"
check "no failed requests during the switch ($LOAD_OK ok, $LOAD_BAD failed)" test "$LOAD_BAD" -eq 0 -a "$LOAD_OK" -gt 10
check "production serves v2" body_is $H / "hello v2 env=production greeting="

step "Environment variables"
parcel env set GREETING=hi-e2e-secret --project e2e-hello >/dev/null
parcel env set GREETING=preview-hi --preview --project e2e-hello >/dev/null
version v3
check "redeploy picks up env var" deploy
check "production sees GREETING" body_is $H / "hello v3 env=production greeting=hi-e2e-secret"
check "env var is encrypted at rest" bash -c "! cat '$WORK'/data/parcel.db* | grep -qa hi-e2e-secret"

step "Preview deployment"
version feat
check "preview deploy succeeds" deploy --preview feat
check "preview served on its own host with preview env" \
	body_is e2e-hello--feat.localhost / "hello feat env=preview greeting=preview-hi"
check "production unaffected" body_is $H / "hello v3 env=production greeting=hi-e2e-secret"
check "preview listed" bash -c "parcel previews --project e2e-hello | grep -q '^feat'"

step "Rollback"
START=$SECONDS
check "rollback succeeds" bash -c "parcel rollback --project e2e-hello >'$WORK/rollback.log' 2>&1"
check "rollback took under 15s ($((SECONDS - START))s)" test $((SECONDS - START)) -lt 15
check "rollback did not rebuild" bash -c "! grep -q 'Building' '$WORK/rollback.log'"
check "production serves the previous build (v2, with current env)" \
	body_is $H / "hello v2 env=production greeting=hi-e2e-secret"

step "Failed deploy keeps the live version"
cat >"$APP/server.js" <<'EOF'
console.error("boom: intentional startup crash"); process.exit(1);
EOF
check "crashing deploy is reported as failed" bash -c "! (cd '$APP' && parcel deploy --project e2e-hello >'$WORK/crash.log' 2>&1)"
check "failure mentions the crash output" grep -q "boom: intentional startup crash" "$WORK/crash.log"
check "production still serves" code_is $H / 200
check "failed production deploy raised an alert" wait_for 15 hooked 'Production deploy of e2e-hello failed'

step "Tear down a preview"
check "previews rm" bash -c "parcel previews rm feat --project e2e-hello >/dev/null"
check "preview host now 404" code_is e2e-hello--feat.localhost / 404

step "Routes survive Caddy and parceld restarts"
docker restart "$CADDY" >/dev/null
wait_for 30 curl -sf http://127.0.0.1:2019/config/ -o /dev/null
stop_parceld
start_parceld
check "production served after restarts" wait_for 15 code_is $H / 200

# ---------- static sites ----------

step "Static site (plain files)"
DOCS=$WORK/apps/docs
mkdir -p "$DOCS/sub"
echo '<h1>docs home</h1>' >"$DOCS/index.html"
echo '<p>sub page</p>' >"$DOCS/sub/index.html"
echo 'custom not found' >"$DOCS/404.html"
parcel projects create e2e-docs --build-type static >/dev/null
check "static deploy succeeds" bash -c "cd '$DOCS' && parcel deploy --project e2e-docs >/dev/null 2>&1"
check "index served" body_is e2e-docs.localhost / "<h1>docs home</h1>"
check "directory index served" body_is e2e-docs.localhost /sub "<p>sub page</p>"
check "missing path is 404" code_is e2e-docs.localhost /missing 404
check "missing path serves 404.html" body_is e2e-docs.localhost /missing "custom not found"
check "no container runs for a static site" test -z "$(docker ps -q --filter name='^/parcel-e2e-docs-')"

step "Static site (node build, SPA)"
SPA=$WORK/apps/spa
mkdir -p "$SPA"
echo '{"name":"spa","private":true,"scripts":{"build":"node build.js"}}' >"$SPA/package.json"
cat >"$SPA/build.js" <<'EOF'
const fs = require("fs");
fs.mkdirSync("dist", { recursive: true });
fs.writeFileSync("dist/index.html", "<div id=root>spa</div>\n");
EOF
parcel projects create e2e-spa --build-type static >/dev/null
check "node build deploy succeeds" bash -c "cd '$SPA' && parcel deploy --project e2e-spa >/dev/null 2>&1"
check "built output served" body_is e2e-spa.localhost / "<div id=root>spa</div>"
check "client-side route falls back to index.html" body_is e2e-spa.localhost /some/deep/route "<div id=root>spa</div>"

# ---------- custom domains ----------

step "Custom domains"
if [[ -n "${E2E_SKIP_DNS:-}" ]]; then
	echo "  (skipped: E2E_SKIP_DNS set)"
else
	DOMAIN="e2e-$RANDOM.localtest.me"
	check "domain pointing here verifies on add" \
		bash -c "cd '$APP' && parcel domains add $DOMAIN --project e2e-hello | grep -q verified"
	check "verified domain serves production" code_is "$DOMAIN" / 200
	check "domain without DNS stays pending" \
		bash -c "parcel domains add nope.example.invalid --project e2e-hello | grep -q 'not verified'"
	check "pending domain is not routed" code_is nope.example.invalid / 404
	check "domain under the apps domain is rejected" \
		bash -c "! parcel domains add x.localhost --project e2e-hello >/dev/null 2>&1"
	check "domains rm" bash -c "parcel domains rm $DOMAIN --project e2e-hello >/dev/null"
	check "removed domain no longer routed" code_is "$DOMAIN" / 404
fi

# ---------- garbage collection ----------

step "Keep-last-N cleanup (keep 2)"
for v in v4 v5 v6; do
	version $v
	deploy || fail "deploy $v"
done
# Images of draining containers are removed once the drain (10s) ends.
check "images trimmed to live + 2 kept for rollback" \
	wait_for 45 bash -c "[[ \$(docker images --format '{{.Tag}}' parcel/e2e-hello | wc -l) -le 3 ]]"
check "live version untouched" body_is $H / "hello v6 env=production greeting=hi-e2e-secret"

# ---------- GitHub ----------

hook() { # hook EVENT DELIVERY JSON [SECRET] → prints response; sets HOOK_CODE
	local sig
	sig=$(printf '%s' "$3" | openssl dgst -sha256 -hmac "${4:-$HOOK_SECRET}" | awk '{print $NF}')
	curl -s -X POST "http://$HTTP/webhooks/github" -H 'Host: parcel.localhost' \
		-H "X-GitHub-Event: $1" -H "X-GitHub-Delivery: $2" -H "X-Hub-Signature-256: sha256=$sig" \
		-w '\n%{http_code}' -d "$3"
}
push_payload() { echo "{\"ref\":\"refs/heads/$1\",\"after\":\"$2\",\"repository\":{\"full_name\":\"acme/hello\"},\"installation\":{\"id\":77}}"; }
pr_payload() { echo "{\"action\":\"$1\",\"number\":$2,\"pull_request\":{\"head\":{\"sha\":\"abc1234\",\"ref\":\"feat\",\"repo\":{\"full_name\":\"$3\"}},\"base\":{\"repo\":{\"full_name\":\"acme/hello\"}}},\"repository\":{\"full_name\":\"acme/hello\"},\"installation\":{\"id\":77}}"; }
export -f hook push_payload pr_payload
export HOOK_SECRET
CALLS=$WORK/gh/calls.log

step "GitHub App: push and pull request"
parcel projects create e2e-gh >/dev/null
parcel git connect acme/hello --branch main --project e2e-gh >/dev/null
check "bad signature rejected" bash -c "[[ \$(hook push x '{}' wrong | tail -1) == 401 ]]"
check "push to another branch is ignored" bash -c "hook push d0 \"\$(push_payload feature abc1234)\" | grep -q 'no project deploys'"
check "push to main queues a production deployment" bash -c "hook push d1 \"\$(push_payload main abc1234)\" | grep -q deployments"
check "redelivery is ignored" bash -c "hook push d1 \"\$(push_payload main abc1234)\" | grep -q duplicate"
check "production deployed from the GitHub tarball" wait_for 90 body_is e2e-gh.localhost / "from github production"
check "commit status went pending then success" \
	wait_for 10 bash -c "grep -q '\"state\": \"pending\", \"context\": \"parcel/e2e-gh\"' $CALLS && grep -q '\"state\": \"success\", \"context\": \"parcel/e2e-gh\"' $CALLS"

check "PR from a fork is not deployed" bash -c "hook pull_request d2 \"\$(pr_payload opened 13 evil/hello)\" | grep -q forks"
check "PR opened queues a preview" bash -c "hook pull_request d3 \"\$(pr_payload opened 12 acme/hello)\" | grep -q deployments"
check "PR preview served" wait_for 90 body_is e2e-gh--pr-12.localhost / "from github preview"
check "one PR comment, updated in place" \
	wait_for 10 bash -c "[[ \$(grep -c '\"m\": \"POST\", \"p\": \"/repos/acme/hello/issues/12/comments\"' $CALLS) == 1 ]] && grep -q PATCH $CALLS"
check "PR comment links the preview" wait_for 10 bash -c "grep -q 'Ready.*e2e-gh--pr-12.localhost' '$WORK/gh/comments.json'"
check "PR closed tears the preview down" bash -c "hook pull_request d4 \"\$(pr_payload closed 12 acme/hello)\" | grep -q torn_down"
check "preview host now 404" code_is e2e-gh--pr-12.localhost / 404

# ---------- databases ----------

if [[ -n "${E2E_SKIP_DB:-}" ]]; then
	step "Managed databases"
	echo "  (skipped: E2E_SKIP_DB set)"
else
	step "Managed databases: create and link"
	DBAPP=$WORK/apps/dbapp
	mkdir -p "$DBAPP"
	cp "$APP/Dockerfile" "$DBAPP/"
	# Proves the app container reaches both databases over Parcel's
	# network: a TCP connect to Postgres, AUTH + PING to Redis.
	cat >"$DBAPP/server.js" <<'JS'
const net = require("net"), http = require("http");
const probe = (u, send) => new Promise((ok) => {
  if (!u) return ok("missing");
  const url = new URL(u), s = net.connect(+url.port, url.hostname);
  let got = "";
  s.setTimeout(3000, () => { s.destroy(); ok("timeout"); });
  s.on("error", (e) => ok("error " + e.code));
  s.on("connect", () => send ? s.write(send(url)) : (s.end(), ok("tcp-ok")));
  s.on("data", (d) => { got += d; if (got.includes("PONG")) { s.end(); ok(got.replace(/\r\n/g, " ").trim()); } });
});
http.createServer(async (q, r) => {
  const pg = await probe(process.env.DATABASE_URL);
  const redis = await probe(process.env.CACHE_REDIS_URL,
    (u) => `AUTH ${decodeURIComponent(u.password)}\r\nPING\r\n`);
  r.end(`pg=${pg} redis=${redis}\n`);
}).listen(process.env.PORT || 3000, "0.0.0.0");
JS
	parcel projects create e2e-dbapp >/dev/null
	check "deploy app before any database exists" bash -c "cd '$DBAPP' && parcel deploy --project e2e-dbapp >/dev/null 2>&1"
	check "app sees no databases yet" body_is e2e-dbapp.localhost / "pg=missing redis=missing"
	check "create postgres (pulls image, waits until ready)" \
		bash -c "parcel db create e2e-pg --kind postgres --backup-every 0 --keep 3 >'$WORK/db-create.log' 2>&1"
	check "create redis" bash -c "parcel db create e2e-cache --kind redis >/dev/null 2>&1"
	check "databases listed as running" bash -c "[[ \$(parcel db | grep -c ' running ') -ge 2 ]]"
	check "link postgres to production" bash -c "parcel db link e2e-pg --project e2e-dbapp --scope production >/dev/null"
	check "link redis with a prefix" bash -c "parcel db link e2e-cache --project e2e-dbapp --prefix CACHE_ >/dev/null"
	parcel db create e2e-pg2 --kind redis --backup-every 0 >/dev/null 2>&1 || fail "create e2e-pg2"
	check "two links setting the same variable are refused" \
		bash -c "! parcel db link e2e-pg2 --project e2e-dbapp --prefix CACHE_ >/dev/null 2>&1"
	parcel db rm e2e-pg2 --yes >/dev/null 2>&1 || fail "delete e2e-pg2"
	check "redeploy applies links without rebuilding" \
		bash -c "parcel redeploy --project e2e-dbapp >'$WORK/redeploy.log' 2>&1 && ! grep -q Building '$WORK/redeploy.log'"
	check "app reaches postgres and authenticates to redis" body_is e2e-dbapp.localhost / "pg=tcp-ok redis=+OK +PONG"
	PG_URL=$(parcel db url e2e-pg)
	PG_PW=${PG_URL#postgres://app:}
	PG_PW=${PG_PW%%@*}
	check "generated password is long and encrypted at rest" \
		bash -c "[[ ${#PG_PW} -ge 24 ]] && ! cat '$WORK'/data/parcel.db* | grep -qa '$PG_PW'"

	psql_run() { docker run --rm --network parcel postgres:17-alpine psql "$PG_URL" -tAc "$1" 2>&1; }
	notes_is() { [[ "$(psql_run 'SELECT v FROM notes')" == "$1" ]]; }

	step "Managed databases: backup and restore"
	psql_run "CREATE TABLE notes (v text); INSERT INTO notes VALUES ('before')" >/dev/null
	check "backup succeeds and is copied offsite" \
		bash -c "parcel db backup e2e-pg >'$WORK/backup.log' 2>&1 && grep -q 'local + offsite' '$WORK/backup.log'"
	BACKUP=$(grep -o 'bak_[a-z0-9]*' "$WORK/backup.log" | head -1)
	check "offsite object exists" bash -c "curl -s http://127.0.0.1:7998/_list | grep -q '/e2e/parcel/e2e-pg/$BACKUP.dump'"
	check "download is a postgres custom-format dump" \
		bash -c "cd '$WORK' && parcel db download e2e-pg $BACKUP -o dl.dump >/dev/null && head -c 5 dl.dump | grep -q PGDMP"
	psql_run "UPDATE notes SET v = 'after'" >/dev/null
	check "data changed after the backup" notes_is after
	# Lose the local copy: restore must fetch the offsite one.
	rm -f "$WORK/data/backups/e2e-pg/$BACKUP.dump"
	check "restore from the offsite copy" bash -c "parcel db restore e2e-pg $BACKUP --yes >'$WORK/restore.log' 2>&1"
	check "restored data is back" notes_is before
	SAFETY=$(grep -o 'bak_[a-z0-9]*' "$WORK/restore.log" | tail -1)
	check "safety backup of the pre-restore data exists" bash -c "parcel db backups e2e-pg | grep '$SAFETY' | grep -q pre-restore"
	check "restoring the safety backup undoes the restore" bash -c "parcel db restore e2e-pg $SAFETY --yes >/dev/null 2>&1"
	check "pre-restore data is back" notes_is after
	check "restore without confirmation is refused" bash -c "! parcel db restore e2e-pg $BACKUP </dev/null >/dev/null 2>&1"
	check "redis backup succeeds" bash -c "parcel db backup e2e-cache >/dev/null 2>&1"

	step "Managed databases survive a parceld restart"
	stop_parceld
	start_parceld
	check "app still reaches both databases" body_is e2e-dbapp.localhost / "pg=tcp-ok redis=+OK +PONG"
	check "databases still running" bash -c "[[ \$(parcel db | grep -c ' running ') -ge 2 ]]"

	step "Managed databases: delete"
	check "delete refused while linked" bash -c "! parcel db rm e2e-cache --yes >/dev/null 2>&1"
	check "delete without confirmation is refused" bash -c "! parcel db rm e2e-cache --force </dev/null >/dev/null 2>&1"
	check "delete with --force --yes" bash -c "parcel db rm e2e-cache --force --yes >/dev/null"
	check "container and volume are gone" \
		bash -c "[[ -z \$(docker ps -aq --filter name='^/parcel-svc-e2e-cache\$') && -z \$(docker volume ls -q --filter name='^parcel-svc-e2e-cache-data\$') ]]"
	check "offsite copies are deleted too" bash -c "! curl -s http://127.0.0.1:7998/_list | grep -q e2e-cache"
	parcel db rm e2e-pg --force --yes >/dev/null 2>&1 || fail "delete e2e-pg"
fi

# ---------- deploy from a git URL ----------

step "Deploy from a git URL (no upload)"
GITREPO=$WORK/gitsrc
mkdir -p "$GITREPO" "$WORK/gitsrv"
cat >"$GITREPO/server.js" <<'EOF'
require("http").createServer((q, r) => r.end("from git " + (process.env.GREETING || "") + "\n")).listen(process.env.PORT || 3000, "0.0.0.0");
EOF
printf 'FROM node:22-alpine\nCOPY server.js .\nCMD ["node", "server.js"]\n' >"$GITREPO/Dockerfile"
gitc() { git -C "$GITREPO" -c user.name=e2e -c user.email=e2e@example.com "$@"; }
publish() { # serve the repo over plain (dumb) HTTP, like a static file host
	rm -rf "$WORK/gitsrv/app.git" &&
		git clone -q --bare "$GITREPO" "$WORK/gitsrv/app.git" &&
		git -C "$WORK/gitsrv/app.git" update-server-info
}
git init -q -b main "$GITREPO" && gitc add . && gitc commit -qm one && publish
(cd "$WORK/gitsrv" && exec python3 -m http.server 7994 --bind 127.0.0.1) >/dev/null 2>&1 &
echo $! >"$WORK/gitsrv.pid"
wait_for 10 curl -sf http://127.0.0.1:7994/app.git/HEAD -o /dev/null
authd() { curl -s -H "Authorization: Bearer $TOKEN" "$@"; }
dep_field() { python3 -c "import sys,json; print(json.load(sys.stdin).get('$1') or '')"; }
git_deploy() { # starts a deploy of e2e-git, waits, prints "status sha7 error"
	local id st
	id=$(authd -X POST "http://$API/api/v1/projects/e2e-git/deployments" | dep_field id)
	[[ -n "$id" ]] || return 1
	for _ in $(seq 1 120); do
		st=$(authd "http://$API/api/v1/deployments/$id" | dep_field status)
		[[ "$st" == ready || "$st" == failed ]] && break
		sleep 1
	done
	authd "http://$API/api/v1/deployments/$id" |
		python3 -c 'import sys,json; d=json.load(sys.stdin); print(d["status"], (d.get("git_sha") or "")[:7], d.get("error") or "")'
}
check "create a project from a git URL" bash -c "curl -sf -H 'Authorization: Bearer $TOKEN' \
	-d '{\"name\":\"e2e-git\",\"git_url\":\"http://127.0.0.1:7994/app.git\"}' http://$API/api/v1/projects >/dev/null"
check "set an env var before the first deploy" bash -c "parcel env set GREETING=cloned --project e2e-git >/dev/null"
out=$(git_deploy)
check "deploy clones and builds it" test "${out%% *}" = ready
check "it serves" body_is e2e-git.localhost / "from git cloned"
check "the deployment records the commit" test "$(echo "$out" | cut -d' ' -f2)" = "$(gitc rev-parse --short=7 HEAD)"
sed -i.bak 's/from git/from git v2/' "$GITREPO/server.js" && rm -f "$GITREPO/server.js.bak"
gitc commit -qam two && publish
out=$(git_deploy)
check "deploying again picks up the new commit" test "${out%% *}" = ready
check "the new commit serves" body_is e2e-git.localhost / "from git v2 cloned"
authd -X PATCH -d '{"git_url":"http://127.0.0.1:7994/nope.git"}' "http://$API/api/v1/projects/e2e-git" >/dev/null
out=$(git_deploy)
check "a missing repository fails clearly" bash -c '[[ "$1" == failed*"repository not found"* ]]' _ "$out"
check "the live version keeps serving" body_is e2e-git.localhost / "from git v2 cloned"

# ---------- operations ----------

step "Users, roles and the audit log"
MEMBER=$(parcel users add member@example.com 2>/dev/null | sed -n 's/.*--token \([^ ]*\).*/\1/p')
check "member gets a token" test -n "$MEMBER"
as_member() { curl -s -o /dev/null -w '%{http_code}' -H "Authorization: Bearer $MEMBER" "$@"; }
check "member can list projects" test "$(as_member "http://$API/api/v1/projects")" = 200
check "member can't add alert channels" test "$(as_member -X POST -d '{"name":"x","kind":"webhook","target":"http://127.0.0.1:1"}' "http://$API/api/v1/alerts/channels")" = 403
check "member can't read the audit log" test "$(as_member "http://$API/api/v1/audit")" = 403
check "member can't add people" test "$(as_member -X POST -d '{"email":"x@example.com"}' "http://$API/api/v1/users")" = 403
check "audit has the deploys" bash -c "curl -s -H 'Authorization: Bearer $TOKEN' 'http://$API/api/v1/audit?limit=200' | grep -q '\"action\":\"deploy.create\"'"
check "audit has the new member" bash -c "curl -s -H 'Authorization: Bearer $TOKEN' 'http://$API/api/v1/audit?limit=200' | grep -q 'email=member@example.com'"
check "audit records the member's refused attempt" bash -c "curl -s -H 'Authorization: Bearer $TOKEN' 'http://$API/api/v1/audit?limit=200' | grep -q '\"actor\":\"member@example.com\",\"action\":\"alert_channel.create\".*\"status\":403'"
check "remove the member" bash -c "parcel users rm member@example.com --yes >/dev/null"
check "removed member's token stops working" test "$(as_member "http://$API/api/v1/projects")" = 401

step "Metrics"
check "per-project metrics are collected" wait_for 15 bash -c "curl -s -H 'Authorization: Bearer $TOKEN' 'http://$API/api/v1/metrics?scope=project&ref=e2e-hello' | grep -q '\"mem_bytes\":[1-9]'"
check "host disk usage is collected" bash -c "curl -s -H 'Authorization: Bearer $TOKEN' 'http://$API/api/v1/metrics?scope=host' | grep -q '\"disk_total\":[1-9]'"
check "parcel metrics lists the app" bash -c "parcel metrics | grep -q e2e-hello"
check "parcel metrics --project draws a chart" bash -c "parcel metrics --project e2e-hello | grep -qi memory"

step "Server info and upkeep"
check "parcel system shows the version" bash -c "parcel system | grep -qi version"
check "parcel system prune runs" bash -c "parcel system prune >'$WORK/prune.log' 2>&1 && grep -q Freed '$WORK/prune.log'"
check "live app survives pruning" code_is $H / 200
check "prune is in the audit log" bash -c "curl -s -H 'Authorization: Bearer $TOKEN' 'http://$API/api/v1/audit?limit=5' | grep -q system.prune"

# ---------- dashboard ----------

step "Dashboard and API through Caddy"
check "dashboard served on the API host" bash -c "curl -s -H 'Host: parcel.localhost' http://$HTTP/projects/e2e-hello | grep -q 'id=\"app\"'"
check "dashboard sends a CSP" bash -c "curl -sI -H 'Host: parcel.localhost' http://$HTTP/ | grep -qi \"content-security-policy: default-src 'self'\""
check "API requires a token" code_is parcel.localhost /api/v1/projects 401
check "API works with a token" bash -c "curl -sf -H 'Host: parcel.localhost' -H 'Authorization: Bearer $TOKEN' http://$HTTP/api/v1/projects | grep -q e2e-hello"

# ---------- summary ----------

echo
if ((${#FAILED[@]})); then
	printf '\033[31m%d passed, %d failed:\033[0m\n' "$PASS" "${#FAILED[@]}"
	printf '  - %s\n' "${FAILED[@]}"
	exit 1
fi
printf '\033[32mAll %d checks passed.\033[0m\n' "$PASS"
