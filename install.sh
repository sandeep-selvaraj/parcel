#!/bin/sh
# Parcel installer for a Raspberry Pi, mini PC or VPS running a 64-bit,
# systemd-based Debian/Ubuntu (incl. Raspberry Pi OS 64-bit).
#
#   curl -fsSL https://raw.githubusercontent.com/sandeep-selvaraj/parcel/master/install.sh | sudo sh
#
# Options (environment variables):
#   PARCEL_VERSION      release tag to install, e.g. v0.1.0 (default: latest)
#   PARCEL_REPO         GitHub repo to download from (default: sandeep-selvaraj/parcel)
#   PARCEL_APPS_DOMAIN  base domain for apps, e.g. apps.example.com
#   PARCEL_TARBALL      install from a local parceld_linux_<arch>.tar.gz instead
#                       of downloading (for offline installs and testing)
#   PARCEL_SKIP_RAILPACK=1  don't install Railpack (apps then need a Dockerfile)
#
# Re-running is safe: it upgrades parceld and never overwrites your config,
# master key or data.

set -eu

PARCEL_REPO="${PARCEL_REPO:-sandeep-selvaraj/parcel}"
PARCEL_VERSION="${PARCEL_VERSION:-latest}"
PARCEL_APPS_DOMAIN="${PARCEL_APPS_DOMAIN:-}"
PARCEL_TARBALL="${PARCEL_TARBALL:-}"
# shellcheck disable=SC2034 # read in install_railpack (shellcheck 0.12 misses it)
PARCEL_SKIP_RAILPACK="${PARCEL_SKIP_RAILPACK:-}"

BIN_PATH=/usr/local/bin/parceld
CONF_DIR=/etc/parcel
DATA_DIR=/var/lib/parcel
UNIT_PATH=/etc/systemd/system/parceld.service
HEALTH_URL=http://127.0.0.1:7070/healthz

info() { printf '\033[1;34m==>\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33mwarning:\033[0m %s\n' "$*" >&2; }
die() { printf '\033[1;31merror:\033[0m %s\n' "$*" >&2; exit 1; }
have() { command -v "$1" >/dev/null 2>&1; }

detect_platform() {
	[ "$(uname -s)" = Linux ] || die "Parcel runs on Linux; this is $(uname -s)."
	[ "$(id -u)" -eq 0 ] || die "run as root, e.g.: curl -fsSL <url> | sudo sh"
	if ! have systemctl || [ ! -d /run/systemd/system ]; then
		die "systemd is required."
	fi

	case "$(uname -m)" in
	x86_64 | amd64) ARCH=amd64 ;;
	aarch64 | arm64) ARCH=arm64 ;;
	armv7l | armv6l)
		die "32-bit ARM isn't supported. Install the 64-bit Raspberry Pi OS (Pi 3/4/5) and try again."
		;;
	*) die "unsupported CPU architecture: $(uname -m)" ;;
	esac

	[ -r /etc/os-release ] || die "can't read /etc/os-release to detect the distro."
	# shellcheck disable=SC1091
	. /etc/os-release
	DISTRO="${ID:-unknown}"
	case "$DISTRO ${ID_LIKE:-}" in
	*debian* | *ubuntu*) PKG=apt ;;
	*) PKG=none ;;
	esac
	info "Detected $DISTRO on $ARCH"
}

install_docker() {
	if have docker; then
		info "Docker already installed ($(docker --version 2>/dev/null || echo unknown))"
	else
		info "Installing Docker Engine via get.docker.com"
		have curl || die "curl is required to install Docker."
		tmp=$(mktemp)
		curl -fsSL https://get.docker.com -o "$tmp"
		sh "$tmp"
		rm -f "$tmp"
	fi
	systemctl enable --now docker >/dev/null
	# Builds run through BuildKit via the buildx plugin (bundled with Docker
	# from get.docker.com; Debian's docker.io needs docker-buildx).
	if ! docker buildx version >/dev/null 2>&1; then
		if [ "$PKG" = apt ]; then
			info "Installing the docker buildx plugin"
			DEBIAN_FRONTEND=noninteractive apt-get install -y -qq docker-buildx-plugin >/dev/null 2>&1 ||
				DEBIAN_FRONTEND=noninteractive apt-get install -y -qq docker-buildx >/dev/null 2>&1 ||
				die "couldn't install docker buildx; install it, then re-run this script."
		else
			die "docker buildx is required; install it, then re-run this script."
		fi
	fi
}

