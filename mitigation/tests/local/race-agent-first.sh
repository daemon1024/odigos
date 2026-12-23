#!/bin/sh
# The agent runs WASP's handshake with a process that started after it. The
# handshake chains to the process's own SIGUSR1 handler, so it must wait for
# the Go runtime to install one: run before, the runtime replaces WASP's
# handler and every register write is lost while the agent still logs acted.
#
# The agent starts first with the enforce Mitigation of CVE-2025-30204. Then,
# RUNS times, a fresh vulnerable server starts under nice 19 while 2 x nproc
# busy loops starve the CPU, and the exploit is sent once the agent logs
# "WASP ready" for it. Each run is judged by the client's "server allocated
# N MB": about 59 MB is enforced, about 212 MB is a lost write. A run in which
# the agent did not attach within READY_WAIT seconds is INVALID. Exits 0 only
# if every run is enforced. Runs inside the build container
# (make race-agent-first).
set -u

B=${BUILD:-build}
AGENT=$B/mitigation
MITIGATION=mitigations/cve-2025-30204.yaml
LEGOS=$B/legos
ADDR=127.0.0.1:8080
RUNS=${RUNS:-10}
# Longer than the agent waits for a process's runtime (60 s).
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

if [ ! -e /sys/kernel/tracing/events ] && [ ! -e /sys/kernel/debug/tracing/events ]; then
	mount -t tracefs tracefs /sys/kernel/tracing 2>/dev/null || true
fi
cp "$MITIGATION" "$W/mitigations/mitigation.yaml"
sed -i 's/^  mode: audit$/  mode: enforce/' "$W/mitigations/mitigation.yaml"
grep '^  mode:' "$W/mitigations/mitigation.yaml"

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
	mark=$(wc -l <"$LOG")
	echo
	echo "=== agent-first, nice 19 under $((n * 2)) busy loops #$i"
	t0=$(date +%s%N)
	nice -n 19 "$W/server" -addr "$ADDR" 2>/dev/null &
	spid=$!
	pids="$pids $spid"
	seen=no
	for _ in $(seq $((READY_WAIT * 100))); do
		if tail -n +"$((mark + 1))" "$LOG" | grep -qE "\"msg\":\"WASP ready[^\"]*\".*\"pid\":$spid[,}]"; then
			seen=yes
			break
		fi
		sleep 0.01
	done
	t1=$(date +%s%N)
	waited=$(tail -n +"$((mark + 1))" "$LOG" | grep -cE "\"msg\":\"waiting for the process[^\"]*\".*\"pid\":$spid[,}]")
	echo "   pid $spid, WASP ready seen after $(((t1 - t0) / 1000000)) ms (seen=$seen, agent waited for the runtime: $waited)"
	if [ "$seen" = yes ]; then
		wait_up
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
$i $spid ${mb:-?} $acted $failed $seen $waited"
	kill "$spid" 2>/dev/null
	wait "$spid" 2>/dev/null
	pids=${pids% $spid}
	sleep 0.3
done
for p in $busy; do kill "$p" 2>/dev/null; done
busy=""

echo
echo "=== results (run pid allocated_MB acted failed wasp_ready_seen waited_for_runtime)"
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
