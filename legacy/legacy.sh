#!/bin/sh
# legacy.sh - run the stock Withings upload daemons in a chroot next to auraOS.
# POSIX sh, busybox-compatible. Runs on the Aura (auraOS host), as root.
#
#   legacy.sh start | stop | restart | status | check | shell
#
# Run by hand over SSH first with a fallback recovery path available.
#
# Layout
#   $ROOT   /media/legacy/root   trimmed stock 1301 root (legacy-root.tar), may stay READ-ONLY
#   $STATE  /data/legacy         small rw state: config-user/ userfs/ board-secret legacy.conf
#   $RUN    /run/legacy          pid files of this script (tmpfs)
#
# What runs (in this order):  dbus-daemon (private, socket inside the chroot)
#                             sessiond  msensor  [sonometer]  [wsmd]  logevent
# What never runs because it is not in the chroot at all: nm, wpa_supplicant, udhcpc, wppd,
# wppBridged (TCP 7685), avahi, xmppd, updated, mmid, screend, seqmand, timed, bluetooth.
#
# Isolation
#   - private /dev (tmpfs) with null/zero/full/random/urandom/tty only: no input, i2c, mtd, ubi,
#     rtc, watchdog, ttyAPP0 nodes, so the daemons cannot open touch, display, flash or
#     Bluetooth. No /dev/log, so their syslog output (it contains the device secret and
#     session ids) is dropped unless LEGACY_LOG=1.
#   - /sys is bound read-only (LEDs cannot be written) unless LEGACY_PAD=1.
#   - no network namespace or packet filter exists in this kernel; the control is "nothing in
#     the chroot listens". "status" prints the listening sockets; the watcher stops everything
#     if TCP 7685 ever appears.
#
# Options: /data/legacy/legacy.conf (shell syntax), all default 0:
#   LEGACY_SONOMETER=1  also run sonometer (noise level). It holds the microphone, so aurad's
#                       own sound-level sampling fails while it runs. Also give it /dev/snd.
#   LEGACY_PAD=1        also run wsmd (USB sleep pad): rw /sys, hidraw + usb nodes mirrored.
#   LEGACY_LOG=1        run a syslogd inside the chroot, log to $ROOT/tmp/messages (tmpfs).
#   LEGACY_APP=1        Health Mate app control (default 1): run the stock xmppd (the
#                       Withings cloud chat link the app uses) and wppBridged from $STATE/app, bound
#                       read-only at $ROOT/mnt. wppBridged hands app messages to /tmp/wpp_datagram.sock,
#                       which aurad serves (hmbridge.go); wppd and timed never run. wppBridged also opens
#                       TCP 7685 (hard-coded, all interfaces); $STATE/app/lib/bindlocal.so (LD_PRELOAD,
#                       source legacy/bindlocal/bindlocal.c) moves it to 127.0.0.1. Nothing
#                       serves /tmp/wpp_stream.sock, so it only accepts and closes. The guard stops the
#                       chroot on a wpp_stream.sock server, a wppd/timed/mmid/nm process, or 7685 on any
#                       address other than 127.0.0.1.
#   LEGACY_MSENSOR=1    use the stock msensor for temperature and light (default 0). Its heat
#                       compensation assumes the stock lamp and display: under auraOS it reads
#                       several degrees high. By default the watcher instead
#                       sends aurad's corrected readings (debug API 127.0.0.1:8099/state) as the
#                       same msensor D-Bus signals every ENV_PERIOD seconds.

set -u

ROOT=${LEGACY_ROOT:-/media/legacy/root}
STATE=${LEGACY_STATE:-/data/legacy}
RUN=/run/legacy
STOCKCFG=/data/etc/config/user          # old stock libconf "static" tree (read, never written)
WSHOST='scalews.withings.net/cgi-bin'   # U-Boot env board/wshost
FWVER=1301                              # mkconf hard-codes 0x515
WATCH_PERIOD=15
RESTART_MIN=30

