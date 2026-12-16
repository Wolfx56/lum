#!/usr/bin/env bash
# LUM — automatic update of the LUM server itself, independent of LUM.
# Run daily by lum-self-update.timer (doc/deployment.md, "Automatic server updates").
#
# Checks the latest GitHub release, compares it with the version returned by
# the local /healthz endpoint, and, when a newer release exists, downloads the
# server binary, verifies SHA256SUMS, replaces /opt/lum/lum-server atomically,
# restarts lum-server and waits for the new version to answer. On failure it
# restores the previous binary (best effort: SQLite migrations are one-way).
set -euo pipefail

ENV_FILE="${LUM_SELF_UPDATE_ENV:-/etc/lum-self-update.env}"
if [[ -r "$ENV_FILE" ]]; then
	set -a
	# shellcheck disable=SC1090
	. "$ENV_FILE"
	set +a
fi

: "${LUM_REPO:=Wolfx56/lum}"
: "${LUM_BINARY:=/opt/lum/lum-server}"
: "${LUM_HEALTHZ_URL:=http://127.0.0.1:8080/healthz}"
: "${LUM_SERVICE:=lum-server}"
: "${GITHUB_TOKEN:=}"
: "${LUM_HEALTHCHECK_TIMEOUT:=60}"
LOCK_FILE="${LUM_LOCK_FILE:-/run/lock/lum-self-update.lock}"

TMP=""
cleanup() {
	if [[ -n "$TMP" && -d "$TMP" ]]; then
		rm -rf "$TMP"
	fi
	rm -f "$LUM_BINARY.new" "$LUM_BINARY.rollback"
}
trap cleanup EXIT

log() { echo "[$(date -Iseconds)] $*"; }
die() {
	log "ERROR: $*" >&2
	exit 1
}

normalize_version() {
	local v="$1"
	v="${v#v}"
	v="${v#V}"
	printf '%s\n' "$v"
}

is_version() {
	[[ "$1" =~ ^[vV]?[0-9]+(\.[0-9]+){1,3}(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$ ]]
}

# version_gt CURRENT TARGET: true when TARGET is strictly newer than CURRENT
# (extended SemVer: 2-4 numeric segments, optional prerelease, ignored build).
version_gt() {
	local current target
	current="$(normalize_version "$1")"
	target="$(normalize_version "$2")"
	awk -v a="$current" -v b="$target" '
		function parse(s, C,    n, core, pre, parts, i) {
			sub(/\+.*$/, "", s)
			n = index(s, "-")
			if (n > 0) { core = substr(s, 1, n - 1); pre = substr(s, n + 1) }
			else { core = s; pre = "" }
			split(core, parts, ".")
			for (i = 1; i <= 4; i++) C[i] = (i in parts) ? parts[i] + 0 : 0
			return pre
		}
		function cmp_pre(x, y,    nx, ny, xs, ys, i) {
			if (x == "" && y == "") return 0
			if (x == "") return 1
			if (y == "") return -1
			nx = split(x, xs, "."); ny = split(y, ys, ".")
			for (i = 1; i <= nx && i <= ny; i++) {
				if (xs[i] == ys[i]) continue
				if (xs[i] ~ /^[0-9]+$/ && ys[i] ~ /^[0-9]+$/) return (xs[i] + 0 < ys[i] + 0) ? -1 : 1
				if (xs[i] ~ /^[0-9]+$/) return -1
				if (ys[i] ~ /^[0-9]+$/) return 1
				return (xs[i] < ys[i]) ? -1 : 1
			}
			if (nx == ny) return 0
			return (nx < ny) ? -1 : 1
		}
		BEGIN {
			preA = parse(a, A); preB = parse(b, B)
			for (i = 1; i <= 4; i++) {
				if (A[i] != B[i]) exit (A[i] < B[i]) ? 0 : 1
			}
			exit (cmp_pre(preA, preB) < 0) ? 0 : 1
		}'
}

extract_json_string() { # extract_json_string KEY <<< JSON
	local key="$1" match
	match="$(grep -oE "\"${key}\"[[:space:]]*:[[:space:]]*\"[^\"]*\"" | head -n 1 || true)"
	[[ -n "$match" ]] || return 0
	printf '%s\n' "$match" | sed -E 's/^[^:]*:[[:space:]]*"([^"]*)"$/\1/'
}

healthz_body() {
	curl -fsS --connect-timeout 5 --max-time 10 "$LUM_HEALTHZ_URL"
}

rollback_binary() {
	if [[ ! -f "$LUM_BINARY.prev" ]]; then
		log "ERROR: no previous binary at $LUM_BINARY.prev to restore" >&2
		return 1
	fi
	log "Restoring the previous binary from $LUM_BINARY.prev"
	if cp -p "$LUM_BINARY.prev" "$LUM_BINARY.rollback" && mv -f "$LUM_BINARY.rollback" "$LUM_BINARY"; then
		if systemctl restart "$LUM_SERVICE"; then
			log "Previous binary restarted"
			return 0
		fi
		log "ERROR: the previous binary could not be restarted" >&2
	fi
	log "ERROR: restoring the previous binary failed" >&2
	return 1
}

