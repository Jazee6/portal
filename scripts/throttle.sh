#!/bin/sh
# 本地验证用：在 macOS 上用 dummynet（dnctl + pf）给 UDP 限速，模拟弱网。需要 sudo。
#   scripts/throttle.sh on [速率] [方向] [网卡]   默认 2Mbit/s、out、默认路由的网卡
#   scripts/throttle.sh off                       解除限速，恢复 /etc/pf.conf
#   scripts/throttle.sh status
# 方向：out 限这台 Mac 发出的包（Mac 做 Host），in 限收到的包（Mac 做观看者），both 两个方向都限。
# 队列长度用环境变量 THROTTLE_QUEUE 指定（包数，默认 100；也可写成 200KBytes 这样的字节数）。
# dummynet 默认只有 50 个包，Host 不做 pacing，大帧一冲就溢出丢包，比真实网络差得多。
# 规则放在独立的 anchor 里，不改 /etc/pf.conf；pf 由本脚本打开时，off 用打开时拿到的 token 关掉，
# 原本就开着的 pf 保持开着。
set -eu

ANCHOR=portal-throttle
PIPE=4242
TOKEN_FILE="${HOME}/.cache/portal-throttle.token"

usage() {
	sed -n '2,10p' "$0" | sed 's/^# \{0,1\}//'
	exit 2
}

default_if() {
	route -n get default 2>/dev/null | awk '/interface:/ { print $2 }'
}

on() {
	rate=${1:-2Mbit/s}
	dir=${2:-out}
	ifc=${3:-$(default_if)}
	[ -n "$ifc" ] || {
		echo "throttle: 找不到默认网卡，请在第三个参数里指定（如 en0）" >&2
		exit 1
	}
	case "$dir" in
	out) rules="dummynet out on $ifc proto udp all pipe $PIPE" ;;
	in) rules="dummynet in on $ifc proto udp all pipe $PIPE" ;;
	both) rules="dummynet out on $ifc proto udp all pipe $PIPE
dummynet in on $ifc proto udp all pipe $PIPE" ;;
	*) usage ;;
	esac
	queue=${THROTTLE_QUEUE:-100}
	sudo dnctl pipe "$PIPE" config bw "$rate" queue "$queue"
	# 在系统规则之后挂上 anchor；/etc/pf.conf 本身不变。
	(cat /etc/pf.conf && printf 'dummynet-anchor "%s"\nanchor "%s"\n' "$ANCHOR" "$ANCHOR") | sudo pfctl -q -f -
	printf '%s\n' "$rules" | sudo pfctl -q -a "$ANCHOR" -f -
	if [ ! -s "$TOKEN_FILE" ]; then
		token=$(sudo pfctl -E 2>&1 | sed -n 's/^Token : //p')
		mkdir -p "$(dirname "$TOKEN_FILE")"
		printf '%s\n' "$token" >"$TOKEN_FILE"
	fi
	echo "throttle: ${ifc} 的 UDP（${dir}）限速 ${rate}，队列 ${queue}；解除：${0} off"
}

off() {
	sudo pfctl -q -a "$ANCHOR" -F all 2>/dev/null || true
	sudo pfctl -q -f /etc/pf.conf
	sudo dnctl -q pipe delete "$PIPE" 2>/dev/null || true
	if [ -s "$TOKEN_FILE" ]; then
		sudo pfctl -X "$(cat "$TOKEN_FILE")" 2>/dev/null || true
	fi
	rm -f "$TOKEN_FILE"
	echo "throttle: 已解除"
}

status() {
	echo "== pipe $PIPE"
	sudo dnctl pipe show "$PIPE" 2>/dev/null || echo "（没有）"
	echo "== anchor $ANCHOR"
	sudo pfctl -a "$ANCHOR" -s dummynet 2>/dev/null || echo "（没有）"
}

[ "$(uname -s)" = Darwin ] || {
	echo "throttle: 只支持 macOS" >&2
	exit 1
}
cmd=${1:-}
[ $# -gt 0 ] && shift
case "$cmd" in
on) on "$@" ;;
off) off ;;
status) status ;;
*) usage ;;
esac
