#!/bin/sh
# odigos-mitigation-controller on kind: it runs with health checks, holds its
# Lease, may do nothing else, and stopping it does not affect enforcement.
#
# The agent runs as a DaemonSet and enforces cve-2025-30204 on a vulnerable
# JWT service. The script attacks the service with the controller running, with
# it scaled to 0, and again in a service pod started while it is gone.
#
# Runs on the host, not in the build container: it needs docker, kind, kubectl,
# go, and GITHUB_TOKEN for the private modules the image is built from.
#   tests/local/kind-controller.sh                     create a cluster, check, delete the cluster
#   KEEP_CLUSTER=1 tests/local/kind-controller.sh      keep the cluster afterwards
#   KIND_CLUSTER=name tests/local/kind-controller.sh   use that cluster; an existing one is kept
#   IMAGE=name:tag tests/local/kind-controller.sh      use that image instead of building one
set -eu
cd "$(dirname "$0")/../.."

CLUSTER=${KIND_CLUSTER:-odigos-mitigation-controller}
CTX=kind-$CLUSTER
NS=odigos-system
NAME=odigos-mitigation-controller
k() { kubectl --context "$CTX" "$@"; }
kn() { k -n "$NS" "$@"; }

TMP=$(mktemp -d)
created=0
cleanup() {
	rm -rf "$TMP"
	if [ "$created" = 1 ] && [ -z "${KEEP_CLUSTER:-}" ]; then
		kind delete cluster --name "$CLUSTER"
	fi
}
trap cleanup EXIT

failed=0
pass() { echo "ok    $*"; }
fail() { echo "FAIL  $*"; failed=1; }
# accept DESCRIPTION COMMAND...: the command must succeed.
accept() {
	desc=$1; shift
	if out=$("$@" 2>&1); then pass "$desc"; else fail "$desc: $out"; fi
}

echo "== images"
if [ -z "${IMAGE:-}" ]; then
	IMAGE=odigos-enterprise-mitigation:kind
	docker build -f Dockerfile --secret id=github_token,env=GITHUB_TOKEN -t "$IMAGE" ..
fi
ARCH=$(docker version -f '{{.Server.Arch}}')
(
	cd tests/local/jwt-service
	GOWORK=off CGO_ENABLED=0 GOOS=linux GOARCH=$ARCH go build -o "$TMP/server" ./server
	GOWORK=off CGO_ENABLED=0 GOOS=linux GOARCH=$ARCH go build -o "$TMP/client" ./client
)
printf 'FROM scratch\nCOPY server client /\nENTRYPOINT ["/server"]\n' >"$TMP/Dockerfile"
docker build -q -t jwt-service:kind "$TMP" >/dev/null

if ! kind get clusters 2>/dev/null | grep -qx "$CLUSTER"; then
	created=1
	kind create cluster --name "$CLUSTER" --wait 120s
fi
kind load docker-image --name "$CLUSTER" "$IMAGE" jwt-service:kind

k apply --server-side -f config/crd/ >/dev/null
k create namespace "$NS" --dry-run=client -o yaml | k apply -f - >/dev/null
sed -e 's|binaryPath: .*|binaryPath: /server|' -e 's/^  mode: audit$/  mode: enforce/' mitigations/cve-2025-30204.yaml | k apply -f - >/dev/null

echo "== the controller"
sed "s|image: .*|image: $IMAGE|" config/controller/controller.yaml | k apply -f - >/dev/null
accept "available, so its probes pass" kn rollout status "deploy/$NAME" --timeout=120s
holder() { kn get lease "$NAME" -o jsonpath='{.spec.holderIdentity}'; }
pod=$(kn get pods -l "app.kubernetes.io/name=$NAME" -o jsonpath='{.items[0].metadata.name}')
for _ in $(seq 60); do [ -n "$(holder 2>/dev/null)" ] && break; sleep 1; done
case "$(holder)" in
"$pod"_*) pass "its pod holds the Lease" ;;
*) fail "the Lease is held by \"$(holder)\", want $pod" ;;
esac
if kn logs "$pod" | grep -qiE 'forbidden|"level":"error"'; then
	fail "its log has errors: $(kn logs "$pod" | grep -iE 'forbidden|"level":"error"' | head -3)"
else
	pass "no errors in its log, so its Role is enough"
fi

# may WANT VERB RESOURCE...: whether its service account may do that.
SA=system:serviceaccount:$NS:$NAME
may() {
	want=$1; shift
	got=$(kn auth can-i "$@" --as "$SA" 2>/dev/null || true)
	if [ "$got" = "$want" ]; then pass "may $*: $got"; else fail "may $*: $got, want $want"; fi
}
may yes update "leases/$NAME"
may no update leases/another
may no get secrets
may no get pods
may no list mitigations.mitigation.odigos.io
may no create pods

