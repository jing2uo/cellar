#!/bin/sh
# Smoke test of the external packaged mode: a package's cellar driving the
# package's prefix from outside the package, as Cellar's Flatpak will. No
# Wine needed: the deploy tree, its extra-data and a runner are fakes in a
# temporary directory, and nothing here starts wine (plan only asks the
# runner its version). Run from anywhere; CELLAR_BIN picks the binary
# (default: make cli). Exit 0 when every check passes.
set -u

root=$(cd "$(dirname "$0")/.." && pwd)
bin=${CELLAR_BIN:-}
if [ -z "$bin" ]; then
	make -s -C "$root" cli >/dev/null || exit 1
	bin=$root/dist/cellar-cli
fi

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT INT TERM
id=com.foobar2000.Foobar2000

# The package as Flatpak deploys it, seen from outside: files/ is its /app.
deploy=$tmp/flatpak/app/$id/x86_64/stable/active/files
mkdir -p "$deploy/share/cellar" "$deploy/extra"
cp "$root/packaging/examples/foobar2000/cellar.toml" "$deploy/share/cellar/cellar.toml"
printf 'MZ not really an installer\n' >"$deploy/extra/foobar2000-setup.exe"

# Its data directory, and a home of its own so nothing real is touched.
home=$tmp/home
data=$home/.var/app/$id/data/cellar
mkdir -p "$data/runners/fake/bin"
cat >"$data/runners/fake/bin/wine" <<'EOF'
#!/bin/sh
[ "$1" = --version ] && echo wine-0.0-fake
exit 0
EOF
cp "$data/runners/fake/bin/wine" "$data/runners/fake/bin/wineserver"
chmod +x "$data/runners/fake/bin/wine" "$data/runners/fake/bin/wineserver"

pass=0 fail=0
ok() { pass=$((pass + 1)); echo "ok   $1"; }
bad() { fail=$((fail + 1)); echo "FAIL $1"; [ -n "${2:-}" ] && sed 's/^/     /' "$2"; }

# cellar runs the package's cellar with only these set, as Cellar would.
run() {
	env -i PATH="$PATH" HOME="$home" XDG_DATA_HOME="$home/.local/share" XDG_CONFIG_HOME="$home/.config" \
		LANG=C.UTF-8 CELLAR_PACKAGE="$deploy" CELLAR_PACKAGE_ID="$id" CELLAR_HOME="$data" \
		"$bin" "$@" >"$tmp/out" 2>"$tmp/err"
}
has() { grep -q -- "$1" "$tmp/out"; }

# Missing variables: a clear error, nothing done, as JSON when asked.
env -i PATH="$PATH" HOME="$home" CELLAR_PACKAGE="$deploy" CELLAR_PACKAGE_ID="$id" "$bin" list --json >"$tmp/out" 2>"$tmp/err"
if [ $? -eq 1 ] && grep -q '"error": ".*missing: CELLAR_HOME' "$tmp/out"; then ok "no CELLAR_HOME: refused, as JSON"; else bad "no CELLAR_HOME: refused, as JSON" "$tmp/out"; fi
env -i PATH="$PATH" HOME="$home" CELLAR_PACKAGE="$deploy" CELLAR_PACKAGE_ID="$id" "$bin" apply --json-lines >"$tmp/out" 2>"$tmp/err"
if [ $? -eq 1 ] && [ "$(wc -l <"$tmp/out")" -eq 1 ] && grep -q '^{"error":".*missing: CELLAR_HOME' "$tmp/out"; then
	ok "no CELLAR_HOME: refused, as a JSON line"
else
	bad "no CELLAR_HOME: refused, as a JSON line" "$tmp/out"
fi

if run list --json && has '"packaged": true' && has "\"id\": \"$id\"" && has "\"name\": \"$id\"" &&
	has '"running": false' && has '"version": "' && has '"state": "new"'; then
	ok "list --json: the package's row"
else
	bad "list --json" "$tmp/out"; cat "$tmp/err"
fi
if [ -f "$data/cellar.toml" ] && cmp -s "$data/package.toml" "$deploy/share/cellar/cellar.toml"; then
	ok "the package's cellar.toml copied in"
else
	bad "the package's cellar.toml copied in"
fi

if run config --json && has '"locale": "en_US"' && has '"runner": ""' && has '"font_sets": \['; then
	ok "config --json"
else
	bad "config --json" "$tmp/out"; cat "$tmp/err"
fi

if run config dpi=144 desktop=1280x720 locale=ja_JP --no-apply &&
	grep -q '^dpi = 144' "$data/cellar.toml" &&
	grep -q '^virtual_desktop = "1280x720"' "$data/cellar.toml" &&
	grep -q '^locale = "ja_JP"' "$data/cellar.toml" &&
	grep -q '^h = "~"' "$data/cellar.toml"; then
	ok "config dpi desktop locale --no-apply: written"
else
	bad "config dpi desktop locale --no-apply" "$data/cellar.toml"; cat "$tmp/err"
fi

