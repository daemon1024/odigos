#!/bin/sh
# K3 check: binary profiles from real processes. Runs in the privileged build
# container (make profiles), with Mitigations from a file, so profiles are
# printed instead of written to a cluster (lego-ebpf's scripts/kind-profiles.sh does that).
# It shows that
#   - two processes of one binary give one profile, and the binary is read once,
#   - a profile names only the functions the rules attach to, present or not,
#   - a stripped Go binary still has its functions, from the pclntab,
#   - a rule on another function adds it to the profile,
#   - a binary replaced on disk gives new processes a new profile, and a build
#     made for the old binary is stale for them but still fits the old process.
set -eu

BUILD=${BUILD:-build}
AGENT=$BUILD/mitigation
W=$(mktemp -d /tmp/k3.XXXXXX)
OUT=$W/out
# The agent logs JSON lines on standard output, among the profiles.
LOG=$OUT
pids=""
cleanup() {
	for p in $pids; do kill "$p" 2>/dev/null || true; done
	wait 2>/dev/null || true
	rm -rf "$W"
}
trap cleanup EXIT

failed=0
pass() { echo "ok    $*"; }
fail() { echo "FAIL  $*"; failed=1; }

# expect DESCRIPTION REGEX [FILE]: wait up to 10s for a line that matches.
expect() {
	i=0
	while [ "$i" -lt 100 ]; do
		if grep -Eq -- "$2" "${3:-$OUT}"; then
			pass "$1"
			return
		fi
		sleep 0.1
		i=$((i + 1))
	done
	fail "$1: no line matching /$2/ in ${3:-$OUT} within 10s"
}

# count DESCRIPTION N REGEX [FILE]: exactly N lines match, now.
count() {
	n=$(grep -Ec -- "$3" "${4:-$OUT}" || true)
	if [ "$n" = "$2" ]; then pass "$1"; else fail "$1: $n lines match /$3/, want $2"; fi
}

# status DESCRIPTION WANT COMMAND...: the command exits with WANT.
status() {
	desc=$1 want=$2
	shift 2
	set +e
	"$@" >"$W/status.out" 2>&1
	got=$?
	set -e
	if [ "$got" = "$want" ]; then pass "$desc"; else fail "$desc: exit $got, want $want: $(cat "$W/status.out")"; fi
}

start() {
	"$@" &
	LAST=$!
	pids="$pids $LAST"
}

digest() { sha256sum "$1" | cut -c1-64; }

# mitigations: three Mitigations, one per line of NAME PATH FUNCTION...
mitigations() {
	: >"$W/mitigations.yaml"
	while read -r name path fns; do
		{
			echo "---"
			echo "apiVersion: mitigation.odigos.io/v1alpha1"
			echo "kind: Mitigation"
			echo "metadata: { name: $name }"
			echo "spec:"
			echo "  match: [{ binaryPath: $path }]"
			echo "  rules:"
			id=1
			for fn in $fns; do
				echo "    - { id: $id, name: r$id, function: $fn, then: { audit: {} } }"
				id=$((id + 1))
			done
		} >>"$W/mitigations.yaml"
	done
}

# runtime-detector attaches to tracepoints, which need tracefs.
if [ ! -e /sys/kernel/tracing/events ] && [ ! -e /sys/kernel/debug/tracing/events ]; then
	mount -t tracefs tracefs /sys/kernel/tracing 2>/dev/null || true
fi

mkdir -p "$W/bin"
APP=$W/bin/app
SLIM=$W/bin/slim
cp "$BUILD/testproc" "$APP"
cp "$BUILD/testproc-stripped" "$SLIM"
mitigations <<EOF
tool $APP main.main main.notThere
audit $APP main.execveat
slim $SLIM main.main
EOF

start "$APP" sleep
P1=$LAST
start "$APP" sleep
P2=$LAST
start "$SLIM" sleep
S=$LAST

"$AGENT" -reconcile 2s "$W/mitigations.yaml" >"$OUT" 2>&1 &
AGENT_PID=$!
pids="$pids $AGENT_PID"
i=0
until grep -q 'process events ready' "$LOG"; do
	i=$((i + 1))
	if [ "$i" -gt 100 ] || ! kill -0 "$AGENT_PID" 2>/dev/null; then
		echo "FAIL  the agent did not start:"
		cat "$LOG"
		exit 1
	fi
	sleep 0.1
done
pass "the agent is up"

D1=$(digest "$APP")
N1=sha256-$(echo "$D1" | cut -c1-32)
DS=$(digest "$SLIM")
NS=sha256-$(echo "$DS" | cut -c1-32)
ARCH=$(go env GOARCH)

