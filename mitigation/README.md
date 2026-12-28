# mitigation

`mitigation` is the node agent of Odigos mitigations. It finds the processes
a Mitigation targets and publishes a profile of each binary build they run.
With a lego library it also compiles, loads and attaches each matching
Mitigation's rules to those processes, and detaches them when the process
exits or the Mitigation goes.

The rule engine (compiler, legos, the `mitigation.odigos.io/v1alpha1` Go
types) lives in [lego-ebpf](https://github.com/odigos-io/lego-ebpf); this
module imports it as a Go library. The CRDs of those types are here, in
`config/crd` (see "CRDs" below).

## Modes

```
mitigation [flags] -kubeconfig FILE   Mitigations from the cluster; profiles written to it
mitigation [flags] -in-cluster        the same, with the pod's service account
  add -legos DIR to either to also load and attach programs
mitigation [flags] FILE|DIR...        Mitigations from YAML files; profiles printed
mitigation profile [flags] PID        the profile of one process, and whether a build fits it
mitigation copy SRC DST               copy a directory; how the catalog leaves its image
mitigation controller [flags]         odigos-mitigation-controller; see "The controller"
```

With `-kubeconfig` or `-in-cluster` the agent watches Mitigations in the
cluster and writes BinaryProfiles there. With YAML files instead, it prints
the profiles, and reads the files again when they change (it checks every
`-watch`, 10 seconds by default) or on SIGHUP. A set of files that does not
parse is reported and the Mitigations already loaded stay in force. A
directory may be a mounted ConfigMap. The image starts on `/mitigations`,
the Mitigations in `mitigations/`.

A directory with a `CATALOG.json` is the mitigation catalog, as the catalog
image of `odigos-io/security-mitigations` holds it under `/catalog`: the agent
loads the Mitigations that index names and leaves the catalog's other files
alone. `mitigation copy SRC DST` is how the files leave the catalog image: an
init container made from it runs this binary from a shared volume.

With `-legos DIR` the rules compile against the facts the agent read for the
process's binary build, the ones it publishes as its profile, so the binary
needs debug info (see "Coverage"). A Mitigation that does not compile against a build, or that WASP could not apply to it, is refused there,
with the problem in the log, and the others on the process still attach. So is
one for other versions of the library than the binary's (see "Affected
versions").

Every discovery event and, in file mode, every profile is printed on standard
output, one line each:

```
matched pid=4211 start=991823 exe=/app/demoapp mitigations=tool-injection reason=exec
profile name=sha256-68ef7a3f... digest=sha256:68ef7a3f... arch=arm64 go=go1.26.10 build-id=3tjP... functions=main.runTool@0xac2b0 owners=tool-injection
gone pid=4211 start=991823 exe=/app/demoapp mitigations=tool-injection reason=exited
```

The log goes to standard output too, as JSON lines from `common/logger`
(component `mitigation`, subsystem `agent`):

```
{"level":"info","ts":"2026-12-16T13:26:48.181Z","caller":"agent/enforce.go:257","msg":"attached","component":"mitigation","subsystem":"agent","mitigation":"golang-jwt-oversized-token","rule":"empty-oversized-token","pid":25617,"symbol":"github.com/golang-jwt/jwt/v5.(*Parser).ParseUnverified","mode":"audit","coverage":"full"}
```

## Flags and environment

| Flag | Default | |
| --- | --- | --- |
| `-proc` | `ODIGOS_PROC_DIR`, else `/proc` | where the proc filesystem is mounted; the host's, for an agent in a pod |
| `-reconcile` | `10s` | how often to scan `/proc` for missed events; also how often a failed attach is tried again |
| `-detector` | `true` | follow kernel process events through runtime-detector; `false` scans only |
| `-kubeconfig`, `-in-cluster` | | read Mitigations from, and write BinaryProfiles to, a cluster |
| `-legos` | | directory of lego objects and manifests; set it to attach programs |
| `-lacks` | | kernel helpers and features the node lacks; `bpf_probe_write_user` writes user memory through WASP too |
| `-watch` | `10s` | file mode: how often to check the files for changes |
| `-v` | `false` | debug logging, the same as `ODIGOS_LOG_LEVEL=debug` |
| `-health-probe-bind-port` | `55684` | serves `/healthz`, and `/readyz` once the first scan of processes is done; `0` serves nothing |

`ODIGOS_LOG_LEVEL` (`error`, `warn`, `info`, `debug`) sets the log level.
Mitigations and BinaryProfiles are cluster-scoped and profiles are shared by
every node, so the agent needs no node name or namespace.

## Privileges

The agent loads eBPF programs, attaches uprobes, and ptraces the processes it
enforces on for WASP's handshake. Run it privileged, as root, in the host's
PID namespace (`hostPID: true`), with tracefs for process events (or
`-detector=false`, which finds processes by scanning `/proc` only). In a
cluster its service account needs:

```yaml
rules:
  - apiGroups: ["mitigation.odigos.io"]
    resources: ["mitigations"]
    verbs: ["get", "list", "watch"]
  - apiGroups: ["mitigation.odigos.io"]
    resources: ["binaryprofiles"]
    verbs: ["get", "list", "watch", "create", "update", "patch"]
```

## WASP

Rules replace registers and skip functions through WASP (and write user
memory through it with `-lacks bpf_probe_write_user`): the probe stages the
write in maps shared with the process and signals it, and a SIGUSR1 handler
inside the process applies it. The agent runs WASP's handshake with each
process such a rule attaches to: it maps the shared maps into the process and
installs the handler, chained to the process's own SIGUSR1 handler.

So the handshake must run after the process installed that handler. A Go
program does once its runtime starts; one the agent finds right after its
exec has not yet, and a runtime that starts after the handshake replaces
WASP's handler, so every write would be lost while the agent still logs
`acted`. The agent therefore waits: when `SIGUSR1` is not yet in the
process's `SigCgt` (`/proc/<pid>/status`), it logs `waiting for the process
to install its SIGUSR1 handler before the WASP handshake` once, checks again
every 50 ms, and attaches as soon as the bit is set. It gives up after 60
seconds with one error naming the process. Until then the process runs
unmitigated. A process that exits while it waits is dropped.

An attach that fails for another reason is logged once and tried again every
`-reconcile`, at most 5 times, then given up with one error. Each Mitigation
waits, is tried again and is given up on its own.

Known gap: a process that execs its own binary again keeps its PID, start
time and executable, so discovery sees the same image and the agent does
nothing, while the exec dropped WASP's maps and handler. The rule stops acting
from then on, with no event and no log line (`make race-reexec` shows it: 59 MB
before the re-exec, 212 MB after; it exits non-zero until this is fixed).

## Several Mitigations on one process

Each Mitigation of a process is loaded and attached on its own. Rule ids need
to be unique only within a Mitigation: events name `mitigation/rule`. One that
is refused, fails to load, changes or goes leaves the others attached. Its
rules are compiled against facts read for it alone, once per binary build:
about 0.1 s for a 26 MB binary.

When rules of two Mitigations match the same call, each sees the arguments the
caller passed, whatever the other sets through WASP, and each reports its own
event. What the call gets:

| Rules | Result |
| --- | --- |
| Set different parameters or fields | both changes |
| Set the same parameter | one of the values; which one is not controlled |
| Skip with an error, and a set or a skip with constants | the error |
| Two skips with constants, or two with errors | one of the results; which one is not controlled |

A rule that loses to a skip reports `acted` when it ran before it, and `action
failed` with status -114 when it ran after it. The rules on one call share
WASP's 8 writes, and one that finds no room reports `action failed`: a rule that
sets many parameters can keep another from skipping the call.

`make separate` checks this, except for two skips with errors and a call out of
room.

## Affected versions

A Mitigation says which versions of which Go module it is for in an annotation,
as the catalog writes it:

```yaml
metadata:
  annotations:
    mitigation.odigos.io/affects: '{"module":"github.com/golang-jwt/jwt/v5","versions":[{"introduced":"5.0.0-rc.1","fixed":"5.2.2"}]}'
```

Before it attaches, the agent compares them with the module version in the
binary's Go build information. It refuses with one log line, whose `reason` is:

- `NotAffected`: the version is outside every range, so fixed already or from
  before the flaw.
- `VersionUnknown`: it cannot be told, and the agent does not guess. The binary
  has no build information or does not list the module; the module is replaced
  by a fork or a directory; the version is `(devel)` or was built with
  uncommitted changes; it is a commit between two releases that the fix may or
  may not be in; or the annotation does not parse.

Versions compare as semantic versions, the way Go's vulnerability database
does: v5.2.2-rc.1 comes before v5.2.2, so it counts as affected. A commit
without a tag (`v5.2.2-0.20250101000000-abcdef123456`) has a known place only
when the releases on both sides of it are on the same side of the fix, or when
the annotation names the fix by such a version too. A module replaced by another
version of itself counts as that version.

A Mitigation without the annotation attaches to every binary it matches.

## Coverage

A stripped binary (`-ldflags=-s` or `-w`) has no DWARF debug info. Every
Mitigation is refused there with `no debug info` (`reason` `NoDebugInfo`), also
one whose rules name nothing but their function: which of its calls a rule
would miss could not be told.

Go copies the body of a small function into its callers (inlining), and a probe
on the function does not fire for those calls. The Mitigation is still attached,
for the calls that do reach it, but it is never reported as covering all of them:
its `attached` lines say `"coverage":"partial"` instead of `"full"`, and one
warning, `not fully protected`, lists the callers. Its `reason` is
`InlinedCalls`, or `InliningUnknown` when the debug info could not be read. A
function inlined everywhere has no code to attach to; that refusal lists the
callers too.

The agent reads this from the whole of the binary's DWARF, once per binary and
Mitigation and after it attached: 0.65 s for a 72 MB binary. DWARF misses one
case: a copy in a caller from another package that left no instruction of its
own.

## Process discovery

- Kernel events from [runtime-detector](https://github.com/odigos-io/runtime-detector)
  are hints only. The agent always reads the process from `/proc` again, so a
  duplicate or out-of-order event changes nothing.
- A process image is a PID, its start time and its executable's inode. When
  any of them changes, the old image is gone and the new one is matched: an
  exit, a reused PID, an exec into another binary.
- `binaryPath` is the executable's path as the process sees it: inside its
  container, or inside its chroot.
- A scan of `/proc` every `-reconcile` catches what the events miss.
  runtime-detector does not hook `execveat`, and when a thread other than the
  main one execs, it reports the process as exited.
- runtime-detector does not ship its compiled eBPF programs, so
  `make generate` runs its `make generate` in the module cache, as odiglet
  does.

## Binary profiles

- The agent reads each executable once, through `/proc/<pid>/exe`, which
  opens the very file the process runs, even after it was replaced on disk.
  Every process of that file shares the result.
- A profile holds the content digest, which is its identity and its name,
  the Go or GNU build ID, the architecture, the Go version, and facts for the
  functions the Mitigations' rules attach to. Never the whole symbol table,
  and at most 256 functions.
- A rule on a generic function (`main.Max[...]`) puts each of its
  instantiations in the profile, and one on a closure each copy of it. The
  types on every name the rules use are laid out however many pointers deep,
  and the package-level errors their skips return are listed.
- A stripped Go binary has no symbol table; its functions come from the
  pclntab.
- Agents on different nodes write the same profile. Each only adds functions
  and owners, and a conflicting write is retried on the fresh object.
- Just before attaching, the agent checks that the process is the same one
  and still runs a binary with the build's digest.
- `mitigation profile [-functions ...] [-resolve FUNC:NAME,...] [-expect
  DIGEST] PID` shows one process's profile, resolves names the way a rule
  would, and exits 3 when a build for DIGEST is stale for it.

## The controller

`mitigation controller` is odigos-mitigation-controller: a one-replica
Deployment, on the agent's image, for the work that concerns the cluster and
not a node. It will own the catalog, the status combined from the agents'
reports, and cleanup. It does none of these yet: today it holds a leader
election Lease and serves `/healthz` and `/readyz` on port 8081.

It keeps no state of its own, and no database: state is in Kubernetes objects.
The agents read Mitigations from the API server and never talk to the
controller, so they enforce the same while it is stopped.

`config/controller/controller.yaml` deploys it to `odigos-system`, unprivileged.
Its Role allows its own Lease and leader election events, and nothing else;
what it comes to own adds its permissions there. The Lease is for the moments
when two pods run, such as a rolling update.

`tests/local/kind-controller.sh` runs on the host (docker, kind, kubectl, go,
`GITHUB_TOKEN`): on a throwaway kind cluster it checks the probes, the Lease and
the permissions, then attacks a vulnerable JWT service with the controller
running, scaled to 0, and back. `IMAGE=name:tag` uses an image you have built.

## Build and test

Everything runs in a privileged Linux container: loading eBPF programs and
attaching uprobes needs one. lego-ebpf's build image (`lego-dev`) has the
tools:

```
docker run --rm --privileged --pid=host -e GITHUB_TOKEN -e GOWORK=off \
    -e GOPRIVATE='github.com/odigos-io/*' -v ~/code/odigos:/code/odigos \
    -w /code/odigos/mitigation lego-dev make test
```

| Target | |
| --- | --- |
| `make generate` | runtime-detector's eBPF objects, in the module cache |
| `make manifests` | the CRDs in `config/crd`, from the lego-ebpf types |
| `make legos` | the lego objects and manifests, built by lego-ebpf's Makefile into `build/legos` |
| `make build` | `build/mitigation` |
| `make test` | `go test ./...` |
| `make discovery` | process discovery against real processes and kernel events |
| `make profiles` | binary profiles of real processes |
| `make jwt-demo` | CVE-2025-30204 on a real service, through the agent |
| `make race-agent-first` | `RUNS` fresh servers started after the agent, under CPU starvation; every exploit must be enforced |
| `make race-control` | the same with the server started first |
| `make race-reexec` | a process that execs its own binary again after the agent attached |
| `make separate` | two Mitigations with the same rule ids on one process, meeting on the same calls |

`go.mod` requires a released lego-ebpf version. Never pin a commit of a branch:
once the branch is squash-merged and deleted, Go can no longer fetch it. A
lego-ebpf release opens the pull request here that bumps it and regenerates the
CRDs (`.github/workflows/update-instrumentation-agents-version.yml`); by hand,
in `odiglet/`: `make -f agent-deps.mk upgrade-agent INSTRUMENTATION_AGENT=lego-ebpf
AGENT_VERSION=vX.Y.Z`. To work on both repositories at once, add a local
`replace github.com/odigos-io/lego-ebpf => ../../lego-ebpf` and do not commit
it: it points outside the `Dockerfile`'s build context.

### The image, CI and releases

From the repository root, with `GITHUB_TOKEN` set to a token that reads the
private modules:

```
make build-mitigation TAG=dev        registry.odigos.io/odigos-enterprise-mitigation:dev
make load-to-kind-mitigation TAG=dev the same, into the kind cluster
```

`make build-images` leaves it out: nothing installs the agent yet.

A pull request that touches the agent, `common/` or `procdiscovery/` runs
`.github/workflows/mitigation.yaml`. It builds the image on Depot
(`mitigation.docker-bake.hcl`) and scans it, and runs `make test` and
`make discovery profiles jwt-demo separate` on arm64 and amd64; on amd64 the
second one does not block.

A release tag publishes the image for amd64 and arm64 and signs it, with the
other components' (`.github/workflows/publish-modules.yml`). A failure there does
not hold up the release: promoting a release candidate without this image only
warns, and the CLI release (`release.yml`) does not wait for it.

## With odiglet on the same process

`make coexist` runs one Go HTTP service that odiglet's Go instrumentation
traces and the agent enforces on. The tracer is the library odiglet uses, at
the versions odiglet's `go.mod` pins, in a program of its own
(`tests/local/coexist`, a separate module, so each side keeps its own
ebpf-core version as on a node). It starts the tracer first, the agent first,
both at once, and the agent again after the tracer; then it stops one of the
two, all while the service gets requests. After each step it checks the
service's answers, the spans and the agent's events, also for rules on a
function the tracer hooks too. All of it runs twice: with
`bpf_probe_write_user`, and with `ODIGOS_FORCE_WASP=true` and the agent's
`-lacks bpf_probe_write_user`, which stand for a kernel that refuses that
helper.

It exits non-zero: 8 of 24 runs passed on a busy machine (arm64, Linux 7.0;
tracer on ebpf-core v0.45.0, agent on v0.44.0). The number changes with the
machine's load, as refused writes fail a run in either mode. With
`bpf_probe_write_user` both sides work in every order, and attaching or
stopping one side under load never crashed the service; of the points below,
only the refused writes showed up. What fails:

- **Forced WASP, agent attached last, same function: a register write of 0 is
  lost.** The kernel runs the agent's probe first. The tracer's library still
  compiles its eBPF code with v0.43.0, which takes a queued write whose value
  is 0 for a free entry and overwrites it. A skip then returns with garbage in
  its result registers, which made requests fail with a nil dereference.
- **Forced WASP: one side overwrites the other's bytes, and the service can
  crash.** Both put the bytes they write in WASP's direct-write area, each
  with its own offset into it. The tracer leaves Kafka headers there for the
  service to read later: the service died with SIGSEGV at address 100, the
  value a rule had set. Under load, one or two in 100,000 of its HTTP calls
  got a 400, as the `traceparent` header went out broken.
- **Under load a write can be refused**, in either mode and also with the
  agent alone. WASP has room for the writes of two threads per CPU; when both
  are taken the agent logs `action failed` with status -2 or -28 and the call
  goes through unchanged.
- **Forced WASP, long load: the service died, rarely**, also with the agent
  alone (1 of 24 services in 45 s at full CPU; not part of `make coexist`).
  ebpf-core v0.45.0 fixes a crash that fits (e2342bd); with that handler none
  of 24 died. The agent still installs v0.44.0's when it attaches first.
- **Both started at the same moment, one may not attach** (seen once): each
  briefly traces the process with ptrace, which allows one tracer at a time.
  The tracer failed with `failed to seize thread: operation not permitted`.

`EBPF_CORE=v0.45.0 make coexist` builds the tracer, its eBPF programs
included, on that ebpf-core. That fixes the first point. Raising ebpf-core in
odiglet's `go.mod` does not: the library compiles its eBPF programs with the
version in its own `go.mod`.

A process keeps the WASP signal handler of the first side that attached for
its whole life. One that an odiglet with ebpf-core v0.43.0 or older attached to
first loses the agent's register writes in forced WASP: `set` on an argument
and `skip` do nothing, while the agent logs `acted`, until it restarts.

## CRDs

`config/crd` holds the CRDs of the four `mitigation.odigos.io/v1alpha1`
objects (Mitigation, BinaryProfile, MitigationBuild, MitigationAttachment).
They are generated: `make manifests` runs controller-gen v0.19.0, the version
`api/Makefile` uses, over the Go types and kubebuilder markers in the
lego-ebpf version `go.mod` requires, and writes here, never into the module
directory. Do not edit them by hand. `config/crd/crd_test.go` checks them
against the Go constants (kinds, plurals, the size caps the markers repeat).

`tests/local/kind-crds.sh` runs on the host (docker, kind, kubectl, go): it
installs the CRDs on a throwaway kind cluster and checks that the API server
accepts lego-ebpf's catalog Mitigations and `tests/crd/valid`, refuses each
object in `tests/crd/invalid` with the message on its first line, and
enforces immutability, the artifact size cap and cleanup through owner
references. `KEEP_CLUSTER=1` keeps the cluster; `KIND_CLUSTER=name` uses an
existing one.

## A real CVE: CVE-2025-30204

`github.com/golang-jwt/jwt/v5` up to v5.2.1 splits the untrusted token on `.`
in `(*Parser).ParseUnverified` before checking its shape, so a header made of
dots makes the server allocate about 16 bytes per byte received. The rule in
`mitigations/cve-2025-30204.yaml` empties a token longer than
8 KiB, which the library already rejects as malformed:

```yaml
  - id: 3020401
    name: empty-oversized-token
    function: github.com/golang-jwt/jwt/v5.(*Parser).ParseUnverified
    when: size(tokenString) > 8192
    then:
      set: { tokenString: "" }
```

`make jwt-demo` builds `tests/local/jwt-service`, an HTTP service that checks
an HS256 token with the vulnerable library, runs the agent on a directory of
Mitigations, changes the directory and sends the agent SIGHUP. Each time it
shows what ten 976 KB exploit requests cost the server:

| Step | Server memory for 10 exploits | Events |
| --- | --- | --- |
| No Mitigation | 212 MB | none |
| Audit (the default) | 212 MB | 10 `would act` |
| Enforce | 59 MB | 10 `acted` |
| Removed | 212 MB | none |
| v5.2.2, the Mitigation is refused | 59 MB | none |

It also shows that the agent refuses a stripped build of the server, and
reports a rule on an inlined function as partial.

Measured on Docker Desktop, arm64, kernel 7.0.14.

## Not done yet

- `pkg/kube` watches Mitigations with a hand-rolled client-go informer and REST
  client; odigos components use a controller-runtime manager and generated
  clients.
- `pkg/discovery` follows runtime-detector directly; odiglet has its own
  instrumentation/detector stack.
- The Mitigation and BinaryProfile types live in lego-ebpf, not in odigos
  `api/`.
- No enterprise token check (`odigosauth.AssertEnterpriseOdigosToken`): a
  licensing decision for the owner.
- Nothing installs `config/controller`: there is no Helm chart for the agent
  either.
- No helm chart or dependabot entry. The CRDs in `config/crd` are not in the
  Helm chart, and nothing syncs them there (as `api/Makefile`'s
  `sync-helm-crd` does for `api/`).
- Versions differ from odiglet's: ebpf-core v0.44.0 (odiglet v0.43.0),
  runtime-detector v0.0.27 (odiglet v0.0.28), client-go and apimachinery
  v0.35.0 (odiglet v0.35.4).