LEGACY_SONOMETER=0
LEGACY_PAD=0
LEGACY_LOG=0
LEGACY_MSENSOR=0
LEGACY_APP=1
# The daemons run as this uid/gid, not root (root in a chroot is not contained). 0 = as root.
LEGACY_UID=1100
LEGACY_GID=1100
DROPCHROOT=/usr/libexec/dropchroot
APPDIR=$STATE/app
ENV_PERIOD=60
AURAD_STATE=http://127.0.0.1:8099/state
[ -f "$STATE/legacy.conf" ] && . "$STATE/legacy.conf"

CHENV="PATH=/usr/bin:/usr/sbin:/bin:/sbin LD_LIBRARY_PATH=/usr/local/lib:/usr/lib:/lib \
ALSA_CONFIG_PATH=/usr/share/alsa/alsa.conf CURL_CA_BUNDLE=/tmp/withings-certs.bundle HOME=/root"

say()  { echo "legacy: $*"; }
die()  { echo "legacy: ERROR: $*" >&2; exit 1; }
ismnt() { grep -q " $1 " /proc/mounts; }

chr_cmd() { # the command that enters the chroot: as the daemon uid unless LEGACY_UID=0 (or no helper)
	if [ "$LEGACY_UID" != 0 ] && [ -x "$DROPCHROOT" ]; then
		echo "$DROPCHROOT $ROOT $LEGACY_UID $LEGACY_GID"
	else
		echo "chroot $ROOT"
	fi
}

own_rw() { # give the daemon uid the places they write (tmpfs mounts and their /data state)
	[ "$LEGACY_UID" != 0 ] || return 0
	chown -R "$LEGACY_UID:$LEGACY_GID" "$ROOT/var" "$ROOT/etc/config/board" "$ROOT/etc/config/runtime" \
		"$STATE/config-user" "$STATE/userfs" 2>/dev/null
	# the app daemons and their libraries (stock binaries, root-owned, mounted read-only): readable, not writable
	[ -d "$APPDIR" ] && chmod -R go+rX,go-w "$APPDIR"
	# files write_board put in the chroot's /tmp (resolv.conf, the CA bundle) are root-only: hand them over
	find "$ROOT/tmp" -mindepth 1 -maxdepth 1 ! -type s -exec chown "$LEGACY_UID:$LEGACY_GID" {} + 2>/dev/null
	# The private dbus-daemon stays root (unprivileged it drops Hello). It is reachable only
	# from inside the chroot. It looks the caller's uid up in the chroot's passwd/group (read-only media): give it
	# copies that know the daemon user, or it silently drops their connections.
	for f in passwd group; do
		ismnt "$ROOT/etc/$f" && continue
		cp "$ROOT/etc/$f" "$RUN/$f"
		if [ $f = passwd ]; then echo "withings:x:$LEGACY_UID:$LEGACY_GID:Withings daemons:/tmp:/bin/false" >> "$RUN/$f"
		else echo "withings:x:$LEGACY_GID:" >> "$RUN/$f"; fi
		chmod 644 "$RUN/$f"
		mount -o bind "$RUN/$f" "$ROOT/etc/$f"
	done
}

inroot() { # run a command inside the chroot with the stock environment
	# shellcheck disable=SC2086
	chroot "$ROOT" /usr/bin/env -i $CHENV "$@"
}

# ---- libconf files: "INT:<n>\n\0" and "STRING:<s>" (format verified by hexdump of the stock tree)
conf_int() { # dir key value
	mkdir -p "$(dirname "$1/$2")"
	printf 'INT:%s\n\000' "$3" > "$1/$2"
}
conf_str() { # dir key value
	mkdir -p "$(dirname "$1/$2")"
	printf 'STRING:%s' "$3" > "$1/$2"
}

cmdline_get() { # print value of key=value from /proc/cmdline
	tr ' ' '\n' < /proc/cmdline | sed -n "s/^$1=//p" | head -n 1
}

mac_plus1() { # aa:bb:cc:dd:ee:ff -> +1 on the last octet (stock: bt mac = wifi mac + 1)
	last=$(echo "$1" | cut -d: -f6)
	n=$(( (0x$last + 1) & 255 ))
	printf '%s:%02x\n' "$(echo "$1" | cut -d: -f1-5)" "$n"
}

