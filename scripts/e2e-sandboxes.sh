#!/bin/sh
# End-to-end test of a FlatPark package's prefix managed from outside the
# package, with two real Flatpak sandboxes and real Wine:
#
#   the package  org.winehq.Wine's sandbox, running our cellar as the
#                package's own (CELLAR_INSIDE_CONFIG stands in for
#                /app/share/cellar/cellar.toml, which that app lacks)
#   Cellar       org.flatpark.Cellar's sandbox, running our cellar in
#                external mode (CELLAR_PACKAGE, CELLAR_PACKAGE_ID, CELLAR_HOME)
#
# The two apps have /tmp each of their own, as a package and Cellar do, so
# neither sees the other's wineserver. Both use org.winehq.Wine's Wine
# (Cellar through its read-only permission on it). Everything is in a
# scratch directory exposed to both; no window opens (no display sockets,
# no DISPLAY), only console programs run (wineboot, reg, tasklist, ping).
# Needs: flatpak with org.winehq.Wine//stable-26.08 and org.flatpark.Cellar.
# Each check prints ok or FAIL; exit 0 when all pass. Takes a few minutes.
set -u

root=$(cd "$(dirname "$0")/.." && pwd)
bin=${CELLAR_BIN:-}
if [ -z "$bin" ]; then
	make -s -C "$root" cli >/dev/null || exit 1
	bin=$root/dist/cellar-cli
fi
for app in org.winehq.Wine org.flatpark.Cellar; do
	flatpak info "$app" >/dev/null 2>&1 || { echo "needs $app installed"; exit 2; }
done

S=$(mktemp -d /tmp/cellar-e2e.XXXXXX)
pkg=$S/pkg/files
data=$S/data
pfx=$data/pfx
cp "$bin" "$S/cellar"
mkdir -p "$pkg/share/cellar" "$pkg/extra" "$data"
cat >"$pkg/share/cellar/cellar.toml" <<'EOF'
# The e2e package: no installer, no fonts; its app is Wine's ping.
locale = "en_US"
font_sets = []

[[apps]]
id = "ping"
name = "Ping"
exe = 'C:\windows\system32\ping.exe'
EOF

NOWIN="--nosocket=x11 --nosocket=wayland --nosocket=fallback-x11 --unset-env=DISPLAY --unset-env=WAYLAND_DISPLAY"
# inside / outside run our cellar in the package's / Cellar's sandbox;
# insh / outsh a shell there, with the same environment.
inenv="--env=CELLAR_INSIDE_CONFIG=$pkg/share/cellar/cellar.toml --env=CELLAR_EXTRA=$pkg/extra --env=CELLAR_HOME=$data"
outenv="--env=CELLAR_PACKAGE=$pkg --env=CELLAR_PACKAGE_ID=org.example.E2E --env=CELLAR_HOME=$data"
# shellcheck disable=SC2086
inside() { flatpak run $NOWIN --filesystem="$S" $inenv --command="$S/cellar" org.winehq.Wine "$@"; }
# shellcheck disable=SC2086
outside() { flatpak run $NOWIN --filesystem="$S" $outenv --command="$S/cellar" org.flatpark.Cellar "$@"; }
# shellcheck disable=SC2086
insh() { flatpak run $NOWIN --filesystem="$S" $inenv --env=S="$S" --env=WINEPREFIX="$pfx" --env=WINEDEBUG=-all --command=sh org.winehq.Wine -c "$1"; }
# shellcheck disable=SC2086
outsh() { flatpak run $NOWIN --filesystem="$S" $outenv --env=S="$S" --command=sh org.flatpark.Cellar -c "$1"; }

cleanup() {
	# Whatever is left of ours, on either side; nothing else.
	for p in $(pgrep -x wineserver) $(pgrep -f 'ping.exe') $(pgrep -f "$S/cellar"); do
		if tr '\0' '\n' <"/proc/$p/environ" 2>/dev/null | grep -qx "WINEPREFIX=$pfx" ||
			tr '\0' '\n' <"/proc/$p/environ" 2>/dev/null | grep -qx "CELLAR_HOME=$data"; then
			kill -9 "$p" 2>/dev/null
		fi
	done
	sleep 1
	rm -rf "$S"
}
trap cleanup EXIT INT TERM