install_railpack() {
	if [ -n "$PARCEL_SKIP_RAILPACK" ]; then
		info "Skipping Railpack (PARCEL_SKIP_RAILPACK set); apps will need a Dockerfile"
		return
	fi
	if have railpack; then
		info "Railpack already installed ($(railpack --version 2>/dev/null || echo unknown))"
		return
	fi
	info "Installing Railpack for zero-config builds"
	tmp=$(mktemp)
	if curl -fsSL https://railpack.com/install.sh -o "$tmp" && RAILPACK_BIN_DIR=/usr/local/bin sh "$tmp"; then
		rm -f "$tmp"
	else
		rm -f "$tmp"
		warn "Railpack install failed; apps without a Dockerfile won't build until it's installed (https://railpack.com)."
		return
	fi
	# The installer may put it in ~/.local/bin; make sure parceld can find it.
	if ! [ -x /usr/local/bin/railpack ] && [ -x "$HOME/.local/bin/railpack" ]; then
		install -m 0755 "$HOME/.local/bin/railpack" /usr/local/bin/railpack
	fi
}

# git clones projects deployed from a git URL.
install_git() {
	have git && return 0
	[ "$PKG" = apt ] || die "install git, then re-run this script."
	info "Installing git"
	DEBIAN_FRONTEND=noninteractive apt-get install -y -qq git >/dev/null
}

install_caddy() {
	if have caddy; then
		info "Caddy already installed ($(caddy version 2>/dev/null | cut -d' ' -f1))"
	else
		[ "$PKG" = apt ] || die "install Caddy (https://caddyserver.com/docs/install), then re-run this script."
		info "Installing Caddy from its official apt repository"
		export DEBIAN_FRONTEND=noninteractive
		apt-get update -qq
		apt-get install -y -qq debian-keyring debian-archive-keyring apt-transport-https curl gnupg >/dev/null
		curl -1sLf https://dl.cloudsmith.io/public/caddy/stable/gpg.key |
			gpg --dearmor --yes -o /usr/share/keyrings/caddy-stable-archive-keyring.gpg
		curl -1sLf https://dl.cloudsmith.io/public/caddy/stable/debian.deb.txt \
			>/etc/apt/sources.list.d/caddy-stable.list
		chmod o+r /usr/share/keyrings/caddy-stable-archive-keyring.gpg /etc/apt/sources.list.d/caddy-stable.list
		apt-get update -qq
		apt-get install -y -qq caddy >/dev/null
	fi

	# parceld owns Caddy's config through the admin API, so run the
	# API-driven unit (it resumes the last config on restart) instead of
	# the Caddyfile one, which would overwrite parceld's routes on reload.
	if systemctl cat caddy-api.service >/dev/null 2>&1; then
		systemctl disable --now caddy.service >/dev/null 2>&1 || true
		systemctl enable --now caddy-api.service >/dev/null
	else
		warn "caddy-api.service not found; make sure Caddy runs with 'caddy run --resume' and its admin API on 127.0.0.1:2019."
	fi
}

sha256_of() {
	if have sha256sum; then sha256sum "$1" | cut -d' ' -f1; else shasum -a 256 "$1" | cut -d' ' -f1; fi
}

fetch_parceld() {
	WORK=$(mktemp -d)
	trap 'rm -rf "$WORK"' EXIT
	asset="parceld_linux_${ARCH}.tar.gz"

	if [ -n "$PARCEL_TARBALL" ]; then
		info "Using local tarball $PARCEL_TARBALL"
		cp "$PARCEL_TARBALL" "$WORK/$asset"
	else
		if [ "$PARCEL_VERSION" = latest ]; then
			base="https://github.com/$PARCEL_REPO/releases/latest/download"
		else
			base="https://github.com/$PARCEL_REPO/releases/download/$PARCEL_VERSION"
		fi
		info "Downloading $asset ($PARCEL_VERSION)"
		curl -fsSL "$base/$asset" -o "$WORK/$asset"
		curl -fsSL "$base/checksums.txt" -o "$WORK/checksums.txt"
		want=$(grep " $asset\$" "$WORK/checksums.txt" | cut -d' ' -f1)
		[ -n "$want" ] || die "no checksum for $asset in checksums.txt"
		[ "$(sha256_of "$WORK/$asset")" = "$want" ] || die "checksum mismatch for $asset; refusing to install."
	fi

	tar -xzf "$WORK/$asset" -C "$WORK"
	[ -x "$WORK/parceld" ] || die "archive does not contain a parceld binary."
}