have_net() { ip route 2>/dev/null | grep -q '^default '; }

chroot_pids() { # every process whose root directory is $ROOT
	for p in /proc/[0-9]*; do
		[ "$(readlink "$p/root" 2>/dev/null)" = "$ROOT" ] && echo "${p#/proc/}"
	done
}

# ---------------------------------------------------------------------------------------------
do_check() {
	rc=0
	[ "$(id -u)" = 0 ] || { say "must run as root"; rc=1; }
	[ -f "$ROOT/.legacy-root" ] || { say "no chroot at $ROOT (unpack legacy-root.tar there)"; rc=1; }
	[ -x "$ROOT/usr/bin/sessiond" ] || { say "sessiond missing in $ROOT"; rc=1; }
	for bad in usr/bin/nm usr/bin/wppd usr/bin/wppBridged usr/bin/updated usr/bin/mmid usr/bin/mkconf; do
		[ -e "$ROOT/$bad" ] && { say "refusing: $bad is present in the chroot"; rc=1; }
	done
	if [ ! -s "$STATE/board-secret" ]; then
		say "missing $STATE/board-secret (U-Boot env key board/secret, one line, mode 600)"; rc=1
	fi
	[ -d "$STOCKCFG" ] || [ -d "$STATE/config-user/time" ] || { say "no stock config tree at $STOCKCFG"; rc=1; }
	mac=$(cmdline_get mac_addr)
	[ -n "$mac" ] || { say "no mac_addr= on kernel command line"; rc=1; }
	[ -n "$(cmdline_get mfgid)" ] || { say "no mfgid= on kernel command line"; rc=1; }
	[ "$(date +%Y)" -ge 2025 ] || { say "system clock not set (year $(date +%Y))"; rc=1; }
	if netstat -ltn 2>/dev/null | grep -q ':7685 '; then say "TCP 7685 is already listening"; rc=1; fi
	return $rc
}

# ---------------------------------------------------------------------------------------------
init_state() {
	mkdir -p "$STATE/config-user" "$STATE/userfs" "$RUN"
	chmod 700 "$STATE"
	# One-time copy of the stock "static" keys the daemons use. The nm/ subtree (WiFi keys) and
	# mmi/ camera/ syslogd/ updated/ are deliberately not copied.
	if [ ! -d "$STATE/config-user/time" ]; then
		for d in time settings sensor wsm; do
			[ -d "$STOCKCFG/$d" ] && cp -a "$STOCKCFG/$d" "$STATE/config-user/"
		done
		[ -f "$STOCKCFG/configured" ] && cp -a "$STOCKCFG/configured" "$STATE/config-user/"
		say "copied stock config (time settings sensor wsm) to $STATE/config-user"
	fi
}

do_mounts() {
	ismnt "$ROOT/tmp" || mount -t tmpfs -o size=4m,mode=1777 legacy-tmp "$ROOT/tmp" || return 1
	ismnt "$ROOT/var" || mount -t tmpfs -o size=1m,mode=755 legacy-var "$ROOT/var" || return 1
	mkdir -p "$ROOT/var/run/dbus" "$ROOT/var/lib/dbus" "$ROOT/var/log" "$ROOT/var/lock" "$ROOT/var/tmp"
	ismnt "$ROOT/run" || mount -o bind "$ROOT/var/run" "$ROOT/run" || return 1
	ismnt "$ROOT/dev" || mount -t tmpfs -o size=64k,mode=755 legacy-dev "$ROOT/dev" || return 1
	ismnt "$ROOT/proc" || mount -t proc proc "$ROOT/proc" || return 1
	if ! ismnt "$ROOT/sys"; then
		mount -o bind /sys "$ROOT/sys" || return 1
		if [ "$LEGACY_PAD" != 1 ]; then
			mount -o remount,ro,bind "$ROOT/sys" || return 1
		fi
	fi
	ismnt "$ROOT/etc/config/board" || mount -t tmpfs -o size=64k,mode=755 legacy-board "$ROOT/etc/config/board" || return 1
	ismnt "$ROOT/etc/config/runtime" || mount -t tmpfs -o size=256k,mode=755 legacy-runtime "$ROOT/etc/config/runtime" || return 1
	ismnt "$ROOT/etc/config/user" || mount -o bind "$STATE/config-user" "$ROOT/etc/config/user" || return 1
	ismnt "$ROOT/etc/userfs" || mount -o bind "$STATE/userfs" "$ROOT/etc/userfs" || return 1
	if [ "$LEGACY_APP" = 1 ] && [ -x "$APPDIR/bin/xmppd" ] && ! ismnt "$ROOT/mnt"; then
		mount -o bind "$APPDIR" "$ROOT/mnt" && mount -o remount,ro,bind "$ROOT/mnt" || return 1
	fi
	return 0
}

