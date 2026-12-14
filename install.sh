#!/bin/sh
set -eu

REPO="jjakhaia/restic-backup"

if [ "$(uname -s)" != "Linux" ]; then
	echo "ERROR: unsupported OS $(uname -s) (only Linux is supported)" >&2
	exit 1
fi

case "$(uname -m)" in
x86_64 | amd64)
	ARCH="amd64"
	;;
aarch64 | arm64)
	ARCH="arm64"
	;;
*)
	echo "ERROR: unsupported architecture $(uname -m) (supported: amd64, arm64)" >&2
	exit 1
	;;
esac

if [ "$(id -u)" -ne 0 ]; then
	echo "ERROR: please run as root (e.g. sudo sh)" >&2
	exit 1
fi

if ! command -v sha256sum >/dev/null 2>&1; then
	echo "ERROR: sha256sum is required to verify the download" >&2
	exit 1
fi

download() {
	url="$1"
	dest="$2"
	if command -v curl >/dev/null 2>&1; then
		curl -fsSL --proto '=https' --tlsv1.2 -o "$dest" "$url"
	elif command -v wget >/dev/null 2>&1; then
		wget -q --https-only -O "$dest" "$url"
	else
		echo "ERROR: either curl or wget is required" >&2
		exit 1
	fi
}

if [ -n "${VERSION:-}" ]; then
	case "$VERSION" in
	-* | .* | *..*)
		echo "ERROR: invalid VERSION '$VERSION'" >&2
		exit 1
		;;
	*[!A-Za-z0-9._-]*)
		echo "ERROR: invalid VERSION '$VERSION'" >&2
		exit 1
		;;
	esac
	BASE="https://github.com/${REPO}/releases/download/${VERSION}"
else
	BASE="https://github.com/${REPO}/releases/latest/download"
fi

TMPDIR=$(mktemp -d)
trap 'rm -rf "$TMPDIR"' EXIT INT TERM

ASSET="restic-backup_linux_${ARCH}"

echo "==> Downloading ${ASSET} from ${BASE}"
download "${BASE}/${ASSET}" "${TMPDIR}/${ASSET}"
download "${BASE}/SHA256SUMS" "${TMPDIR}/SHA256SUMS"

EXPECTED=$(awk -v f="$ASSET" '$2 == f || $2 == "*" f { print $1; exit }' "${TMPDIR}/SHA256SUMS")
if [ -z "$EXPECTED" ]; then
	echo "ERROR: ${ASSET} not found in SHA256SUMS" >&2
	exit 1
fi

echo "==> Verifying SHA256 checksum"
printf '%s  %s\n' "$EXPECTED" "${TMPDIR}/${ASSET}" | sha256sum -c -

chmod 700 "${TMPDIR}/${ASSET}"

if [ "$#" -eq 0 ]; then
	"${TMPDIR}/${ASSET}" install
else
	"${TMPDIR}/${ASSET}" "$@"
fi