pass=0 fail=0
ok() { pass=$((pass + 1)); echo "ok   $1"; }
bad() {
	fail=$((fail + 1)); echo "FAIL $1"
	for f in "$@"; do [ "$f" != "$1" ] && [ -f "$f" ] && sed 's/^/     /' "$f" | tail -15; done
}

# servers <app id>: how many wineservers serve our prefix in that app's sandbox.
servers() {
	n=0
	for p in $(pgrep -x wineserver); do
		env=$(tr '\0' '\n' <"/proc/$p/environ" 2>/dev/null)
		echo "$env" | grep -qx "WINEPREFIX=$pfx" && echo "$env" | grep -qx "FLATPAK_ID=$1" && n=$((n + 1))
	done
	echo $n
}
PKG=org.winehq.Wine CEL=org.flatpark.Cellar
# until <seconds> <command...>: wait for the command to succeed.
until_() { t=$1; shift; while [ "$t" -gt 0 ]; do "$@" && return 0; sleep 1; t=$((t - 1)); done; return 1; }
up() { [ "$(servers "$1")" -gt 0 ]; }
down() { [ "$(servers "$1")" -eq 0 ]; }
gone() { ! kill -0 "$1" 2>/dev/null; }
# alone: never both sides' servers at once; checked along the way.
alone() { [ "$(servers $PKG)" -eq 0 ] || [ "$(servers $CEL)" -eq 0 ]; }
check_alone() { if alone; then ok "$1: one side's wineserver only"; else bad "$1: wineservers on both sides"; fi; }
# regdpi is LogPixels as the package's Wine reads it. With the package's
# server up it is asked through that instance's agent (cellar wine-proxy):
# a bare wine from another instance of the app would join the server from
# another pid namespace, which is what cellar's agent is there to avoid,
# and the server later signals the wrong pids.
regdpi() {
	insh 'q="reg query \"HKCU\\Control Panel\\Desktop\" /v LogPixels"
		if ls /tmp/.wine-*/server-*/cellar-*.sock >/dev/null 2>&1; then
			eval "\"\$S/cellar\" wine-proxy /app/bin/wine $q"
		else eval "wine $q"; fi 2>/dev/null' | tr -d '\r' | awk '/LogPixels/ {print $3}'
}

echo "scratch: $S"

# 1. The package's first launch sets the prefix up, in its sandbox.
if inside run --exe ping -- -n 1 127.0.0.1 >"$S/1.log" 2>&1 && [ -f "$pfx/system.reg" ] && [ -f "$data/state.json" ]; then
	ok "first launch: the package set its prefix up"
else
	bad "first launch: the package set its prefix up" "$S/1.log"
fi
until_ 20 down $PKG

# 2. The package runs: Cellar sees its processes and changes it through
#    its agent, starts no server of its own, and ends it.
inside run --exe ping -- -n 120 127.0.0.1 >"$S/2.log" 2>&1 &
run2=$!
until_ 60 test -S "$data/agent.sock" && until_ 30 up $PKG
outside ps --json >"$S/2.ps" 2>"$S/2.err"
if grep -qi '"ping.exe"' "$S/2.ps" && down $CEL; then ok "running: ps --json from Cellar sees the package's ping.exe"; else bad "running: ps --json from Cellar" "$S/2.ps" "$S/2.err"; fi
if outside config dpi=144 >"$S/2.cfg" 2>&1 && [ "$(regdpi)" = 0x90 ] && down $CEL; then
	ok "running: config dpi=144 from Cellar is in the running package's registry"
else
	bad "running: config dpi=144 from Cellar (package reads $(regdpi))" "$S/2.cfg"
