#!/bin/sh
# K2 check: the agent's process discovery against real processes, with
# kernel events from runtime-detector. Runs in the privileged build container
# (make discovery). The agent must report
#   - processes that ran before it started, found by its first scan,
#   - processes that start, exec into the target, exec out of it, and exit,
#   - an execveat, which runtime-detector does not see, through its periodic scan,
#   - a chrooted process, by its path inside the chroot,
#   - Mitigations added and removed, by reading them again on SIGHUP,
# and nothing for a process that runs another binary.
set -eu

BUILD=${BUILD:-build}
AGENT=$BUILD/mitigation
TESTPROC=$BUILD/testproc
W=$(mktemp -d /tmp/k2.XXXXXX)
EVENTS=$W/events
# The agent logs JSON lines on standard output, among its events.
LOG=$EVENTS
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

# expect DESCRIPTION REGEX [SECONDS]: wait for an event line that matches.
expect() {
	limit=${3:-10}
	i=0
	while [ "$i" -lt $((limit * 10)) ]; do
		if grep -Eq -- "$2" "$EVENTS"; then
			pass "$1"
			return
		fi
		sleep 0.1
		i=$((i + 1))
	done
	fail "$1: no event matching /$2/ within ${limit}s"
}

# refute DESCRIPTION REGEX: no event line matches, now.
refute() {
	if grep -Eq -- "$2" "$EVENTS"; then
		fail "$1: $(grep -E -- "$2" "$EVENTS" | head -1)"
	else
		pass "$1"
	fi
}

# start COMMAND...: run it in the background; $LAST is its PID.
start() {
	"$@" &
	LAST=$!
	pids="$pids $LAST"
}

# running PID PATH: wait until PID runs the executable at PATH (host path).
running() {
	i=0
	while [ "$(readlink "/proc/$1/exe" 2>/dev/null)" != "$2" ] && [ "$i" -lt 50 ]; do
		sleep 0.1
		i=$((i + 1))
	done
}

