#!/bin/sh
# CVE-2025-30204 demo. Runs inside the build container (make jwt-demo).
#
# A real HTTP service on the vulnerable golang-jwt/jwt v5.2.1 runs the whole
# time. The node agent (mitigation) reads Mitigations from a directory,
# finds the service's process, and attaches the rule to it. The script changes
# that directory, signals the agent to read it again (SIGHUP), and shows each
# time what a normal user and an attacker get:
#
#   1. the rule             written in the rule language, explained against the binary
#   2. no mitigation        the exploit makes the server allocate ~16x the request
#   3. audit                the agent attaches; the exploit is reported, nothing changes
#   4. enforce              the oversized token is emptied, the library rejects it
#   5. removed              detached, the server is vulnerable again
#   6. fixed library        v5.2.2: the agent refuses to attach the rule, and it is not needed
#   7. stripped binary      no debug info: refused
#   8. inlined function     a rule on one Go also inlined: attached, reported as partial
#   9. determinism          the same rule links to the same bytes twice
set -eu

B=${BUILD:-build}
ENGINE=$B/legoengine
AGENT=$B/mitigation
LEGOS=$B/legos
MITIGATION=mitigations/cve-2025-30204.yaml
ADDR=127.0.0.1:8080
FIXED_ADDR=127.0.0.1:8081
STRIPPED_ADDR=127.0.0.1:8082

# Uprobes attach to a file's inode: build onto the container's own
# filesystem, not the bind mount shared with the host. The path is the one
# the Mitigation matches.
W=/tmp/jwt-service
rm -rf "$W"
mkdir -p "$W/mitigations"
LOG=$W/agent.log
: >"$LOG"

pids=""
cleanup() {
	# shellcheck disable=SC2086
	[ -n "$pids" ] && kill $pids 2>/dev/null
	wait 2>/dev/null || true
}
trap cleanup EXIT

step() {
	echo
	echo "=== $*"
}

# attack ADDR: one normal request, then the exploit.
attack() {
	"$W/client" -url "http://${1:-$ADDR}" valid | sed 's/^/   /'
	"$W/client" -url "http://${1:-$ADDR}" -n 10 exploit | sed 's/^/   /'
}

# reload CMD...: change the Mitigations directory, signal the agent, and wait
# until its log shows PATTERN. Prints the agent's new lines and how long it took.
reload() {
	pattern=$1
	shift
	before=$(wc -l <"$LOG")
	start=$(date +%s%N)
	"$@"
	kill -HUP "$agent"
	for _ in $(seq 200); do
		tail -n +"$((before + 1))" "$LOG" | grep -qE "$pattern" && break
		sleep 0.05
	done
	took=$((($(date +%s%N) - start) / 1000000))
	tail -n +"$((before + 1))" "$LOG" | grep -E '"msg":"(attached|detached|cannot|refused|not fully|Mitigations)' | agent_lines
	echo "   (${took} ms after the change)"
}

# fields: the agent's JSON log lines, without timestamps, callers and PIDs.
fields() {
	sed -E 's/"(ts|caller|component|subsystem)":"[^"]*",?//g; s/"pid":[0-9]+,?//g; s/,}$/}/'
}

# agent_lines: the agent's log lines, as fields prints them.
agent_lines() {
	fields | sed 's/^/   agent: /'
}

# check PATTERN PROBLEM: the agent's lines since the last reload match PATTERN.
check() {
	tail -n +"$((before + 1))" "$LOG" | grep -qE "$1" && return
	echo "   FAIL: $2"
	exit 1
}

mark() { mark=$(wc -l <"$LOG"); }
events() {
	sleep 0.3
	tail -n +"$((mark + 1))" "$LOG" | grep -E '"msg":"(acted|would act|action failed)' >"$W/events" || true
	echo "   events: $(wc -l <"$W/events")"
	sed -E 's/"level":"[^"]*",?//' "$W/events" | fields | sort | uniq -c | sed 's/^/   /'
}

echo "kernel $(uname -r) on $(uname -m)"