fi
check_alone "running"
if outside kill >"$S/2.kill" 2>&1 && until_ 30 gone $run2; then ok "running: kill from Cellar ended it"; else bad "running: kill from Cellar" "$S/2.kill" "$S/2.log"; fi
until_ 20 down $PKG

# 3. Not running: Cellar applies here and runs a program; a launch of the
#    package meanwhile waits, starting no server, and goes on after.
if outside config dpi=120 >"$S/3.cfg" 2>&1; then ok "idle: config dpi=120 from Cellar applies here"; else bad "idle: config dpi=120 from Cellar" "$S/3.cfg"; fi
outside run --exe ping -- -n 15 127.0.0.1 >"$S/3.out.log" 2>&1 &
out3=$!
until_ 60 up $CEL
inside run --exe ping -- -n 1 127.0.0.1 >"$S/3.in.log" 2>&1 &
in3=$!
sleep 6
if ! gone $in3 && down $PKG && grep -q -e "Cellar is working on this app" -e "Cellar 正在维护这个应用" "$S/3.in.log"; then
	ok "idle: the package's launch waits while Cellar's program runs, and says so"
else
	bad "idle: the package's launch waits" "$S/3.in.log"
fi
check_alone "idle"
wait $out3
if until_ 60 gone $in3 && wait $in3; then ok "idle: the package's launch goes on once Cellar is done"; else bad "idle: the package's launch goes on" "$S/3.in.log"; fi
until_ 20 down $PKG
if [ "$(regdpi)" = 0x78 ]; then ok "idle: Cellar's dpi=120 is what the package reads"; else bad "idle: the package reads $(regdpi), want 0x78"; fi
until_ 20 down $PKG

# 4. #2, the package's cellar killed (SIGKILL) while its program and
#    server live: the lock stays with them; Cellar starts no server, and
#    gets the prefix only once they are gone.
insh '"$S/cellar" run --exe ping -- -n 120 127.0.0.1 >"$S/4.log" 2>&1 &
	c=$!
	while [ ! -S "$CELLAR_HOME/agent.sock" ]; do sleep 0.2; done
	sleep 1; kill -9 $c; touch "$S/4.killed"
	while [ ! -e "$S/4.stop" ]; do sleep 0.3; done
	wineserver -k' >/dev/null 2>&1 &
sh4=$!
until_ 60 test -e "$S/4.killed"
sleep 1
if ! outside ps --json >"$S/4.ps" 2>&1 && grep -q "takes no requests" "$S/4.ps" && down $CEL && up $PKG; then
	ok "SIGKILL inside: Cellar still sees the package running (its server holds the lock)"
else
	bad "SIGKILL inside: Cellar still sees the package running" "$S/4.ps"
fi
outside config dpi=168 >"$S/4.cfg" 2>&1
outside run --exe ping -- -n 1 127.0.0.1 >"$S/4.run" 2>&1
if down $CEL; then ok "SIGKILL inside: no wineserver started on Cellar's side"; else bad "SIGKILL inside: a wineserver on Cellar's side" "$S/4.cfg"; fi
check_alone "SIGKILL inside"
touch "$S/4.stop"
until_ 30 gone $sh4
until_ 20 down $PKG
if outside ps --json >"$S/4.after" 2>&1 && grep -q '^\[' "$S/4.after"; then ok "SIGKILL inside: with the server gone the lock is free"; else bad "SIGKILL inside: lock free after" "$S/4.after"; fi
until_ 20 down $CEL

# 5. #2, Cellar's cellar killed while its program lives: the package's
#    launch waits for the program, not for the dead cellar.
outsh '"$S/cellar" run --exe ping -- -n 120 127.0.0.1 >"$S/5.log" 2>&1 &
	c=$!
	sleep 8; kill -9 $c; touch "$S/5.killed"
	while [ ! -e "$S/5.stop" ]; do sleep 0.3; done
	"$S/cellar" kill' >"$S/5.sh" 2>&1 &
