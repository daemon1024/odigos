#include "vmlinux.h"
#include "bpf_helpers.h"

// Last capture time per process, one map for all instrumented processes on the node.
struct {
    __uint(type, BPF_MAP_TYPE_LRU_HASH);
    __uint(max_entries, 4096);
    __type(key, __u32);   // tgid
    __type(value, __u64); // bpf_ktime_get_ns of the last capture
} last_capture SEC(".maps");

// Slot 0 holds the profiler trampoline, inserted at load time.
struct {
    __uint(type, BPF_MAP_TYPE_PROG_ARRAY);
    __uint(max_entries, 1);
    __type(key, __u32);
    __type(value, __u32);
} trampoline SEC(".maps");

// Minimum time between two captures of the same process.
volatile const __u64 min_interval_per_pid_ns = 0;

// Reached by a tail call from instrumentation probes. It must stay a single hop: the
// profiler's unwinders need 30 of the kernel's 33 tail calls per invocation.
SEC("kprobe/odigos_stack_gate")
int odigos_stack_gate(struct pt_regs *ctx)
{
    __u32 tgid = bpf_get_current_pid_tgid() >> 32;
    __u64 now = bpf_ktime_get_ns();

    __u64 *last = bpf_map_lookup_elem(&last_capture, &tgid);
    if (last != NULL && now - *last < min_interval_per_pid_ns) {
        return 0;
    }
    bpf_map_update_elem(&last_capture, &tgid, &now, BPF_ANY);

    bpf_tail_call(ctx, &trampoline, 0);
    return 0;
}

// Instrumentations tail-call slot 0 of this pinned array to capture a stack. Loading the
// collection puts the gate in slot 0, replacing a gate a previous collector left there.
struct {
    __uint(type, BPF_MAP_TYPE_PROG_ARRAY);
    __uint(max_entries, 1);
    __type(key, __u32);
    __type(value, __u32);
    __uint(pinning, LIBBPF_PIN_BY_NAME);
    __array(values, int(struct pt_regs *));
} stack_trigger SEC(".maps") = {
    .values = {[0] = &odigos_stack_gate},
};

char __license[] SEC("license") = "Dual MIT/GPL";