main() {
	if [[ "${EUID:-$(id -u)}" -ne 0 ]]; then
		die "must be run as root"
	fi

	exec 9>"$LOCK_FILE"
	if ! flock -n 9; then
		exit 0
	fi

	local arch
	case "$(uname -m)" in
	x86_64 | amd64) arch=amd64 ;;
	aarch64 | arm64) arch=arm64 ;;
	*) die "unsupported architecture: $(uname -m)" ;;
	esac

	local body current
	if ! body="$(healthz_body 2>/dev/null)"; then
		die "server unreachable at $LUM_HEALTHZ_URL; nothing changed"
	fi
	current="$(printf '%s\n' "$body" | extract_json_string version)"
	[[ -n "$current" ]] || die "no version in the response from $LUM_HEALTHZ_URL; nothing changed"
	if ! is_version "$current"; then
		log "current version is not a release version (got \"$current\"); skipping"
		exit 0
	fi

	local -a headers=(
		-H "Accept: application/vnd.github+json"
		-H "X-GitHub-Api-Version: 2022-11-28"
		-H "User-Agent: lum-self-update"
	)
	if [[ -n "$GITHUB_TOKEN" ]]; then
		headers+=(-H "Authorization: Bearer $GITHUB_TOKEN")
	fi

	local release tag latest
	if ! release="$(curl -fsSL --connect-timeout 10 --max-time 30 "${headers[@]}" \
		"https://api.github.com/repos/$LUM_REPO/releases/latest")"; then
		die "could not read the latest release of $LUM_REPO from GitHub; nothing changed"
	fi
	tag="$(printf '%s\n' "$release" | extract_json_string tag_name)"
	[[ -n "$tag" ]] || die "no tag_name in the GitHub release response; nothing changed"
	if ! is_version "$tag"; then
		die "latest release tag is not a version (got \"$tag\"); nothing changed"
	fi
	latest="$(normalize_version "$tag")"

	if ! version_gt "$current" "$latest"; then
		exit 0
	fi

	log "Update available: $current -> $latest ($tag)"
	TMP="$(mktemp -d)"
	local asset="lum-server-linux-$arch"
	local base="https://github.com/$LUM_REPO/releases/download/$tag"
	if ! curl -fsSL --connect-timeout 10 --max-time 300 -o "$TMP/$asset" "$base/$asset"; then
		die "download failed: $base/$asset; nothing changed"
	fi
	if ! curl -fsSL --connect-timeout 10 --max-time 60 -o "$TMP/SHA256SUMS" "$base/SHA256SUMS"; then
		die "download failed: $base/SHA256SUMS; nothing changed"
	fi
	if ! grep -Eq "[[:space:]]${asset}$" "$TMP/SHA256SUMS"; then
		die "SHA256SUMS has no entry for $asset; nothing changed"
	fi
	if ! (cd "$TMP" && grep -E "[[:space:]]${asset}$" SHA256SUMS | sha256sum -c -); then
		die "checksum verification failed for $asset; nothing changed"
	fi

	[[ -f "$LUM_BINARY" ]] || die "binary not found: $LUM_BINARY"
	if ! cp -p "$LUM_BINARY" "$LUM_BINARY.prev"; then
		die "could not save the previous binary to $LUM_BINARY.prev; nothing changed"
	fi
	if ! install -m 755 "$TMP/$asset" "$LUM_BINARY.new" || ! mv -f "$LUM_BINARY.new" "$LUM_BINARY"; then
		die "could not install the new binary to $LUM_BINARY"
	fi

	log "Restarting $LUM_SERVICE"
	if ! systemctl restart "$LUM_SERVICE"; then
		rollback_binary || true
		die "restart of $LUM_SERVICE failed after installing $latest"
	fi

	local deadline=$((SECONDS + LUM_HEALTHCHECK_TIMEOUT))
	local got=""
	while ((SECONDS < deadline)); do
		if body="$(curl -fsS --connect-timeout 2 --max-time 5 "$LUM_HEALTHZ_URL" 2>/dev/null)" &&
			printf '%s\n' "$body" | grep -Eq '"status"[[:space:]]*:[[:space:]]*"ok"'; then
			got="$(printf '%s\n' "$body" | extract_json_string version)"
			if [[ -n "$got" ]] && [[ "$(normalize_version "$got")" == "$latest" ]]; then
				log "Updated $LUM_SERVICE: $current -> $got"
				exit 0
			fi
		fi
		sleep 2
	done

	log "ERROR: $LUM_SERVICE did not answer with version $latest within ${LUM_HEALTHCHECK_TIMEOUT}s (last version: ${got:-none})" >&2
	journalctl -u "$LUM_SERVICE" -n 20 --no-pager >&2 || true
	rollback_binary || true
	die "update to $latest failed; note that SQLite migrations already applied are not reverted by the binary rollback"
}

main "$@"
