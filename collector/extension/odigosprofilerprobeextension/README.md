# odigosprofilerprobeextension

Lets eBPF instrumentations ask the eBPF profiler for the current thread's stack at moments they
choose, such as when a sampled span starts, instead of only on the profiler's timer. The profiler
links each stack to the span running on the thread, so the stacks show the code behind a specific
operation.

## Flow

```mermaid
%%{init: {"themeVariables": {"fontSize": "18px"}, "flowchart": {"wrappingWidth": 460, "nodeSpacing": 30, "rankSpacing": 60, "subGraphTitleMargin": {"top": 6, "bottom": 18}}}}%%
flowchart TB
    subgraph KERNEL["`**Kernel: eBPF programs**`"]
        direction TB
        I["`**Instrumentation probe**
        an event of interest happens, e.g. a sampled span starts`"]
        G["`**Gate** (this extension)
        drops triggers above the per-PID rate limit`"]
        U["`**Profiler unwinders**
        walk the thread's stack`"]
    end
    P["`**Profiles pipeline** (user space)`"]

    I -->|"tail call via stack_trigger, slot 0"| G
    G -->|"tail call into the collect trampoline"| U
    KERNEL -->|"stack and span IDs"| P

    classDef inst fill:#dbeafe,stroke:#1d4ed8,stroke-width:2px,color:#1e3a8a
    classDef ext fill:#dcfce7,stroke:#15803d,stroke-width:2px,color:#14532d
    classDef prof fill:#f3e8ff,stroke:#7e22ce,stroke-width:2px,color:#581c87
    classDef pipe fill:#f1f5f9,stroke:#475569,stroke-width:2px,color:#0f172a
    class I inst
    class G ext
    class U prof
    class P pipe
    style KERNEL fill:#fff7ed,stroke:#c2410c,stroke-width:2px,color:#7c2d12
```

- **Instrumentations** tail-call slot 0 of the `stack_trigger` program array pinned in the shared
  bpffs. They don't depend on the collector: while the slot is empty the tail call falls through and
  the probe continues as usual.
- **The extension** loads the gate into that slot. The gate drops triggers that exceed the per-process
  rate, then tail-calls the profiler.
- **The profiler** receives the call through a collect trampoline the extension registers. It unwinds
  the thread's stack and reports it as an `events` sample, linked to the span the instrumentation
  published in the profiler's span-correlation map (`traces_ctx_v1`).

## Contract for instrumentations

- Use the array pinned at `/sys/fs/bpf/odigos/stack_trigger`: `BPF_MAP_TYPE_PROG_ARRAY`, one entry,
  `u32` key and value. Create it with that shape if it doesn't exist yet: whichever side starts first
  pins it.
- The calling program must be a kprobe program, as uprobes are. The kernel only allows tail calls
  between programs of the same type.
- Publish the span as running on the thread before the tail call, or the stack won't be linked to it.
- Make the tail call last: when it succeeds, it doesn't return.
- Be at most one tail call deep when calling. The gate and the trampoline add two, and the profiler's
  unwinders need up to 30 of the kernel's 33.

## Configuration

```yaml
extensions:
  odigos_profiler_probe:
    # Stacks one process can trigger per second. Default 10.
    max_stacks_per_second_per_pid: 10

receivers:
  profiling:
    probes: [odigos_profiler_probe]

service:
  extensions: [odigos_profiler_probe]
```

The rate is tracked per process (TGID) in one node-wide map, so it holds however many processes are
instrumented on the node.

## Failure behavior

- A load failure (for example, no bpffs mounted at `/sys/fs/bpf`) is logged and disables only this
  probe. The profiler keeps running, CPU profiling included.
- On unload the gate stays in the pinned slot with an empty trampoline, so triggers fall through until
  the next collector loads its own gate.
- The extension does nothing outside Linux amd64 and arm64.
