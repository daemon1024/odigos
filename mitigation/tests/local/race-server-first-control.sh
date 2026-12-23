#!/bin/sh
# Control for race-agent-first.sh, under the same CPU starvation: the server
# starts first with no Mitigation, answers requests, and only then is the
# enforce Mitigation added, so the WASP handshake surely runs after the Go
# runtime installed its signal handlers. Every run should be enforced (about
# 59 MB allocated by the exploit); a run in which the agent did not attach
# within READY_WAIT seconds is INVALID. Exits 0 only if every run is
# enforced. Runs inside the build container (make race-control).
set -u

B=${BUILD:-build}
AGENT=$B/mitigation
MITIGATION=mitigations/cve-2025-30204.yaml
LEGOS=$B/legos
ADDR=127.0.0.1:8080
RUNS=${RUNS:-5}
READY_WAIT=${READY_WAIT:-90}

# The server's path is the one the Mitigation matches.
W=/tmp/jwt-service
rm -rf "$W"
mkdir -p "$W/mitigations"
LOG=$W/agent.log
: >"$LOG"

# Every background process this script starts, stopped by PID only.
pids=""
busy=""
cleanup() {
	for p in $busy $pids; do kill "$p" 2>/dev/null; done
	wait 2>/dev/null
}
trap cleanup EXIT
trap 'exit 130' INT TERM

echo "kernel $(uname -r) on $(uname -m), $(nproc) cpus"
(
	cd tests/local/jwt-service
	go build -o "$W/server" ./server
	go build -o "$W/client" ./client
)

wait_up() {
	for _ in $(seq 200); do
		"$W/client" -url "http://$ADDR" valid >/dev/null 2>&1 && return 0
		sleep 0.025
	done
	echo "   server never answered"
}
enforce() {
	cp "$MITIGATION" "$W/mitigations/mitigation.yaml"
	sed -i 's/^  mode: audit$/  mode: enforce/' "$W/mitigations/mitigation.yaml"
}

if [ ! -e /sys/kernel/tracing/events ] && [ ! -e /sys/kernel/debug/tracing/events ]; then
	mount -t tracefs tracefs /sys/kernel/tracing 2>/dev/null || true
fi

# The agent logs JSON lines on standard output, among the profiles.
"$AGENT" -legos "$LEGOS" "$W/mitigations" >>"$LOG" 2>&1 &
agent=$!
pids="$pids $agent"
for _ in $(seq 400); do
	grep -q '"msg":"process events ready"' "$LOG" && break
	sleep 0.05
done
echo "agent ready"

n=$(nproc)
for _ in $(seq $((n * 2))); do
	yes >/dev/null &
	busy="$busy $!"
done

results=""
for i in $(seq "$RUNS"); do
	rm -f "$W/mitigations/mitigation.yaml"
	kill -HUP "$agent"
	sleep 0.5
	mark=$(wc -l <"$LOG")
	echo
	echo "=== server-first, nice 19 under $((n * 2)) busy loops #$i"
	t0=$(date +%s%N)
	nice -n 19 "$W/server" -addr "$ADDR" 2>/dev/null &
	spid=$!
	pids="$pids $spid"
	wait_up
	t1=$(date +%s%N)
	echo "   pid $spid answered $(((t1 - t0) / 1000000)) ms after exec; adding the Mitigation"
	enforce
	kill -HUP "$agent"
	seen=no
	for _ in $(seq $((READY_WAIT * 100))); do
		if tail -n +"$((mark + 1))" "$LOG" | grep -qE "\"msg\":\"WASP ready[^\"]*\".*\"pid\":$spid[,}]"; then
			seen=yes
			break
		fi
		sleep 0.01
	done
	t2=$(date +%s%N)
	echo "   WASP ready seen $(((t2 - t0) / 1000000)) ms after exec (seen=$seen)"
	if [ "$seen" = yes ]; then
		"$W/client" -url "http://$ADDR" valid | sed 's/^/   /'
		"$W/client" -url "http://$ADDR" -n 10 exploit | tee "$W/exploit" | sed 's/^/   /'
		sleep 0.3
		mb=$(sed -nE 's/.*server allocated ([0-9]+) MB.*/\1/p' "$W/exploit")
	else
		mb=INVALID
	fi
	acted=$(tail -n +"$((mark + 1))" "$LOG" | grep -cE "\"msg\":\"acted\".*\"pid\":$spid[,}]")
	failed=$(tail -n +"$((mark + 1))" "$LOG" | grep -cE "\"msg\":\"action failed\".*\"pid\":$spid[,}]")
	echo "   acted lines: $acted, action failed lines: $failed"
	results="$results
$i $spid ${mb:-?} $acted $failed $seen"
	kill "$spid" 2>/dev/null
	wait "$spid" 2>/dev/null
	pids=${pids% $spid}
	sleep 0.3
done
for p in $busy; do kill "$p" 2>/dev/null; done
busy=""

echo
echo "=== results (run pid allocated_MB acted failed wasp_ready_seen)"
echo "$results" | sed '/^$/d' | sed 's/^/   /'
echo
echo "=== agent warnings/errors"
grep -E '"level":"(warn|error)"' "$LOG" | sed 's/^/   /' | head -30

total=$(echo "$results" | sed '/^$/d' | wc -l)
enforced=$(echo "$results" | awk '$3 == 59' | wc -l)
echo
echo "=== $enforced of $total runs enforced (59 MB)"
[ "$enforced" -eq "$total" ] && exit 0
exit 1