step "build: the service against golang-jwt/jwt v5.2.1 (vulnerable) and v5.2.2 (fixed)"
(
	cd tests/local/jwt-service
	go build -o "$W/server" ./server
	go build -modfile=go.fixed.mod -o "$W/server-fixed" ./server
	go build -ldflags="-s -w" -o "$W/server-stripped" ./server
	go build -o "$W/client" ./client
)
echo "   built with $(go version | cut -d' ' -f3), no special flags"

step "1. the rule, in the rule language ($MITIGATION)"
sed -n '/^  rules:/,$p' "$MITIGATION" | sed 's/^/   /'
"$ENGINE" explain -legos "$LEGOS" -bin "$W/server" "$MITIGATION" |
	grep -E '^    (function|names|decided|sets|requires|program) ' | sed 's/^ */   /'

"$W/server" -addr "$ADDR" 2>"$W/server.log" &
pids="$pids $!"
"$W/server-fixed" -addr "$FIXED_ADDR" 2>"$W/server-fixed.log" &
pids="$pids $!"
for a in "$ADDR" "$FIXED_ADDR"; do
	for _ in $(seq 100); do
		"$W/client" -url "http://$a" valid >/dev/null 2>&1 && break
		sleep 0.05
	done
done

step "2. no mitigation"
attack

# runtime-detector attaches to tracepoints, which need tracefs.
if [ ! -e /sys/kernel/tracing/events ] && [ ! -e /sys/kernel/debug/tracing/events ]; then
	mount -t tracefs tracefs /sys/kernel/tracing 2>/dev/null || true
fi
# The agent logs JSON lines on standard output, among the profiles.
"$AGENT" -legos "$LEGOS" "$W/mitigations" >>"$LOG" 2>&1 &
agent=$!
pids="$pids $agent"
for _ in $(seq 200); do
	grep -q '"msg":"process events ready"' "$LOG" && break
	sleep 0.05
done

step "3. add the Mitigation, in audit mode (the default)"
reload '"msg":"(attached|cannot)' cp "$MITIGATION" "$W/mitigations/mitigation.yaml"
mark
attack
events

step "4. switch the same Mitigation to enforce"
reload '"msg":"(attached|cannot)' sed -i 's/^  mode: audit$/  mode: enforce/' "$W/mitigations/mitigation.yaml"
mark
attack
events

step "5. remove the Mitigation"
reload '"msg":"(detached|Mitigations reloaded)"' rm "$W/mitigations/mitigation.yaml"
mark
attack
events

step "6. the fixed library (v5.2.2): the same Mitigation, matched to that server, is refused"
sed "s|binaryPath: $W/server\$|binaryPath: $W/server-fixed|" "$MITIGATION" >"$W/fixed.yaml"
reload '"msg":"(attached|cannot|refused)' cp "$W/fixed.yaml" "$W/mitigations/mitigation.yaml"
check '"reason":"NotAffected"' "the agent did not refuse the fixed version"
mark
attack "$FIXED_ADDR"
events

step "7. a stripped build of the vulnerable server is refused: no debug info"
"$W/server-stripped" -addr "$STRIPPED_ADDR" 2>"$W/server-stripped.log" &
pids="$pids $!"
sed "s|binaryPath: $W/server\$|binaryPath: $W/server-stripped|" "$MITIGATION" >"$W/stripped.yaml"
reload '"reason":"NoDebugInfo"' cp "$W/stripped.yaml" "$W/mitigations/mitigation.yaml"
check '"reason":"NoDebugInfo".*no debug info' "the agent did not refuse the stripped server"

step "8. a rule on a function Go also inlined is reported as partial"
cat >"$W/partial.yaml" <<EOF
apiVersion: mitigation.odigos.io/v1alpha1
kind: Mitigation
metadata: { name: partial }
spec:
  match: [{ binaryPath: $W/server }]
  rules:
    - { id: 1, name: alg, function: github.com/golang-jwt/jwt/v5.(*SigningMethodHMAC).Alg, then: { audit: {} } }
EOF
reload '"reason":"InlinedCalls"' cp "$W/partial.yaml" "$W/mitigations/mitigation.yaml"
check '"msg":"attached".*"coverage":"partial"' "the agent did not report partial coverage"

step "9. the same rule links to the same bytes"
for _ in 1 2; do
	"$ENGINE" build -legos "$LEGOS" -bin "$W/server" "$MITIGATION" | grep sha256 | sed 's/^ */   /'
done
