#!/bin/sh
# Portal 免安装运行脚本（macOS / Linux），由 Beacon 的 /run 提供，代入版本号与源站：
#   curl -fsSL <beacon>/run | sh
#   curl -fsSL <beacon>/run | sh -s -- --no-desktop
# 下载 gzip 压缩的二进制，对照 Release 的 checksums.txt 校验后解压到
# ${XDG_CACHE_HOME:-~/.cache}/portal/<version>/portal 并 exec，参数透传；下载新版本后删除其他版本的缓存。
# 整个脚本包在函数里，下载被截断时不会执行半截命令。
set -eu

PORTAL_VERSION="__PORTAL_VERSION__"
PORTAL_ORIGIN="__PORTAL_ORIGIN__"

fail() {
	echo "portal: $*" >&2
	exit 1
}

detect_os() {
	case "$(uname -s)" in
	Darwin) echo darwin ;;
	Linux) echo linux ;;
	*) fail "unsupported OS: $(uname -s) (on Windows use: irm $PORTAL_ORIGIN/run.ps1 | iex)" ;;
	esac
}

detect_arch() {
	case "$(uname -m)" in
	x86_64 | amd64)
		# Rosetta 下的 shell 报告 x86_64，实际是 Apple Silicon 时用原生版本。
		if [ "$(sysctl -n sysctl.proc_translated 2>/dev/null || true)" = 1 ]; then
			echo arm64
		else
			echo amd64
		fi
		;;
	arm64 | aarch64) echo arm64 ;;
	*) fail "unsupported architecture: $(uname -m)" ;;
	esac
}

download() { # url file
	if command -v curl >/dev/null 2>&1; then
		curl -fsSL --proto '=https,http' -o "$2" "$1"
	elif command -v wget >/dev/null 2>&1; then
		wget -q -O "$2" "$1"
	else
		fail "curl or wget is required"
	fi
}

sha256() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$1" | cut -d ' ' -f 1
	elif command -v shasum >/dev/null 2>&1; then
		shasum -a 256 "$1" | cut -d ' ' -f 1
	else
		fail "sha256sum or shasum is required"
	fi
}

# 删除其他版本的缓存。只删名字像版本号的目录；仍在运行的旧版本不受影响，文件删除后进程照常运行。
clean_old() { # root
	for old in "$1"/*; do
		[ -d "$old" ] || continue
		v=${old##*/}
		[ "$v" != "$PORTAL_VERSION" ] || continue
		case "$v" in
		[0-9]*.[0-9]*.[0-9]*) rm -rf "$old" ;;
		esac
	done
}

main() {
	[ -n "$PORTAL_VERSION" ] || fail "this Beacon has no Host release configured (HOST_VERSION)"
	os=$(detect_os)
	arch=$(detect_arch)
	name="portal-$os-$arch.gz"
	root="${XDG_CACHE_HOME:-$HOME/.cache}/portal"
	dir="$root/$PORTAL_VERSION"
	bin="$dir/portal"

	if [ ! -x "$bin" ]; then
		command -v gzip >/dev/null 2>&1 || fail "gzip is required"
		mkdir -p "$dir"
		gz=$(mktemp "$dir/.portal-gz.XXXXXX")
		tmp=$(mktemp "$dir/.portal.XXXXXX")
		sums=$(mktemp "$dir/.checksums.XXXXXX")
		trap 'rm -f "$gz" "$tmp" "$sums"' EXIT
		echo "portal: downloading $PORTAL_VERSION ($os/$arch)..." >&2
		download "$PORTAL_ORIGIN/dl/$PORTAL_VERSION/checksums.txt" "$sums"
		want=$(awk -v n="$name" '$2 == n || $2 == "*" n { print $1 }' "$sums")
		[ -n "$want" ] || fail "$name not found in checksums.txt"
		download "$PORTAL_ORIGIN/dl/$PORTAL_VERSION/$os/$arch" "$gz"
		got=$(sha256 "$gz")
		[ "$got" = "$want" ] || fail "checksum mismatch for $name (expected $want, got $got)"
		gzip -dc "$gz" >"$tmp" || fail "failed to decompress $name"
		chmod +x "$tmp"
		mv -f "$tmp" "$bin"
		rm -f "$gz" "$sums"
		trap - EXIT
		clean_old "$root"
	fi

	# 没有自行指定时，连接提供这个脚本的 Beacon（自部署时无需再加 --beacon）。
	PORTAL_BEACON="${PORTAL_BEACON:-$PORTAL_ORIGIN}"
	export PORTAL_BEACON
	# curl | sh 时标准输入是脚本本身，终端界面需要从 /dev/tty 读取按键。
	if [ ! -t 0 ] && (: </dev/tty) 2>/dev/null; then
		exec "$bin" "$@" </dev/tty
	fi
	exec "$bin" "$@"
}

main "$@"