do_umounts() {
	for m in etc/passwd etc/group mnt etc/userfs etc/config/user etc/config/runtime etc/config/board sys proc dev run var tmp; do
		if ismnt "$ROOT/$m"; then
			umount "$ROOT/$m" 2>/dev/null || umount -l "$ROOT/$m" 2>/dev/null || say "could not unmount $ROOT/$m"
		fi
	done
}

make_dev() {
	d="$ROOT/dev"
	[ -c "$d/null" ]    || mknod -m 666 "$d/null" c 1 3
	[ -c "$d/zero" ]    || mknod -m 666 "$d/zero" c 1 5
	[ -c "$d/full" ]    || mknod -m 666 "$d/full" c 1 7
	[ -c "$d/random" ]  || mknod -m 444 "$d/random" c 1 8
	[ -c "$d/urandom" ] || mknod -m 444 "$d/urandom" c 1 9
	[ -c "$d/tty" ]     || mknod -m 666 "$d/tty" c 5 0
	if [ "$LEGACY_SONOMETER" = 1 ] && [ ! -d "$d/snd" ]; then
		cp -a /dev/snd "$d/snd"
	fi
}

sync_pad_nodes() { # LEGACY_PAD=1 only: mirror hidraw and usb device nodes, tell wsmd about changes
	d="$ROOT/dev"
	# usb device nodes for libusb: /dev/bus/usb/BBB/DDD
	for s in /sys/bus/usb/devices/*; do
		[ -f "$s/dev" ] && [ -f "$s/busnum" ] && [ -f "$s/devnum" ] || continue
		node=$(printf '%s/bus/usb/%03d/%03d' "$d" "$(cat "$s/busnum")" "$(cat "$s/devnum")")
		if [ ! -c "$node" ]; then
			mkdir -p "$(dirname "$node")"
			mm=$(cat "$s/dev")
			mknod -m 660 "$node" c "${mm%%:*}" "${mm##*:}"
		fi
	done
	# hidraw nodes: add new ones, drop vanished ones
	for s in /sys/class/hidraw/hidraw*; do
		[ -f "$s/dev" ] || continue
		n=${s##*/}
		if [ ! -c "$d/$n" ]; then
			mm=$(cat "$s/dev")
			mknod -m 660 "$d/$n" c "${mm%%:*}" "${mm##*:}"
			[ -f "$RUN/wsmd.pid" ] && inroot /usr/bin/hidraw_detect "/dev/$n" 0 >/dev/null 2>&1
		fi
	done
	for f in "$d"/hidraw*; do
		[ -c "$f" ] || continue
		n=${f##*/}
		if [ ! -e "/sys/class/hidraw/$n" ]; then
			[ -f "$RUN/wsmd.pid" ] && inroot /usr/bin/hidraw_detect "/dev/$n" 1 >/dev/null 2>&1
			# no rm in this script on purpose: move the stale node aside inside the tmpfs
			mkdir -p "$d/.gone" && mv -f "$f" "$d/.gone/$n"
		fi
	done
}