echo "== one binary, two processes"
expect "both processes matched" "^matched pid=$P2 .* mitigations=audit,tool "
expect "one profile, with the functions the rules name and no others" \
	"^profile name=$N1 digest=sha256:$D1 arch=$ARCH go=go[0-9.]+ build-id=[^ ]+ debug=DWARF functions=main.execveat@0x[0-9a-f]+,main.main@0x[0-9a-f]+,!main.notThere types=[1-9][0-9]* constants=[0-9]+ owners=audit,tool$"
count "printed once" 1 "^profile name=$N1 "
count "read once" 1 "\"msg\":\"binary read\".*\"digest\":\"sha256:$D1\"" "$LOG"
expect "a stripped binary, its functions from the pclntab, no DWARF" \
	"^profile name=$NS digest=sha256:$DS arch=$ARCH .* debug=None functions=main.main@0x[0-9a-f]+ types=0 constants=0 owners=slim$"
status "the profile command agrees" 0 "$AGENT" profile -functions main.main "$S"
grep -q 'symbols       pclntab' "$W/status.out" && pass "the profile command reads the pclntab too" ||
	fail "the profile command: $(cat "$W/status.out")"

echo "== facts from DWARF"
status "the profile command reads a signature" 0 "$AGENT" profile -resolve main.execveat:path,main.execveat:envv,main.execveat:argv.len "$P1"
for want in \
	'function      main.execveat\(path string, argv \[\]string, envv \[\]string\) error, line [0-9]+, at 0x' \
	'type          \[\]string: slice, 24 bytes: of string, array \*string at 0, len int at 8, cap int at 16' \
	'resolve       path in main.execveat: parameter 0, ptr in Go register 0 \([A-Z0-9]+\), len in Go register 1 \([A-Z0-9]+\): string \(string, 16 bytes\)' \
	'resolve       envv in main.execveat: parameter 2, ptr in Go register 5 \([A-Z0-9]+\), len in Go register 6 \([A-Z0-9]+\), cap in Go register 7 \([A-Z0-9]+\): \[\]string \(slice, 24 bytes\)' \
	'resolve       argv.len in main.execveat: Go register 3 \([A-Z0-9]+\): int, 8 bytes'; do
	grep -Eq -- "$want" "$W/status.out" && pass "$(echo "$want" | cut -c15- | cut -d: -f1 | tr -d '\\')" ||
		fail "the profile command printed no /$want/: $(cat "$W/status.out")"
done
status "a stripped binary says it has no DWARF" 0 "$AGENT" profile -resolve main.main:x "$S"
grep -q 'debug info    none: the binary has no DWARF debug information (built with -ldflags=-w?)' "$W/status.out" &&
	grep -q 'resolve       x in main.main: does not resolve: .*no DWARF' "$W/status.out" &&
	pass "and that its names cannot resolve" || fail "the stripped binary: $(cat "$W/status.out")"

echo "== a rule on another function"
mitigations <<EOF
tool $APP main.main main.notThere main.fail
audit $APP main.execveat
slim $SLIM main.main
EOF
kill -HUP "$AGENT_PID"
expect "the function is added to the profile" "^profile name=$N1 .*,main.fail@0x[0-9a-f]+,main.main@0x"

echo "== the binary is replaced on disk"
cp "$APP" "$APP.new"
printf '\n' >>"$APP.new" # same program, another digest
mv "$APP.new" "$APP"
start "$APP" sleep
P3=$LAST
D2=$(digest "$APP")
N2=sha256-$(echo "$D2" | cut -c1-32)
expect "a new process of the new binary gets a new profile" "^profile name=$N2 digest=sha256:$D2 .* owners=audit,tool$"
status "a build for the old binary is stale for it" 3 "$AGENT" profile -expect "sha256:$D1" "$P3"
status "a build for the new binary fits it" 0 "$AGENT" profile -expect "sha256:$D2" "$P3"
status "the build for the old binary still fits the old process" 0 "$AGENT" profile -expect "sha256:$D1" "$P1"
grep -q '(deleted on disk)' "$W/status.out" && pass "which runs the deleted file" ||
	fail "the old process: $(cat "$W/status.out")"
count "the old profile was not printed again" 2 "^profile name=$N1 "

kill -TERM "$AGENT_PID"
if wait "$AGENT_PID"; then pass "the agent stops cleanly"; else fail "the agent exited with $?"; fi

if [ "$failed" != 0 ] || [ -n "${VERBOSE:-}" ]; then
	echo "-- output"
	cat "$OUT"
	echo "-- agent log"
	tail -30 "$LOG"
fi
if [ "$failed" != 0 ]; then
	echo
	echo "some checks FAILED"
	exit 1
fi
echo
echo "all checks passed"
