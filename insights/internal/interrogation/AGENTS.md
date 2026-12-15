# AGENTS.md - Interrogation

Analysis runs only inside interrogations: a run someone starts is an ADK workflow (`workflow.go`) that reads call trees, asks the model, and may request probes. Nothing analyzes in the background.

The loop (`loop/`) runs only on the insights leader (see `insights/AGENTS.md`). It flushes call trees from Redis into the store, deletes the data of workloads that are no longer instrumented, and is the only writer of the InstrumentationRules that hold the probes interrogations request.

## Invariants

- **Level-based, not edge-triggered.** Every pass compares desired state with what has actually been achieved and acts on the difference. Never persist progress for work that did not succeed: a failed, skipped, or deferred step must leave its input pending for a later pass.
- **A run requests, the loop places.** `RequestProbe` validates a probe and stores it as a row of `interrogation_requested_probes`; it writes no rule. The reconciler places live rows and takes out ended ones.
- **Rules are reconciled, never merged.** `reconcileRules` (after every tick, and on any InstrumentationRule event through `RuleEvents`) and the poll of pending rows (`reconcilePendingProbes`) set each workload's rules:
  - Each interrogation has its own rule per workload, found by its `odigos.io/interrogation-id` label. It holds exactly the live probes that interrogation requested, with no de-duplication against other rules and no cap: `RequestProbe` checks those when the probe is requested. Its `odigos.io/interrogation-round` label is the round that examines its newest probes: the one after the round that proposed them, so a rule first written in round 1 says 2.
  - The instrumentor de-duplicates a probe that several rules name when it builds the InstrumentationConfig.
  - It creates a rule if it is missing (a deleted rule comes back).
  - It reverts manual edits.
  - It deletes a rule when no probes remain or the workload's InstrumentationConfig is gone.
  - It never touches a rule with `spec.disabled`. Disabling an interrogation's rule blocks only that interrogation's probes.
  - Probe `AddedAt` comes from the row's `FirstSeen`, so rebuilding a rule gives the same spec and an up-to-date rule is not written again.
- **Only the loop goroutine writes rules.** The controller's `Reconcile` only signals the loop.
- **The model pause is in memory** (`modelPause`). Quota, budget, and auth errors pause every model call an interrogation makes. Losing the pause on restart or leader change only causes one early call.
- **Migrations:** the interrogation tables are part of the insights Postgres migrations (`internal/db/postgres/migrate/migrations`), applied by the insights migrate Job. Keep `store.SchemaReady` in step with the tables the loop needs.

## Follow-ups

Track work here until it has a ticket. Remove an entry when it lands.

- **Call trees never expire (staleness).** `interrogation_call_tree_nodes` has no timestamp and only grows, so a function that is renamed or deleted in a later deploy stays in the call trees interrogations read. Proposed fix: add `last_seen` to call tree rows, refresh it on every flush, and prune old rows in the retention job. This touches the call tree flusher and the exporter's data contract, so it needs its own ticket.
- **Per-probe rejection.** Users can only opt out of a whole interrogation rule (`spec.disabled`). Add a way to reject a single requested probe so it is neither re-applied nor requested again.
