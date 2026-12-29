---
name: client-network-latency
description: How to find where the time of a slow outgoing call goes (HTTP client, database, another service) on the client side - DNS lookup, TCP connect, TLS handshake, CPU throttling. Load it when the question is about the latency of calls the service makes, or the traces show a slow client span.
metadata:
  rule-types: "trace_verbosity kernel_spans"
---
# Client network latency

Use this skill when a client span (an outgoing HTTP request, a database or a messaging call) takes much of the request time, and the question is where that time goes before and around the call itself.

## Changes to make

Make them in one turn of calls. Two rules cover it, and each uses one change of probeBudget:

1. `create_instrumentation_rule` with `rule_type: "trace_verbosity"`, `trace_verbosity_dns: true` and `trace_verbosity_tls: true`. It adds a span for each DNS lookup and each TLS handshake, whichever library makes them. When the call is not encrypted (plain `http://`, a database without TLS), send only `trace_verbosity_dns: true` and do not send `trace_verbosity_tls` at all.
2. `create_instrumentation_rule` with `rule_type: "kernel_traces"`, `kernel_network: true` and `kernel_cpu_delay: true`. It adds kernel spans under the request: TCP connects and other network operations, and each wait of 1 ms or more for a CPU (throttling or contention).

Do not add custom probes on the client library's own classes to time these phases: the rules above time them without knowing the library.

## Reading the next round

These rules are not measured in `addedProbes[].measured`; their spans appear in `transactions[].traces`, under the request, next to or under the client span.

### First: was the connection reused?

Look for the attribute `odigos.http.connection.reused` on every client span:

- **missing**: the client does not report it. Decide from the DNS, TLS, TCP connect and CPU wait spans below.
- **true**: the request reused a persistent connection, which is the efficient case. It sets up no connection, so its time is not DNS, TCP connect or TLS.
- **false**: the request set up a new connection, which costs time and resources. Its DNS, TCP connect and TLS spans are that cost.

Then count, per host the client calls, how many client spans reused a connection and how many opened a new one, and the share of each as a percentage:

- If every request to a host opens a new connection, say so: the client could save that setup on each request by using persistent connections (a connection pool or keep-alive).
- If some reuse and some do not, focus on the ones that do not, and analyze their times with the spans below.

### Client time against server time

For each distinct host, and for each operation called on it, compare the client span's duration with the duration of the server span it caused: the called service's server span, the line marked `service=<called service>` under the client span in the trace. The difference is time lost between them: connection setup, the network, and anything in between such as proxies.

Calculate it separately for requests that reused a connection and requests that did not:

- client time: the client span's duration.
- server time: the server span's duration.
- in between: client time minus server time, in ms and as a percentage of the client time.

Summarize it per host and operation, in the answer or the reasons, with the span counts it rests on. For example: `pricing GET /prices/{id}: new connection 104 ms client, 12 ms server, 92 ms (88%) in between, 6 spans; reused 15 ms client, 12 ms server, 3 ms (20%) in between, 14 spans.` The difference between the two cases is what opening a connection costs.

When a trace has no server span under the client span, say that the split cannot be made for that host. The entry span at the top of the trace is this service's own server span, the parent of the client span: it always lasts at least as long as the call, and is never the called service's server time.

### Then: where the time of a new connection goes

- Compare each new span's duration with the client span's. DNS + TCP connect + TLS handshake together are the cost of opening a connection; the rest of the client span is the time between sending the request and receiving the reply: the network, any proxy, and the called service.
- DNS, TCP connect and TLS happen only on a new connection. A pooled connection that is reused has none of them. Judge setup per trace, not by the median alone: when the slowest trace has a setup span the median does not, or a much longer one (a DNS lookup that missed the cache, a slow connect), that setup explains part of the tail; say so, with its ms and its share of the slow call.
- A rule in effect but no new spans in the traces means none of the sampled requests opened a connection, not that the instrumentation failed.
- A new connection may still have no DNS span: the JVM and many runtimes cache lookups (Java for 30 s by default), so a lookup runs only when the cache entry expires. Say so, instead of calling DNS missing.
- CPU wait spans under the request mean the time is the container's CPU limit or a busy node, not the network. Compare their total with the gap they fall in.
- A gap inside the client span with no span under it, after these rules are in effect, is time on the wire or in the server. The client cannot split it further: say what the evidence cannot show.

