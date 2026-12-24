#!/bin/sh
# Two Mitigations with the same rule ids on one process: both enforce, also on
# calls that both change, and nothing one of them does affects the other. Runs
# inside the build container (make separate).
#
# tests/local/separate/main.go calls each of its functions 100 times and prints
# what they returned. The agent runs four Mitigations on it: one and two, whose
# rules have the ids 1 to 7 each, watch in audit mode with id 1, and broken,
# which does not compile against the binary. It runs four times: with one or two
# attached first, writing user memory with bpf_probe_write_user or through WASP.
# Exits 0 only if every check passes.
set -u

B=${BUILD:-build}
AGENT=$B/mitigation
LEGOS=$B/legos
SRC=tests/local/separate

# Uprobes attach to a file's inode: build onto the container's own filesystem.
# The path is the one the Mitigations match.
W=/tmp/separate
rm -rf "$W"
mkdir -p "$W"

agent=""
target=""
cleanup() {
	for p in $agent $target; do kill "$p" 2>/dev/null; done
	wait 2>/dev/null
}
trap cleanup EXIT
trap 'exit 130' INT TERM

failed=0
ok() { echo "   ok    $*"; }
bad() {
	echo "   FAIL  $*"
	failed=$((failed + 1))
}

# expect FUNC RESULT WHY: all 100 calls of FUNC returned RESULT, a pattern.
expect() {
	got=$(grep "^call $1 " "$W/calls")
	if echo "$got" | grep -qE "^call $1 100 ($2)\$"; then ok "$got: $3"; else bad "$3: want $1 100 $2, got: $got"; fi
}

# events RULE N PATTERN WHY: RULE reported N events since the last run, all
# with a message that matches PATTERN.
events() {
	n=$(grep -cE "\"msg\":\"($3)\".*\"rule\":\"$1\"" "$W/events")
	all=$(grep -c "\"rule\":\"$1\"" "$W/events")
	if [ "$n" -eq "$2" ] && [ "$all" -eq "$2" ]; then ok "$1: $n events, $4"; else bad "$1, $4: want $2 events, got $n of $all"; fi
}

# wait_log N PATTERN: wait until N lines of the agent's log match PATTERN.
wait_log() {
	for _ in $(seq 400); do
		[ "$(grep -cE "$2" "$LOG")" -ge "$1" ] && return 0
		sleep 0.025
	done
	bad "the agent never logged $1 lines like $2"
	grep -E '"level":"(warn|error)"' "$LOG" | sed -E 's/"(ts|caller|component|subsystem)":"[^"]*",?//g; s/^/      agent: /' | head -5
	return 1
}

# run_calls: one round of calls, into calls, and the agent's events of it.
run_calls() {
	mark=$(wc -l <"$LOG")
	lines=$(wc -l <"$W/out")
	echo go >&3
	for _ in $(seq 400); do
		tail -n +"$((lines + 1))" "$W/out" | grep -q '^done$' && break
		sleep 0.025
	done
	sleep 0.3
	tail -n +"$((lines + 1))" "$W/out" >"$W/calls"
	tail -n +"$((mark + 1))" "$LOG" | grep -E '"msg":"(acted|would act|action failed)' >"$W/events"
}

echo "kernel $(uname -r) on $(uname -m)"
CGO_ENABLED=0 go build -o "$W/target" "./$SRC" || exit 1
if [ ! -e /sys/kernel/tracing/events ] && [ ! -e /sys/kernel/debug/tracing/events ]; then
	mount -t tracefs tracefs /sys/kernel/tracing 2>/dev/null || true
fi

for lacks in "" bpf_probe_write_user; do for first in one two; do
	echo
	how="with bpf_probe_write_user"
	[ -n "$lacks" ] && how="through WASP"
	echo "=== $first attached first, user memory written $how"
	LOG=$W/agent.log
	: >"$LOG"
	: >"$W/out"
	rm -rf "$W/mitigations" "$W/in"
	mkdir "$W/mitigations"
	mkfifo "$W/in"
	"$W/target" <"$W/in" >"$W/out" 2>&1 &
	target=$!
	exec 3>"$W/in"

	cp "$SRC/mitigations/$first.yaml" "$W/mitigations/"
	"$AGENT" -legos "$LEGOS" ${lacks:+-lacks "$lacks"} -health-probe-bind-port 0 "$W/mitigations" >>"$LOG" 2>&1 &
	agent=$!
	wait_log 7 '"msg":"attached"'
	cp "$SRC"/mitigations/*.yaml "$W/mitigations/"
	kill -HUP "$agent"
	wait_log 15 '"msg":"attached"'
	wait_log 1 '"msg":"refused: .*"mitigation":"broken"'
	[ "$(grep -c '"msg":"detached"' "$LOG")" -eq 0 ] && ok "adding Mitigations detached none" || bad "adding Mitigations detached one that was in force"

	run_calls
	expect First 1 "one's rule 1 enforces"
	expect Second 2 "two's rule 1 enforces"
	expect Both 5,6 "each set its own parameter"
	expect Same '5|7' "both set the same parameter, one of them holds"
	expect Meet 'refused\(same\)' "a skip with an error holds over a set"
	expect Twice 'refused\(same\)' "a skip with an error holds over a skip with nil"
	expect Const '1|2' "of two skips with constants, one holds"
	expect Fields 5,6 "each set its own field in memory"
	for r in one/first two/second one/both two/both one/same two/same one/fields two/fields; do events "$r" 100 acted "all applied"; done
	for r in one/meet one/twice; do events "$r" 100 acted "all applied"; done
	for r in two/meet two/twice one/const two/const; do events "$r" 100 'acted|action failed' "counted, whether staged or refused because the call was already skipped"; done
	events watch/same 100 'would act \(audit\)' "audit next to enforcement"

	rm "$W/mitigations/two.yaml"
	kill -HUP "$agent"
	wait_log 1 '"msg":"detached"'
	run_calls
	expect Second 666 "two is gone"
	expect Same 5 "one alone holds"
	expect Both 5,666 "one alone holds"
	events one/first 100 acted "still applied"
	[ "$(grep -c '"msg":"detached"' "$LOG")" -eq 1 ] && ok "removing two detached only two" || bad "removing two detached others too"

	kill -0 "$target" 2>/dev/null && ok "the process is alive" || bad "the process died: $(tail -3 "$W/out")"
	exec 3>&-
	cleanup
	agent="" target=""
done; done

echo
[ "$failed" -eq 0 ] && echo "=== every check passed" && exit 0
echo "=== $failed checks FAILED"
exit 1
