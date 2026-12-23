#!/bin/sh
# Install the mitigation.odigos.io CRDs (config/crd) on kind, then check that the API server
#   - accepts lego-ebpf's test catalog Mitigations (its tests/flow/mitigations/, read from the
#     lego-ebpf module go.mod requires) and the valid objects in tests/crd/valid,
#   - refuses every file in tests/crd/invalid with the message on its first line,
#   - keeps builds and profile identities immutable,
#   - caps a build's artifact bytes,
#   - deletes builds, attachments and profiles with their owning Mitigations.
#
# Runs on the host, not in the build container: it needs docker, kind, kubectl and go.
#   tests/local/kind-crds.sh                     create a cluster, check, delete the cluster
#   KEEP_CLUSTER=1 tests/local/kind-crds.sh      keep the cluster afterwards
#   KIND_CLUSTER=name tests/local/kind-crds.sh   use that cluster; an existing one is kept
set -eu
cd "$(dirname "$0")/../.."

# The catalog holds tool-injection, which the build, attachment and ownership checks below use.
LEGO_EBPF_DIR=${LEGO_EBPF_DIR:-$(GOWORK=off go list -m -f '{{.Dir}}' github.com/odigos-io/lego-ebpf)}
CATALOG=$LEGO_EBPF_DIR/tests/flow/mitigations
[ -e "$CATALOG/tool-injection.yaml" ] || { echo "no $CATALOG/tool-injection.yaml"; exit 1; }

CLUSTER=${KIND_CLUSTER:-odigos-mitigation-crds}
CTX=kind-$CLUSTER
k() { kubectl --context "$CTX" "$@"; }

created=0
if ! kind get clusters 2>/dev/null | grep -qx "$CLUSTER"; then
	kind create cluster --name "$CLUSTER" --wait 120s
	created=1