## What to report in the round after the rules

The reply of the round that first reads these rules' spans must give, per host:

- **summary**: the numbers, not only their direction: the share of calls that reuse a connection against those that open one, what a new connection costs, the called service's time, and the time between the two services in ms and as a percentage of the client span. Words like "tiny" or "most" do not replace them, and the percentage of the time between the services belongs in the summary itself, not only in the answer. For example: `New connections to pricing-proxy (2 of 2 traces): of ~107 ms, setup ~2 ms (DNS 1.9, connect 0.1) and pricing ~20 ms; ~85 ms (80%) is between checkout and pricing, unexplained by either side.`
- **Client time against server time, always:** the client span, the called service's server span, and the time in between in ms and as a percentage of the client span. Put the ms and the percentage in the summary, not only in the reasons. When the time in between is a large share of the call (a third or more), say in the summary that most of the call's time is spent neither in the client nor in the called service, and that the evidence does not show where: the network or a proxy between them. For example: `Of pricing calls' ~102 ms, pricing spends ~16 ms; ~86 ms (84%) is between checkout and pricing, unexplained by either side.`
- **DNS on a new connection:** when a call opened a new connection but has no DNS span, say in a reason that the lookup was served from the runtime's cache, so DNS cost nothing on that call.
- **CPU waits:** add up the CPU wait spans (throttling or contention) of each trace. When they are a real share of the request (5% or more), report their total, their cause, and where they fall: before the call, during it, or after it returns. CPU waits after the call explain time the request spends past the call, not the call itself. For example: `In the slowest request (219 ms), ~24 ms of CPU contention after the call returns explains most of its time past the 174 ms call.`
- **reasons**: the breakdown of where the time goes, one reason per case:
  - calls that open a connection: DNS, TCP connect, TLS handshake, CPU waits, and the rest of the client span (the time between sending the request and receiving the reply), each in ms.
  - calls that reuse one: the client span against the server span, and the time in between.
  - Name the number of client spans each case rests on. Count only the client spans you see in `transactions[].traces`: a reuse share rests on them, not on `timings.requests`. Write the count, such as "2 of 2 traces", in the summary too, never "always" or "every call": a few traces do not show every call.
- Never call the time after setup "the request". Say what it is made of: the network, any proxy, and the called service. Without the called service's server span under the client span, say it cannot be split further.
- Always describe the reuse state in the summary, even when no DNS, TCP connect or TLS span appears:
  - **All calls reuse** (`true` on every client span): say that the client keeps persistent connections, which saves the connection setup (DNS lookup, TCP connect, TLS handshake) on every call and is the recommended practice. Say also that no sampled call opened a new connection, so this interrogation could not examine what setting one up costs. The client time is then the time between sending the request and receiving the reply (network, any proxy, the called service), not setup. For example: `Calls to pricing-proxy reuse a persistent connection (2 of 2 traces), saving setup on every call; no sampled call opened one, so setup cost could not be examined.`
  - **None reuse** (`false` on every client span): say every sampled call opens a new connection, and what the setup measured (DNS + TCP connect + TLS). Judge the setup in each trace: when it is a real share of the client span (5% or more) in any trace, the slowest included, recommend persistent connections (a pool or keep-alive) to save it on each call. When it is smaller in every trace, say the setup is negligible and the time is elsewhere. If no DNS, TCP connect or TLS span appears, say the setup happens but is not instrumented. For example: `New connections to pricing-proxy (2 of 2 traces) cost ~0.1 ms to set up (TCP connect); the other ~105 ms is between sending the request and getting the reply (network, pricing-proxy, pricing), which this evidence cannot split.` Or, when the slowest trace pays for a DNS lookup: `New connections to pricing-proxy (2 of 2 traces): the slowest call spent 24 ms (15%) on a DNS lookup the median skipped (cached), part of its tail; persistent connections would save setup on every call.`
  - **Mixed**: give the share, and compare the client time of the two groups: the difference is what opening a connection costs.
  - **Missing** on the client spans: say reuse is not reported, so the absence of setup spans cannot be told apart from reused connections.
