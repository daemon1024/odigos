#!/bin/sh
# One process, traced by odiglet's Go instrumentation and enforced on by the
# mitigation agent. Do both work, whichever starts first, also where they hook
# the same function, and does stopping one leave the other and the
# application working?
#
# The tracer is the library odiglet uses, at the versions odiglet's go.mod
# pins, in a program and a module of its own (tests/local/coexist/tracer): two
# processes built with two ebpf-core versions are what runs on a node.
#
# Each run has its own server, tracer and agent. One side attaches to the
# server, then the other, then one of them stops, and after each step the
# client checks requests by the server's answers, the tracer's spans and the
# agent's events. The runs: tracer first, agent first, both at once, and agent
# first but restarted after the tracer attached; then either side stopped; each
# with the kernel's own write helper and with ODIGOS_FORCE_WASP=true, which
# stands for a kernel that refuses bpf_probe_write_user, so there the agent
# runs with -lacks bpf_probe_write_user.
#
# The columns: trace, a call no rule matches; set, skip and field, rules on
# functions only the agent hooks; same-*, rules on main.lookup, which the
# tracer has a custom span on (same-none: no rule matches, same-next: the next
# call on a goroutine after a skipped one); write-*, rules on
# net/http.Header.writeSubset, where the tracer writes the traceparent header
# into the process; events, one agent event per match; burst, all of it on
# 48 connections; kafka, a message whose header the tracer left in WASP's
# memory while the agent writes; served, every request got its answer while a
# side attached or stopped; alive, the server still answers.
#
# EBPF_CORE=v0.44.0 builds the tracer, its eBPF programs included, with
# another ebpf-core than odiglet's. Exits 0 only if every check of every run
# passed. Runs inside the build container (make coexist).
set -u

B=${BUILD:-build}
LEGOS=$PWD/$B/legos
EBPF_CORE=${EBPF_CORE:-}
PARALLEL=${PARALLEL:-4}
READY_WAIT=${READY_WAIT:-30}
SRC=$PWD/tests/local/coexist
EGO=github.com/odigos-io/enterprise-go-instrumentation
CORE=github.com/odigos-io/ebpf-core

# Uprobes attach to a file's inode: everything is on the container's own
# filesystem, and each run has its own copy of the server.
W=/tmp/coexist
rm -rf "$W"
mkdir -p "$W/bin"
cp "$B/mitigation" "$W/bin/agent"

pinned() { sed -nE "s|^[[:space:]]+$1 (v[^ ]+).*|\1|p" "$2"; }

echo "kernel $(uname -r) on $(uname -m), $(nproc) cpus"
for m in "$EGO" "$CORE"; do
	if [ "$(pinned "$m" ../odiglet/go.mod)" != "$(pinned "$m" "$SRC/go.mod")" ]; then
		echo "tests/local/coexist/go.mod does not pin odiglet's $m $(pinned "$m" ../odiglet/go.mod)"
		exit 1
	fi
done
(
	set -e
	cd "$SRC"
	go build -o "$W/bin/server" ./server
	go build -o "$W/bin/client" ./client
	lib=$(go mod download "$EGO" && go list -m -f '{{.Dir}}' "$EGO")
	modfile=go.mod
	if [ -n "$EBPF_CORE" ]; then
		cp -r "$lib" "$W/library"
		chmod -R u+w "$W/library"
		lib=$W/library
		find "$lib" -name '*_bpfel.o' -delete
		(cd "$lib" && go get "$CORE@$EBPF_CORE")
		modfile=$W/go.mod
		sed "s|=> ../../../../common|=> $(cd ../../../../common && pwd)|" go.mod >"$modfile"
		cp go.sum "$W/"
		go mod edit -replace="$EGO=$lib" "$modfile"
		go get -modfile="$modfile" "$CORE@$EBPF_CORE"
	fi
	# The library does not ship its compiled eBPF programs: odiglet's Makefile
	# runs its make generate in the module cache too.
	if [ -z "$(find "$lib" -name '*_bpfel.o' -print -quit)" ]; then
		chmod -R u+w "$lib"
		make -C "$lib" generate >"$W/generate.log" 2>&1
	fi
	go build -mod=mod -modfile="$modfile" -o "$W/bin/tracer" ./tracer
) || exit 1
echo "agent:  $(go version -m "$W/bin/agent" | awk -v m="$CORE" '$2 == m {print m, $3}')"
echo "tracer: $(go version -m "$W/bin/tracer" | awk -v m="$CORE" '$2 == m {print m, $3}')"

if [ ! -e /sys/kernel/tracing/events ] && [ ! -e /sys/kernel/debug/tracing/events ]; then
	mount -t tracefs tracefs /sys/kernel/tracing 2>/dev/null || true
fi

# wait_for PATTERN FILE PID: wait until FILE has PATTERN, or PID is gone.
wait_for() {
	for _ in $(seq $((READY_WAIT * 20))); do
		grep -qE "$1" "$2" 2>/dev/null && return 0
		kill -0 "$3" 2>/dev/null || return 1
		sleep 0.05
	done
	return 1
}