fi
cleanup() {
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

# refuse DESCRIPTION MESSAGE COMMAND...: the command must fail, saying MESSAGE.
refuse() {
	desc=$1; want=$2; shift 2
	if out=$("$@" 2>&1); then
		fail "$desc was accepted"
	elif printf '%s' "$out" | grep -qF -- "$want"; then
		pass "$desc refused: $want"
	else
		fail "$desc refused without \"$want\": $out"
	fi
}

KINDS=mitigations,binaryprofiles,mitigationbuilds,mitigationattachments
PROFILE=sha256-fca420239638cc8bfa899a549b6eb175
BUILD=tool-injection.$PROFILE.32381523e63197c9
ATTACHMENT=tool-injection.kind-control-plane
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"; cleanup' EXIT

echo "== install on $CTX ($(k version -o json | sed -n 's/.*"gitVersion": "\(v[^"]*\)".*/\1/p' | tail -1))"
k apply --server-side -f config/crd/ >/dev/null
for crd in $(echo $KINDS | tr , ' '); do
	accept "CRD $crd established" k wait --for=condition=Established --timeout=60s "crd/$crd.mitigation.odigos.io"
done
k delete "$KINDS" --all --wait >/dev/null

echo "== catalog Mitigations and valid objects"
for f in "$CATALOG"/*.yaml tests/crd/valid/*.yaml; do
	accept "$f" k create -f "$f"
done
mode=$(k get mitigation default-mode -o jsonpath='{.spec.mode}')
[ "$mode" = audit ] && pass "mode defaults to audit" || fail "mode defaulted to \"$mode\""
at=$(k get mitigation default-mode -o jsonpath='{.spec.rules[0].at}')
[ "$at" = entry ] && pass "a rule's at defaults to entry" || fail "at defaulted to \"$at\""

echo "== invalid objects"
for f in tests/crd/invalid/*.yaml; do
	want=$(sed -n '1s/^# expect: //p' "$f")
	[ -n "$want" ] || { fail "$f has no '# expect:' first line"; continue; }
	refuse "$f" "$want" k create --dry-run=server -f "$f"
done

echo "== artifact size cap (256 KiB encoded)"
artifact() { # BYTES: the valid build with an artifact of BYTES random bytes
	data=$(head -c "$1" /dev/urandom | base64 | tr -d '\n')
	sed "s|^    data: .*|    data: $data|" tests/crd/valid/mitigationbuild.yaml >"$TMP/build.yaml"
	echo "$TMP/build.yaml"
}
k delete mitigationbuild "$BUILD" >/dev/null
accept "artifact of exactly 262144 bytes" k create --dry-run=server -f "$(artifact 262144)"
refuse "artifact of 262147 bytes" "Too long" k create --dry-run=server -f "$(artifact 262147)"
k create -f tests/crd/valid/mitigationbuild.yaml >/dev/null

echo "== immutability"
refuse "editing a build's spec" "a build is immutable" \
	k patch mitigationbuild "$BUILD" --type=merge -p '{"spec":{"inputs":{"engineVersion":"v9"}}}'
refuse "editing a profile's digest" "digest is immutable" \
	k patch binaryprofile "$PROFILE" --type=merge -p '{"spec":{"digest":"sha256:0000000000000000000000000000000000000000000000000000000000000000"}}'
refuse "editing a profile's architecture" "architecture is immutable" \
	k patch binaryprofile "$PROFILE" --type=merge -p '{"spec":{"architecture":"amd64"}}'
accept "adding facts about a function to a profile" \
	k patch binaryprofile "$PROFILE" --type=json -p '[{"op":"add","path":"/spec/functions/-","value":{"name":"main.decode","present":true}}]'
refuse "moving an attachment to another node" "mitigation and nodeName are immutable" \
	k patch mitigationattachment "$ATTACHMENT" --type=merge -p '{"spec":{"nodeName":"kind-worker"}}'

echo "== status"
accept "agent reports processes" k patch mitigationattachment "$ATTACHMENT" --subresource=status --type=merge -p \
	'{"status":{"mitigationGeneration":1,"processes":{"matched":2,"enforcing":0,"auditing":1,"refused":1},"attached":[{"pid":4211,"startTime":991823,"state":"Auditing"},{"pid":4388,"startTime":992007,"state":"Refused","reason":"FunctionNotFound"}]}}'
refuse "a Refused process without a reason" "a Refused process needs a reason" \
	k patch mitigationattachment "$ATTACHMENT" --subresource=status --type=merge -p \
	'{"status":{"attached":[{"pid":1,"startTime":1,"state":"Refused"}]}}'
accept "controller reports coverage" k patch mitigation tool-injection --subresource=status --type=merge -p \
	'{"status":{"observedGeneration":1,"processes":{"matched":2,"enforcing":0,"auditing":1,"refused":1,"unknown":0}}}'
accept "build reports success" k patch mitigationbuild "$BUILD" --subresource=status --type=merge -p \
	'{"status":{"conditions":[{"type":"Succeeded","status":"True","reason":"Built","message":"","lastTransitionTime":"2026-11-15T00:00:00Z"}]}}'
header=$(k get mitigations | head -1)
case "$header" in
*MODE*MATCHED*ENFORCING*AUDITING*REFUSED*UNKNOWN*) pass "kubectl get mitigations shows each state against matched" ;;
*) fail "kubectl get mitigations header: $header" ;;
esac
found=$(k get mitigationattachments --field-selector spec.nodeName=kind-control-plane -o name)
[ "$found" = "mitigationattachment.mitigation.odigos.io/$ATTACHMENT" ] && pass "attachments select by spec.nodeName" ||
	fail "field selector spec.nodeName returned: $found"
echo
k get odigos-mitigation
echo

echo "== ownership and cleanup"
owner() { # NAME: an owner reference to that Mitigation
	printf '{"apiVersion":"mitigation.odigos.io/v1alpha1","kind":"Mitigation","name":"%s","uid":"%s"' \
		"$1" "$(k get mitigation "$1" -o jsonpath='{.metadata.uid}')"
}
controller='"controller":true}'
k patch mitigationbuild "$BUILD" --type=merge -p "{\"metadata\":{\"ownerReferences\":[$(owner tool-injection),$controller]}}" >/dev/null
k patch mitigationattachment "$ATTACHMENT" --type=merge -p "{\"metadata\":{\"ownerReferences\":[$(owner tool-injection),$controller]}}" >/dev/null
k patch binaryprofile "$PROFILE" --type=merge -p "{\"metadata\":{\"ownerReferences\":[$(owner tool-injection)},$(owner default-mode)}]}}" >/dev/null
k delete mitigation tool-injection --wait >/dev/null
accept "deleting a Mitigation deletes its build" k wait --for=delete "mitigationbuild/$BUILD" --timeout=60s
accept "deleting a Mitigation deletes its attachment" k wait --for=delete "mitigationattachment/$ATTACHMENT" --timeout=60s
sleep 3
accept "a profile stays while another Mitigation owns it" k get binaryprofile "$PROFILE"
k delete mitigation default-mode --wait >/dev/null
accept "the profile goes with its last owner" k wait --for=delete "binaryprofile/$PROFILE" --timeout=60s

k delete "$KINDS" --all --wait >/dev/null
echo
if [ "$failed" = 0 ]; then echo "all checks passed"; else echo "some checks FAILED"; fi
exit "$failed"