write_board() {
	b="$ROOT/etc/config/board"; r="$ROOT/etc/config/runtime"
	mac=$(cmdline_get mac_addr | tr 'A-F' 'a-f')
	mfg=$(cmdline_get mfgid); urev=$(cmdline_get ubootrev)
	conf_str "$b" product 'WSD'
	conf_str "$b" vendor 'Withings'
	conf_str "$b" customer_product 'Withings Aura'
	conf_int "$b" bootloader1_version -1
	conf_int "$b" bootloader2_version "$(printf "%d" "${urev:-0}")"
	conf_int "$b" firmware_version "$FWVER"
	conf_str "$b" mac_addr "$mac"
	conf_str "$b" mac_addr_wifi "$mac"
	conf_str "$b" mac_addr_bt "$(mac_plus1 "$mac")"
	conf_int "$b" mfgid "$(printf "%d" "$mfg")"
	conf_str "$b" wshost "$WSHOST"
	conf_str "$b" pbhost '192.168.0.19:80/cgi-bin'      # vendor mkconf default; not used by these daemons
	( umask 077; printf 'STRING:%s' "$(tr -d '\r\n' < "$STATE/board-secret")" > "$b/secret" )
	conf_str "$r" presence/fwhost 'fwd.withings.com'    # mkconf defaults (host no longer resolves)
	conf_int "$r" presence/fwport 1935
	# The lamp is aurad's. msensor skips temperature for 30 min after either key is 1; aurad (or
	# a hook) may write INT:1 here while the lamp is on. Default: "off".
	conf_int "$r" mmi/light 0
	conf_int "$r" mmi/status 0
	# Clock: the host is NTP-synced, so declare the time as set (2 = "by webservice").
	conf_int "$r" time/timeSetBy 2
	if have_net; then conf_int "$r" network/running 1; else conf_int "$r" network/running 0; fi
	cp /etc/resolv.conf "$ROOT/tmp/resolv.conf" 2>/dev/null
}

spawn() { # name command...   (stdout/stderr dropped: they carry secrets and never stop)
	name=$1; shift
	# shellcheck disable=SC2086
	nice -n 10 $(chr_cmd) /usr/bin/env -i $CHENV "$@" >/dev/null 2>&1 &
	echo $! > "$RUN/$name.pid"
	date +%s > "$RUN/$name.started"
}

alive() { # name
	[ -f "$RUN/$1.pid" ] || return 1
	p=$(cat "$RUN/$1.pid")
	[ -d "/proc/$p" ] && [ "$(readlink "/proc/$p/root" 2>/dev/null)" = "$ROOT" ]
}

daemons() {
	echo sessiond
	[ "$LEGACY_MSENSOR" = 1 ] && echo msensor
	[ "$LEGACY_SONOMETER" = 1 ] && echo sonometer
	[ "$LEGACY_PAD" = 1 ] && echo wsmd
	echo logevent
	if [ "$LEGACY_APP" = 1 ] && [ -x "$APPDIR/bin/xmppd" ]; then echo xmppd; echo wppBridged; fi
}

start_dbus() {
	inroot /bin/dbus-uuidgen --ensure >/dev/null 2>&1
	# stock: dbus-launch --config-file=/etc/dbus.conf ; the config forks and writes /var/run/dbus/pid
	inroot /bin/dbus-daemon --config-file=/etc/dbus.conf >/dev/null 2>&1
	i=0
	while [ ! -S "$ROOT/var/run/dbus/system_bus_socket" ]; do
		i=$((i + 1)); [ $i -gt 20 ] && return 1
		sleep 1
	done
	return 0
}

app_env() { # the stock environment with the app daemons' extra libraries first
	echo "$CHENV" | sed -e 's#PATH=/usr/bin#PATH=/mnt/bin:/usr/bin#' -e 's#LD_LIBRARY_PATH=#LD_LIBRARY_PATH=/mnt/lib:#'
}

# app_guard: true if something would answer app commands on the LAN path or the stock handlers run
app_guard_tripped() {
	[ -S "$ROOT/tmp/wpp_stream.sock" ] && return 0
	# 7685 must be on 127.0.0.1 only; on any other address the shim failed
	netstat -ltn 2>/dev/null | awk '{print $4}' | grep ':7685$' | grep -qv '^127\.0\.0\.1:' && return 0
	for p in /proc/[0-9]*; do
		[ "$(readlink "$p/root" 2>/dev/null)" = "$ROOT" ] || continue
		case "$(cat "$p/comm" 2>/dev/null)" in wppd|timed|mmid|nm) return 0 ;; esac
	done
	return 1
}