install_parceld() {
	if ! id parcel >/dev/null 2>&1; then
		info "Creating system user 'parcel'"
		useradd --system --home-dir "$DATA_DIR" --no-create-home --shell /usr/sbin/nologin parcel
	fi
	usermod -aG docker parcel

	install -m 0755 "$WORK/parceld" "$BIN_PATH.new"
	mv -f "$BIN_PATH.new" "$BIN_PATH" # atomic replace while running
	if [ -x "$WORK/parcel" ]; then
		install -m 0755 "$WORK/parcel" /usr/local/bin/parcel
	fi
	info "Installed $("$BIN_PATH" version)"

	install -d -m 0750 -o root -g parcel "$CONF_DIR"
	install -d -m 0750 -o parcel -g parcel "$DATA_DIR"
	install -d -m 0755 -o parcel -g parcel /var/lib/parcel-static

	if [ ! -f "$CONF_DIR/parceld.env" ]; then
		install -m 0640 -o root -g parcel "$WORK/deploy/parceld.env.example" "$CONF_DIR/parceld.env"
		if [ -n "$PARCEL_APPS_DOMAIN" ]; then
			printf '\nPARCEL_APPS_DOMAIN=%s\n' "$PARCEL_APPS_DOMAIN" >>"$CONF_DIR/parceld.env"
		fi
	fi

	# The master key encrypts secrets (env vars, DB passwords) at rest.
	# Losing it makes them unrecoverable, so never regenerate it.
	if [ ! -f "$CONF_DIR/master.key" ]; then
		info "Generating master key at $CONF_DIR/master.key (back this up!)"
		(umask 077 && od -An -tx1 -N32 /dev/urandom | tr -d ' \n' >"$CONF_DIR/master.key")
		chown root:parcel "$CONF_DIR/master.key"
		chmod 0640 "$CONF_DIR/master.key"
	fi

	install -m 0644 "$WORK/deploy/systemd/parceld.service" "$UNIT_PATH"
	systemctl daemon-reload
	systemctl enable parceld.service >/dev/null
	systemctl restart parceld.service
}

wait_healthy() {
	info "Waiting for parceld to become healthy"
	i=0
	while [ $i -lt 30 ]; do
		if curl -fsS "$HEALTH_URL" >/dev/null 2>&1; then
			info "parceld is up: $(curl -fsS "$HEALTH_URL")"
			return 0
		fi
		i=$((i + 1))
		sleep 1
	done
	warn "parceld didn't report healthy within 30s. Check: journalctl -u parceld -n 50"
	curl -sS "$HEALTH_URL" 2>/dev/null || true
	return 1
}

main() {
	detect_platform
	install_docker
	install_git
	install_caddy
	install_railpack
	fetch_parceld
	install_parceld
	wait_healthy || exit 1

	cat <<EOF

Parcel is installed.
  Config:      $CONF_DIR/parceld.env
  Master key:  $CONF_DIR/master.key  (back this up somewhere safe)
  Data:        $DATA_DIR
  Logs:        journalctl -u parceld -f

Create an API token for the parcel CLI:
  sudo -u parcel parceld token create --email you@example.com --name laptop
EOF
	if [ -z "$PARCEL_APPS_DOMAIN" ]; then
		cat <<EOF

Next: set PARCEL_APPS_DOMAIN in $CONF_DIR/parceld.env, point a wildcard
DNS record (*.apps.example.com) at this machine. To use the CLI from
another computer, also set PARCEL_API_DOMAIN (e.g. parcel.example.com). Then:
  sudo systemctl restart parceld
EOF
	fi
}

# Everything runs from main so a truncated download can't run half a script.
main "$@"