echo "== the agent and a vulnerable service"
k apply -f - >/dev/null <<EOF
apiVersion: v1
kind: ServiceAccount
metadata: { name: mitigation-agent, namespace: $NS }
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata: { name: mitigation-agent }
rules:
  - { apiGroups: [mitigation.odigos.io], resources: [mitigations], verbs: [get, list, watch] }
  - { apiGroups: [mitigation.odigos.io], resources: [binaryprofiles], verbs: [get, list, watch, create, update, patch] }
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata: { name: mitigation-agent }
subjects: [{ kind: ServiceAccount, name: mitigation-agent, namespace: $NS }]
roleRef: { apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: mitigation-agent }
---
apiVersion: apps/v1
kind: DaemonSet
metadata: { name: mitigation-agent, namespace: $NS }
spec:
  selector: { matchLabels: { app: mitigation-agent } }
  template:
    metadata: { labels: { app: mitigation-agent } }
    spec:
      serviceAccountName: mitigation-agent
      hostPID: true
      tolerations: [{ operator: Exists }]
      containers:
        - name: agent
          image: $IMAGE
          # A kind node is a container: the kernel's process events name PIDs
          # the node does not know, so only scan.
          args: [-in-cluster, -legos=/legos, -detector=false, -reconcile=2s]
          securityContext: { privileged: true }
          readinessProbe: { httpGet: { path: /readyz, port: 55684 }, periodSeconds: 2 }
---
apiVersion: apps/v1
kind: Deployment
metadata: { name: jwt-service }
spec:
  selector: { matchLabels: { app: jwt-service } }
  strategy: { type: Recreate }
  template:
    metadata: { labels: { app: jwt-service } }
    spec:
      containers: [{ name: server, image: jwt-service:kind }]
EOF
accept "the agent is ready" kn rollout status ds/mitigation-agent --timeout=120s
accept "the service runs" k rollout status deploy/jwt-service --timeout=120s

attached() { kn logs ds/mitigation-agent | grep -c '"msg":"attached"' || true; }
wait_attached() { # N: until the agent has attached N times
	for _ in $(seq 60); do
		[ "$(attached)" -ge "$1" ] && return
		sleep 1
	done
	fail "the agent attached $(attached) times, want $1: $(kn logs ds/mitigation-agent | grep -E '"level":"(warn|error)"' | tail -3)"
}
# blocked WHEN: ten exploit requests cost the server 59 MB when each is
# blocked, and 212 MB when none is; a valid token still works.
blocked() {
	out=$(k exec deploy/jwt-service -- /client -url http://127.0.0.1:8080 -n 10 exploit)
	mb=$(echo "$out" | sed -n 's/.*server allocated \([0-9]*\) MB.*/\1/p')
	if [ -n "$mb" ] && [ "$mb" -lt 100 ]; then pass "$1: the exploit is blocked ($mb MB)"; else fail "$1: the exploit is not blocked: $out"; fi
	out=$(k exec deploy/jwt-service -- /client -url http://127.0.0.1:8080 valid)
	case "$out" in *"HTTP 200"*) pass "$1: a valid token works" ;; *) fail "$1: a valid token: $out" ;; esac
}
wait_attached 1
blocked "controller running"

echo "== without the controller"
kn scale "deploy/$NAME" --replicas=0 >/dev/null
accept "its pod is gone" kn wait --for=delete "pod/$pod" --timeout=60s
[ -z "$(holder)" ] && pass "it let the Lease go" || fail "the Lease is still held by $(holder)"
blocked "controller stopped"
k rollout restart deploy/jwt-service >/dev/null
accept "the service restarted" k rollout status deploy/jwt-service --timeout=120s
wait_attached 2
blocked "service started without a controller"
detached=$(kn logs ds/mitigation-agent | grep -c '"msg":"detached"' || true)
[ "$detached" = 1 ] && pass "the agent detached once, from the service pod that ended" || fail "the agent detached $detached times, want 1"

echo "== the controller again"
kn scale "deploy/$NAME" --replicas=1 >/dev/null
accept "available" kn rollout status "deploy/$NAME" --timeout=120s
for _ in $(seq 30); do [ -n "$(holder)" ] && break; sleep 1; done
[ -n "$(holder)" ] && pass "the new pod holds the Lease" || fail "nobody holds the Lease"
blocked "controller back"

if [ "$failed" != 0 ]; then
	echo
	echo "some checks FAILED"
	exit 1
fi
echo
echo "all checks passed"