start_one() {
	case "$1" in
		wsmd) mkdir -p "$ROOT/tmp/dblib_dump"; spawn wsmd /usr/bin/wsmd ;;
		xmppd|wppBridged)
			name=$1
			# shellcheck disable=SC2086
			pre=""
			# wppBridged's hard-coded TCP 7685 goes to 127.0.0.1 only (bindlocal.so rewrites that one bind)
			[ "$name" = wppBridged ] && pre="LD_PRELOAD=/mnt/lib/bindlocal.so"
			nice -n 10 $(chr_cmd) /usr/bin/env -i $(app_env) $pre "/mnt/bin/$name" >/dev/null 2>&1 &
			echo $! > "$RUN/$name.pid"
			date +%s > "$RUN/$name.started" ;;
		*)    spawn "$1" "/usr/bin/$1" ;;
	esac
}

# feed_env: aurad's temperature (C) and light (lux) to logevent, in msensor's signal format:
# two int32, value then unix time; logevent stores type 12 in 1e-4 C and type 56 in 1e-3 lux.
feed_env() {
	s=$(wget -qO- -T 5 "$AURAD_STATE" 2>/dev/null) || return 0
	now=$(date +%s)
	t=$(echo "$s" | sed -n 's/.*"temp":\(-\{0,1\}[0-9][0-9.]*\).*/\1/p')
	l=$(echo "$s" | sed -n 's/.*"lux":\([0-9][0-9.e+-]*\).*/\1/p')
	# 0 = aurad has no reading yet; a room never reads exactly 0.0 C
	if [ -n "$t" ] && [ "$t" != 0 ]; then
		inroot /bin/dbus-send --system --type=signal /com/withings/msensor \
			com.withings.msensor.temperature_signal "int32:$(awk "BEGIN{printf \"%d\", $t*10000}")" "int32:$now" >/dev/null 2>&1
	fi
	if [ -n "$l" ]; then
		inroot /bin/dbus-send --system --type=signal /com/withings/msensor \
			com.withings.msensor.ambientlight_signal "int32:$(awk "BEGIN{printf \"%d\", $l*1000}")" "int32:$now" >/dev/null 2>&1
	fi
	return 0
}

watch_loop() {
	trap 'exit 0' TERM INT
	net=$(have_net && echo 1 || echo 0)
	envt=0
	while :; do
		sleep "$WATCH_PERIOD"
		if [ "$LEGACY_MSENSOR" != 1 ]; then
			envt=$((envt + WATCH_PERIOD))
			if [ "$envt" -ge "$ENV_PERIOD" ]; then envt=0; feed_env; fi
		fi
		# fail closed: nothing may answer app commands from the LAN (see LEGACY_APP)
		if [ "$LEGACY_APP" = 1 ] && app_guard_tripped; then
			logger -t legacy "LAN app path or stock WPP handler appeared: stopping the legacy chroot"
			"$0" stop >/dev/null 2>&1 &
			exit 1
		fi
		if [ "$LEGACY_APP" != 1 ] && netstat -ltn 2>/dev/null | grep -q ':7685 '; then
			logger -t legacy "TCP 7685 is listening: stopping the legacy chroot"
			"$0" stop >/dev/null 2>&1 &
			exit 1
		fi
		# network state and resolver, as nm would have published them
		now=$(have_net && echo 1 || echo 0)
		if [ "$now" != "$net" ]; then
			net=$now
			inroot /usr/bin/confutil -s runtime/network/running -t int -v "$net" >/dev/null 2>&1
		fi
		cmp -s /etc/resolv.conf "$ROOT/tmp/resolv.conf" 2>/dev/null || cp /etc/resolv.conf "$ROOT/tmp/resolv.conf" 2>/dev/null
		[ "$LEGACY_PAD" = 1 ] && sync_pad_nodes
		# restart anything that died, not more often than every RESTART_MIN seconds
		for d in $(daemons); do
			alive "$d" && continue
			last=$(cat "$RUN/$d.started" 2>/dev/null || echo 0)
			[ $(( $(date +%s) - last )) -ge "$RESTART_MIN" ] || continue
			logger -t legacy "$d is not running, starting it"
			start_one "$d"
		done
	done
}