# run WASP ORDER STOP PORT: one server's life. STOP is the side to stop, or
# kafka to check only that, on a server of its own since it may not survive.
run() (
	wasp=$1 order=$2 stopped=$3 addr=127.0.0.1:$4
	R=$W/$wasp-$order-$stopped
	mkdir -p "$R/mitigations"
	cp "$W/bin/server" "$R/server"
	sed "s|BINARY|$R/server|" "$SRC/mitigation.yaml" >"$R/mitigations/coexist.yaml"
	server='' tracer='' agent='' dead='' lacks=''
	trap 'for p in $server $tracer $agent; do kill "$p" 2>/dev/null; done; wait' EXIT
	if [ "$wasp" = forced ]; then
		export ODIGOS_FORCE_WASP=true
		lacks=-lacks=bpf_probe_write_user
	fi

	"$R/server" -addr "$addr" >"$R/server.log" 2>&1 &
	server=$!
	wait_for "listening" "$R/server.log" "$server"

	start_tracer() {
		"$W/bin/tracer" -pid "$server" -spans "$R/spans" >"$R/tracer.log" 2>&1 &
		tracer=$!
	}
	start_agent() {
		"$W/bin/agent" -legos "$LEGOS" $lacks -health-probe-bind-port 0 "$R/mitigations" >"$R/agent.log" 2>&1 &
		agent=$!
	}
	tracer_ready() { wait_for "^tracing " "$R/tracer.log" "$tracer" || echo "     the tracer did not attach: $(tail -n 1 "$R/tracer.log")"; }
	agent_ready() { wait_for '"msg":"attached".*"rule":"write-skip"' "$R/agent.log" "$agent" || echo "     the agent did not attach: $(grep -E '"level":"error"' "$R/agent.log" | tail -n 1)"; }
	check() {
		what=$1
		shift
		if [ -n "$dead" ]; then
			printf '%-44s DEAD\n' "$wasp, $order: $what"
			return
		fi
		"$W/bin/client" -url "http://$addr" -pid "$server" -spans "$R/spans" -agent-log "$R/agent.log" \
			-label "$wasp, $order: $what" "$@"
		kill -0 "$server" 2>/dev/null && return
		echo "     the server died: $(grep -m 2 -E '^(SIG|fatal|panic|unexpected|\[signal)' "$R/server.log" | tr '\n' ' ')"
		dead=yes
		touch "$R/dead"
	}

	# serving WHAT COMMAND...: the server gets requests while COMMAND runs.
	serving() {
		what=$1
		shift
		rm -f "$R/done"
		check "$what" -serve-until "$R/done" &
		load=$!
		sleep 0.2
		"$@"
		touch "$R/done"
		wait "$load"
		[ ! -e "$R/dead" ] || dead=yes
	}
	stop_tracer() { kill "$tracer" && wait "$tracer"; tracer=''; }
	stop_agent() { kill "$agent" && wait "$agent"; agent=''; }
	attach_tracer() { start_tracer && tracer_ready; }
	attach_agent() { start_agent && agent_ready; }
	attach_both() { start_tracer && start_agent && tracer_ready && agent_ready; }

	case $order in
	tracer-first)
		attach_tracer
		check "tracer only" -trace
		serving "agent attaches" attach_agent
		;;
	agent-first)
		attach_agent
		check "agent only" -enforce
		serving "tracer attaches" attach_tracer
		;;
	agent-again)
		attach_agent
		attach_tracer
		stop_agent
		serving "agent attaches" attach_agent
		;;
	at-once)
		serving "both attach" attach_both
		;;
	esac
	if [ "$stopped" = kafka ]; then
		check "a Kafka message" -trace -enforce -kafka
		exit
	fi
	check "both" -trace -enforce
	if [ "$stopped" = tracer ]; then
		serving "tracer stops" stop_tracer
		check "tracer stopped" -enforce
	else
		serving "agent stops" stop_agent
		check "agent stopped" -trace
	fi
) >"$W/$1-$2-$3.table" 2>&1

trap 'kill $(jobs -p) 2>/dev/null; wait' EXIT
trap 'exit 130' INT TERM

port=18080
n=0
for wasp in default forced; do
	for order in tracer-first agent-first at-once agent-again; do
		for stopped in tracer agent kafka; do
			port=$((port + 1)) n=$((n + 1))
			run "$wasp" "$order" "$stopped" "$port" &
			[ $((n % PARALLEL)) -eq 0 ] && wait
		done
	done
done
wait

echo
"$W/bin/client" -header
cat "$W"/default-*.table "$W"/forced-*.table
bad=$(grep -lE ' FAIL| DEAD|did not attach|died' "$W"/*.table | wc -l)
echo
echo "=== $((n - bad)) of $n runs passed every check"
[ "$bad" -eq 0 ]
