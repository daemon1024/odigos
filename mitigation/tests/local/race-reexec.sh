#!/bin/sh
# A process the agent enforces on execs its own binary again: the same PID,
# the same executable, a fresh image. Does the new image get a fresh WASP
# handshake and stay enforced? exec drops WASP's mmapped maps and its signal
# handler, while the map file descriptors (not close-on-exec) survive.
#
# The agent starts first with the enforce Mitigation of CVE-2025-30204, the
# server starts with -reexec-on-usr2, and the exploit runs once before and
# twice after SIGUSR2 makes it re-exec: right away, and after the agent's
# reconcile interval. Each time it shows the server's SigCgt, its bpf-map
# file descriptors and mmapped bpf maps, and what it allocated: about 59 MB
# is enforced, about 212 MB is not. Exits 0 only if every exploit was
# enforced. Runs inside the build container (make race-reexec).
set -u

B=${BUILD:-build}
AGENT=$B/mitigation
MITIGATION=mitigations/cve-2025-30204.yaml
LEGOS=$B/legos
ADDR=127.0.0.1:8080
RECONCILE=${RECONCILE:-3s}
READY_WAIT=${READY_WAIT:-90}

# The server's path is the one the Mitigation matches.
W=/tmp/jwt-service
rm -rf "$W"
mkdir -p "$W/mitigations"
LOG=$W/agent.log
: >"$LOG"

# Every background process this script starts, stopped by PID only.
pids=""
cleanup() {
	for p in $pids; do kill "$p" 2>/dev/null; done
	wait 2>/dev/null
}
trap cleanup EXIT
trap 'exit 130' INT TERM

echo "kernel $(uname -r) on $(uname -m)"
(
	cd tests/local/jwt-service
	go build -o "$W/server" ./server
	go build -o "$W/client" ./client
)

wait_up() {
	for _ in $(seq 400); do
		"$W/client" -url "http://$ADDR" valid >/dev/null 2>&1 && return 0
		sleep 0.025
	done
	echo "   server never answered"
}

# wasp_ready PID MARK: wait for the agent's "WASP ready" for PID after line MARK.
wasp_ready() {
	for _ in $(seq $((READY_WAIT * 100))); do
		tail -n +"$(($2 + 1))" "$LOG" | grep -qE "\"msg\":\"WASP ready[^\"]*\".*\"pid\":$1[,}]" && return 0
		sleep 0.01
	done
	return 1
}

# state LABEL: the server's signal mask, WASP maps and an exploit.
verdicts=""
state() {
	echo
	echo "=== $1"
	echo "   $(grep SigCgt "/proc/$spid/status")"
	fds=0
	for f in /proc/"$spid"/fd/*; do
		case "$(readlink "$f" 2>/dev/null)" in *bpf-map*) fds=$((fds + 1)) ;; esac
	done
	echo "   bpf-map fds: $fds, mmapped bpf maps: $(grep -c 'anon_inode:bpf-map' "/proc/$spid/maps")"
	"$W/client" -url "http://$ADDR" -n 10 exploit | tee "$W/exploit" | sed 's/^/   /'
	sleep 0.3
	mb=$(sed -nE 's/.*server allocated ([0-9]+) MB.*/\1/p' "$W/exploit")
	verdicts="$verdicts ${mb:-?}"
	echo "   acted lines for pid $spid so far: $(grep -cE "\"msg\":\"acted\".*\"pid\":$spid[,}]" "$LOG")"
}

if [ ! -e /sys/kernel/tracing/events ] && [ ! -e /sys/kernel/debug/tracing/events ]; then
	mount -t tracefs tracefs /sys/kernel/tracing 2>/dev/null || true
fi
cp "$MITIGATION" "$W/mitigations/mitigation.yaml"
sed -i 's/^  mode: audit$/  mode: enforce/' "$W/mitigations/mitigation.yaml"

# The agent logs JSON lines on standard output, among the profiles.
"$AGENT" -legos "$LEGOS" -reconcile "$RECONCILE" "$W/mitigations" >>"$LOG" 2>&1 &
pids="$pids $!"
for _ in $(seq 400); do
	grep -q '"msg":"process events ready"' "$LOG" && break
	sleep 0.05
done

mark=$(wc -l <"$LOG")
"$W/server" -addr "$ADDR" -reexec-on-usr2 2>"$W/server.log" &
spid=$!
pids="$pids $spid"
wasp_ready "$spid" "$mark" || echo "   the agent never attached"
wait_up
state "before the re-exec, pid $spid"

mark=$(wc -l <"$LOG")
kill -USR2 "$spid"
sleep 0.5
wait_up
echo
echo "   $(grep -c 'listening' "$W/server.log") 'listening' lines from pid $spid: it re-exec'd"
state "right after the re-exec"

sleep "${RECONCILE%s}"
sleep 1
state "after a reconcile interval ($RECONCILE)"

echo
echo "=== agent lines for pid $spid since the re-exec"
tail -n +"$((mark + 1))" "$LOG" | grep -E "\"pid\":$spid[,}]" | grep -vE '"msg":"(acted|would act)' |
	sed -E 's/"(ts|caller|component|subsystem)":"[^"]*",?//g' | sed 's/^/   /'

echo
echo "=== allocated MB per exploit:$verdicts"
for v in $verdicts; do [ "$v" = 59 ] || exit 1; done
exit 0