do_start() {
	do_check || die "pre-flight check failed, nothing started"
	if [ -f "$RUN/watch.pid" ] && [ -d "/proc/$(cat "$RUN/watch.pid")" ]; then
		die "already running (watcher pid $(cat "$RUN/watch.pid"))"
	fi
	init_state
	do_mounts || { do_umounts; die "mount failed, rolled back"; }
	make_dev
	write_board
	own_rw
	if [ "$LEGACY_LOG" = 1 ]; then
		# private /dev, so this syslogd owns $ROOT/dev/log only; 256 KiB + 1 rotation in tmpfs
		inroot /sbin/syslogd -S -s 256 -b 1 -O /tmp/messages
	fi
	start_dbus || { do_stop; die "private dbus-daemon did not come up"; }
	[ "$LEGACY_PAD" = 1 ] && sync_pad_nodes
	for d in $(daemons); do
		start_one "$d"
		sleep 2
	done
	"$0" _watch >/dev/null 2>&1 &
	echo $! > "$RUN/watch.pid"
	say "started: dbus $(daemons | tr '\n' ' ')"
	say "first environment upload is due about 10 minutes after start, then every ~3 hours"
}

do_stop() {
	if [ -f "$RUN/watch.pid" ]; then
		kill "$(cat "$RUN/watch.pid")" 2>/dev/null
		mv -f "$RUN/watch.pid" "$RUN/watch.pid.old" 2>/dev/null
	fi
	pids=$(chroot_pids)
	# shellcheck disable=SC2086
	[ -n "$pids" ] && kill $pids 2>/dev/null
	i=0
	while [ -n "$(chroot_pids)" ] && [ $i -lt 10 ]; do sleep 1; i=$((i + 1)); done
	pids=$(chroot_pids)
	# shellcheck disable=SC2086
	[ -n "$pids" ] && kill -9 $pids 2>/dev/null && sleep 1
	do_umounts
	say "stopped"
}

do_status() {
	if [ -f "$RUN/watch.pid" ] && [ -d "/proc/$(cat "$RUN/watch.pid")" ]; then
		say "watcher running (pid $(cat "$RUN/watch.pid"))"
	else
		say "watcher not running"
	fi
	for d in $(daemons); do
		if alive "$d"; then say "$d running (pid $(cat "$RUN/$d.pid"))"; else say "$d NOT running"; fi
	done
	say "processes rooted in $ROOT: $(chroot_pids | tr '\n' ' ')"
	say "mounts:"; grep " $ROOT" /proc/mounts | cut -d' ' -f2,3,4
	say "listening sockets on the whole device (expect ssh and aurad's own only):"
	netstat -ltnu 2>/dev/null | sed -n '3,$p'
	if [ -f "$ROOT/etc/config/runtime/network/running" ]; then
		say "runtime/network/running = $(tr -d '\000' < "$ROOT/etc/config/runtime/network/running")"
	fi
	if [ -f "$ROOT/etc/config/runtime/presence/sessionid" ]; then
		say "session: present (value not shown)"
	else
		say "session: none yet"
	fi
	[ -f "$STATE/userfs/measure.db" ] && say "measure.db: $(ls -l "$STATE/userfs/measure.db" | awk '{print $5, $6, $7, $8}')"
	return 0
}

case "${1:-}" in
	start)   do_start ;;
	stop)    do_stop ;;
	restart) do_stop; sleep 2; do_start ;;
	status)  do_status ;;
	check)   do_check && say "check OK" ;;
	shell)   ismnt "$ROOT/proc" || die "not started (mounts missing)"; inroot /bin/sh ;;
	_watch)  watch_loop ;;
	*)       echo "usage: $0 start|stop|restart|status|check|shell" >&2; exit 2 ;;
esac