sh5=$!
until_ 60 test -e "$S/5.killed"
inside run --exe ping -- -n 1 127.0.0.1 >"$S/5.in.log" 2>&1 &
in5=$!
sleep 6
if up $CEL && ! gone $in5 && down $PKG; then
	ok "SIGKILL outside: the package's launch waits while Cellar's orphaned program runs"
else
	bad "SIGKILL outside: the package's launch waits" "$S/5.in.log" "$S/5.log"
fi
check_alone "SIGKILL outside"
touch "$S/5.stop"
until_ 30 gone $sh5
if until_ 60 gone $in5 && wait $in5; then ok "SIGKILL outside: the launch goes on once it is gone"; else bad "SIGKILL outside: the launch goes on" "$S/5.in.log" "$S/5.sh"; fi
until_ 20 down $PKG

# 6. #3, two of Cellar's at once, in one sandbox: A runs a program, B
#    joins with a longer one, then A's cellar is killed and its program
#    ends. B's program (and the server A started) keep the package out
#    until B is done.
outsh '"$S/cellar" run --exe ping -- -n 12 127.0.0.1 >"$S/6.a" 2>&1 &
	a=$!
	sleep 4
	"$S/cellar" run --exe ping -- -n 25 127.0.0.1 >"$S/6.b" 2>&1 &
	b=$!
	sleep 2; kill -9 $a; touch "$S/6.started"
	wait $b; touch "$S/6.bdone"' >"$S/6.sh" 2>&1 &
sh6=$!
until_ 60 test -e "$S/6.started"
if outside ps --json 2>"$S/6.ps.err" | grep -ci '"ping.exe"' | grep -q 2; then ok "two of Cellar's: a third sees both programs on the one server"; else bad "two of Cellar's: ps sees both" "$S/6.ps.err"; fi
sleep 9 # A's ping over, A's cellar long dead
inside run --exe ping -- -n 1 127.0.0.1 >"$S/6.in.log" 2>&1 &
in6=$!
sleep 6
if [ ! -e "$S/6.bdone" ] && ! gone $in6 && down $PKG; then ok "two of Cellar's: A gone, B's program keeps the package out"; else bad "two of Cellar's: B keeps the package out" "$S/6.in.log" "$S/6.b"; fi
check_alone "two of Cellar's"
until_ 60 gone $sh6
if until_ 60 gone $in6 && wait $in6; then ok "two of Cellar's: the package's launch goes on after B"; else bad "two of Cellar's: launch after B" "$S/6.in.log"; fi
until_ 20 down $PKG

# 7. #3, the package running, two applies from Cellar at once: one after
#    the other, both through the agent, and the prefix ends up as the
#    last one left it.
inside run --exe ping -- -n 120 127.0.0.1 >"$S/7.log" 2>&1 &
run7=$!
until_ 60 test -S "$data/agent.sock" && until_ 30 up $PKG
outside config dpi=96 >"$S/7.a" 2>&1 &
pa=$!
outside config dpi=192 >"$S/7.b" 2>&1 &
pb=$!
wait $pa; ra=$?
wait $pb; rb=$?
dpi=$(regdpi)
want=$(sed -n 's/^dpi = //p' "$data/cellar.toml")
if [ $ra -eq 0 ] && [ $rb -eq 0 ] && [ "$(printf '%d' "$dpi")" = "$want" ] && down $CEL; then
	ok "two applies while running: both done, the registry ($dpi) is what cellar.toml says ($want)"
else
	bad "two applies while running (registry $dpi, cellar.toml $want)" "$S/7.a" "$S/7.b"
fi
if outside plan --json 2>/dev/null | grep -q '"changes": \[\]'; then ok "two applies while running: nothing left to apply"; else bad "two applies while running: plan not clean"; fi
outside kill >/dev/null 2>&1
until_ 30 gone $run7
until_ 20 down $PKG

echo "$pass passed, $fail failed"
[ "$fail" -eq 0 ]