cp "$data/cellar.toml" "$tmp/before"
if run config runner=x; then
	bad "config runner=x: refused" "$tmp/out"
elif grep -q 'runner' "$tmp/err" && cmp -s "$tmp/before" "$data/cellar.toml"; then
	ok "config runner=x: refused, cellar.toml untouched"
else
	bad "config runner=x: refused" "$tmp/err"
fi

if run plan --json && has '"op": "install"' && has '"deferred": true' && has '"note": "installs on the app' &&
	has '"needs_idle": false'; then
	ok "plan --json: install pending, on the app's next launch"
else
	bad "plan --json" "$tmp/out"; cat "$tmp/err"
fi

# The package never started: init (and all else) is the package's; apply
# from here makes no prefix.
if run plan --json && has '"op": "init"' && has '"note": "the app sets up its prefix'; then
	ok "plan --json: init left to the app"
else
	bad "plan --json: init left to the app" "$tmp/out"
fi
if ! run apply --json-lines && has '^{"error":".*start it once' && [ ! -e "$data/pfx" ] && [ ! -e "$data/state.json" ]; then
	ok "apply --json-lines: refused, no prefix made"
else
	bad "apply --json-lines: refused, no prefix made" "$tmp/out"; cat "$tmp/err"
fi
# --settings-json: one object, nothing after it.
cp "$data/cellar.toml" "$tmp/before"
printf '%s\n' '{"locale": "de_DE", "font_sets": []}{"dpi": 96}' >"$tmp/settings"
if ! run config --settings-json - --no-apply <"$tmp/settings" && cmp -s "$tmp/before" "$data/cellar.toml"; then
	ok "config --settings-json with trailing data: refused"
else
	bad "config --settings-json with trailing data: refused" "$tmp/err"
fi

# edit --from: saved only if it loads and keeps the runner.
sed 's/^dpi = 144/dpi = 120/' "$data/cellar.toml" >"$tmp/edited"
if run edit --from "$tmp/edited" --no-apply && grep -q '^dpi = 120' "$data/cellar.toml"; then
	ok "edit --from --no-apply: saved"
else
	bad "edit --from --no-apply: saved" "$tmp/err"
fi
cp "$data/cellar.toml" "$tmp/before"
{ echo 'runner = "x"'; cat "$tmp/before"; } >"$tmp/edited"
if ! run edit --from - --no-apply <"$tmp/edited" && grep -q runner "$tmp/err" && cmp -s "$tmp/before" "$data/cellar.toml"; then
	ok "edit --from with a runner: refused"
else
	bad "edit --from with a runner: refused" "$tmp/err"
fi
printf 'dpi = [\n' >"$tmp/edited"
if ! run edit --from "$tmp/edited" --no-apply && cmp -s "$tmp/before" "$data/cellar.toml"; then
	ok "edit --from a broken file: refused"
else
	bad "edit --from a broken file: refused" "$tmp/err"
fi

# Not about the package's prefix: refused.
for c in "new x" "import bottles --list" "runner install kron4ek" "runner rm x" "runner available" "runner" "rm --yes x" "desktop" "extract" "edit"; do
	# shellcheck disable=SC2086
	if run $c; then bad "$c: refused" "$tmp/out"; else ok "$c: refused"; fi
done

# Its runners: listed, and updated when it follows a source (Cellar's
# update button); this one names none, so there is nothing to fetch.
if run runner list --json && has '"runners"'; then ok "runner list --json"; else bad "runner list --json" "$tmp/err"; fi
if run runner update --json && has '"installed": \[\]'; then ok "runner update: nothing followed"; else bad "runner update: nothing followed" "$tmp/err"; fi

if run run; then
	bad "run: refused" "$tmp/out"
elif grep -q 'own launcher' "$tmp/err" && [ ! -d "$data/runs" ]; then
	ok "run: refused"
else
	bad "run: refused" "$tmp/err"
fi
if run run foobar2000; then
	bad "run foobar2000: refused" "$tmp/out"
elif grep -q 'own launcher' "$tmp/err"; then
	ok "run foobar2000: refused"
else
	bad "run foobar2000: refused" "$tmp/err"
fi

# run --exe: the package's apps are the package's; another program is not
# refused as one (here it stops at the missing prefix, before any wine).
if run run --exe 'C:\Program Files\foobar2000\foobar2000.exe'; then
	bad "run --exe the app: refused" "$tmp/out"
elif grep -q 'own launcher' "$tmp/err"; then
	ok "run --exe the app: refused"
else
	bad "run --exe the app: refused" "$tmp/err"
fi
if run run --exe 'C:\Program Files\foobar2000\uninstall.exe'; then
	bad "run --exe another program: stops at the missing prefix" "$tmp/out"
elif grep -q 'start it once' "$tmp/err" && ! grep -q 'own launcher' "$tmp/err"; then
	ok "run --exe another program: allowed (stops at the missing prefix)"
else
	bad "run --exe another program" "$tmp/err"
fi

echo "$pass passed, $fail failed"
[ "$fail" -eq 0 ]