# mitigations NAME=PATH...: write one Mitigation per pair, matching PATH.
mitigations() {
	: >"$W/mitigations.yaml"
	for pair in "$@"; do
		cat >>"$W/mitigations.yaml" <<EOF
---
apiVersion: mitigation.odigos.io/v1alpha1
kind: Mitigation
metadata:
  name: ${pair%%=*}
spec:
  match:
    - binaryPath: ${pair#*=}
  rules:
    - id: 1
      name: audit
      function: main.main
      then: { audit: {} }
EOF
	done
}

# runtime-detector attaches to tracepoints, which need tracefs.
if [ ! -e /sys/kernel/tracing/events ] && [ ! -e /sys/kernel/debug/tracing/events ]; then
	mount -t tracefs tracefs /sys/kernel/tracing 2>/dev/null || true
fi

# Copies of one binary at three paths: the target, another binary, and the
# target inside a chroot.
mkdir -p "$W/bin" "$W/jail/app"
TARGET=$W/bin/target
OTHER=$W/bin/other
cp "$TESTPROC" "$TARGET"
cp "$TESTPROC" "$OTHER"
cp "$TESTPROC" "$W/jail/app/service"
mitigations "target=$TARGET" "jailed=/app/service"

echo "== before the agent starts"
start "$TARGET" sleep
PRE=$LAST
start "$OTHER" sleep
PRE_OTHER=$LAST
start chroot "$W/jail" /app/service sleep
JAILED=$LAST
running "$PRE" "$TARGET"
running "$PRE_OTHER" "$OTHER"
running "$JAILED" "$W/jail/app/service"

: >"$EVENTS"
"$AGENT" -reconcile 2s "$W/mitigations.yaml" >"$EVENTS" 2>&1 &
AGENT_PID=$!
pids="$pids $AGENT_PID"
i=0
until grep -q 'process events ready' "$LOG"; do
	i=$((i + 1))
	if [ "$i" -gt 100 ] || ! kill -0 "$AGENT_PID" 2>/dev/null; then
		echo "FAIL  the agent's process events did not start:"
		cat "$LOG"
		exit 1
	fi
	sleep 0.1
done
pass "runtime-detector attached"

expect "a process that ran before the agent, found by its first scan" \
	"^matched pid=$PRE start=[0-9]+ exe=$TARGET mitigations=target reason=scan$"
expect "a chrooted process, by its path inside the chroot" \
	"^matched pid=$JAILED start=[0-9]+ exe=/app/service mitigations=jailed reason=scan$"

echo "== start, exec and exit"
start "$TARGET" sleep
NEW=$LAST
expect "a new process, from its kernel event" \
	"^matched pid=$NEW start=[0-9]+ exe=$TARGET mitigations=target reason=(exec|fork)$"
start "$OTHER" exec 1s "$TARGET" sleep
EXEC_IN=$LAST
expect "a process that execs into the target" \
	"^matched pid=$EXEC_IN start=[0-9]+ exe=$TARGET mitigations=target reason=exec$"
start "$TARGET" exec 1s "$OTHER" sleep
EXEC_OUT=$LAST
expect "a target process that execs out of it" \
	"^gone pid=$EXEC_OUT start=[0-9]+ exe=$TARGET mitigations=target reason=exec$"
start "$OTHER" execveat 1s "$TARGET" sleep
EXECVEAT=$LAST
expect "an execveat, which only the periodic scan sees" \
	"^matched pid=$EXECVEAT start=[0-9]+ exe=$TARGET mitigations=target reason=reconcile$" 8
# An exec from a thread other than the main one ends the main thread first.
# runtime-detector reports that as the process exiting and stops tracking
# it; the tracker reads /proc, keeps the process, and catches its real exit
# in the periodic scan.
start "$OTHER" execveat-thread 1s "$TARGET" sleep
THREAD=$LAST
expect "an execveat from another thread, despite the exit event it causes" \
	"^matched pid=$THREAD start=[0-9]+ exe=$TARGET mitigations=target reason=(exec|reconcile)$" 8
refute "no false exit for it" "^gone pid=$THREAD "
kill "$PRE" "$NEW" "$THREAD"
expect "a process that exits" "^gone pid=$PRE start=[0-9]+ exe=$TARGET mitigations=target reason=exited$"
expect "another process that exits" "^gone pid=$NEW start=[0-9]+ exe=$TARGET mitigations=target reason=exited$"
expect "the exit runtime-detector no longer reports" \
	"^gone pid=$THREAD start=[0-9]+ exe=$TARGET mitigations=target reason=exited$" 8
refute "nothing for processes that run another binary" "^(matched|updated|gone) pid=($PRE_OTHER) "

echo "== Mitigations change"
mitigations "target=$TARGET" "jailed=/app/service" "audit-target=$TARGET" "other=$OTHER"
kill -HUP "$AGENT_PID"
expect "a second Mitigation on a matched process" \
	"^updated pid=$EXEC_IN start=[0-9]+ exe=$TARGET mitigations=audit-target,target reason=classifiers$"
expect "a new Mitigation, on a process that ran all along" \
	"^matched pid=$PRE_OTHER start=[0-9]+ exe=$OTHER mitigations=other reason=classifiers$"
expect "a new Mitigation, on a process that exec'd out of the target" \
	"^matched pid=$EXEC_OUT start=[0-9]+ exe=$OTHER mitigations=other reason=classifiers$"
mitigations "jailed=/app/service" "other=$OTHER"
kill -HUP "$AGENT_PID"
expect "a removed Mitigation" "^gone pid=$EXEC_IN start=[0-9]+ exe=$TARGET mitigations=audit-target,target reason=unmatched$"
expect "a removed Mitigation, on the execveat process" \
	"^gone pid=$EXECVEAT start=[0-9]+ exe=$TARGET mitigations=audit-target,target reason=unmatched$"

echo "== overall"
dups=$(grep '^matched' "$EVENTS" | cut -d' ' -f2-4 | sort | uniq -d)
[ -z "$dups" ] && pass "every process image matched once" || fail "matched more than once: $dups"
kill -TERM "$AGENT_PID"
if wait "$AGENT_PID"; then pass "the agent stops cleanly"; else fail "the agent exited with $?"; fi

if [ "$failed" != 0 ] || [ -n "${VERBOSE:-}" ]; then
	echo "-- events"
	cat "$EVENTS"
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
