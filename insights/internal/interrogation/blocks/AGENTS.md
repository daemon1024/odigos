# AGENTS.md - Interrogation blocks

A block answers one round of an interrogation run in code, in place of the model call. This package holds the blocks and the registry of the questions they answer. Read [DESIGN.md](./DESIGN.md) first for the concepts and the reasons; this file is the rules to follow when changing the code.

The `Block` and `Case` types live in the parent `interrogation` package. This package imports it, never the other way around.

## Before adding a block

1. Write the question in the user's words.
2. Decide its order (see DESIGN.md) and take the lowest that works. Every block here today is order 1: the answer is a sort, a threshold or a graph walk over what the round already measured. A higher-order block is welcome when a lower one cannot answer; see "Higher-order blocks" below.
3. Check that `interrogation.Request` carries the evidence the block needs. If it does not, add the evidence to the request first, as its own change.

## Adding a block

1. Add one file with the case id constant, the revision constant, the block type, `Revision()` and `Analyze`. Follow `latency.go` and `errors.go`.
2. Add one entry to `cases` in `cases.go`. Nothing else wires a block in.
3. Reuse `helpers.go` for picking the transaction, the call graph, the walk to unprobed functions and building a probe. Add to it only what a second block needs.
4. Add table tests over hand-built requests. Cover the request the block cannot answer and the final round.

## Invariants

- **An order 1 block is a pure function of its `Request`.** No I/O, no clock, no randomness. Ties are broken the same way every time, so the same request gives the same reply.
- **No block keeps state between rounds,** whatever its order. Every round is computed again from that round's evidence.
- **A block calls nothing of a higher order than itself.** An order 1 block never calls a model.
- **A block that cannot answer returns `answered=false`** with a reply whose `Summary` says why. It does not guess. The workflow then hands the run to the model, or ends it with that summary when no model is configured.
- **A case `ID` is stored on runs and in their events.** Never rename or reuse one.
- **A case's `Question` is the routing prompt's input.** The model matches a user's question against it, so changing the wording changes which runs reach the block. Say exactly what the block answers and nothing more.
- **Bump the revision constant when a change would give a different reply for the same request.** It is stored on the run and its probe rows, as the model's revision is.
- **A block stays inside the limits the model is held to:** `req.ProbeBudget`, `apschema.MaxPerCategory`, and no new probes when `req.Final` is set.
- **A block never asks for a probe that exists.** Use `probedTargets`.
- **`reply.Done` is true when the block proposes no probe.** Its `Answer` is set then and not before.
- **A done block says why when it is not done.** With functions still left to probe, it sets `reply.EndReason` to `req.FinalReason`, the limit that made the round final; use `endReason`. The run ends with that reason instead of `done`. A new reason must also be added to `terminalStatus` in the parent package, or the run ends `failed`.

## Higher-order blocks

None exists yet. The first one will need changes outside its own file, so make them on purpose:

- **Show that the order below cannot answer.** Compare the two on recorded requests before adding the higher one.
- **Check its output in code before anything is changed.** A learned or model-backed block picks from what the request offers; code confirms the pick exists and is allowed.
- **Extend the `Block` interface when it needs more,** such as a context for a call that can be cancelled. Do not work around the interface.
- **Keep the hand-back.** A higher-order block that cannot answer still returns `answered=false`.

## Changing the workflow

The graph in the parent package is expected to change too. A node can move to a lower order, a node can be added, and the contracts in this file can be revised. What a change must keep is in DESIGN.md under "What stays fixed". When a change makes a rule here wrong, change the rule in the same PR.

## In the workflow

These live in the parent package and are easy to break from here.

- Whether a block is answering a run is `st.Case != ""`. Do not add a second flag for it.
- A run answered by a block has no `model.called` events. The routing call is `question.routed` and counts as one model call. A run started with a case makes no model call at all.
- A model pause and the model-call limit do not hold a run a block is answering.

## Follow-ups

Track work here until it has a ticket. Remove an entry when it lands.

- **Replay check.** Put recorded requests to a block and to the model and compare the replies. It is how a block is shown to be as good as the model before it takes over a question, and how a revision bump is checked.
- **Certainty.** Both blocks report the top finding's share as `Certainty`, which says nothing the share does not. It needs its own definition.
- **Framework list.** `frameworkPrefixes` in `helpers.go` is hard-coded and Java only. A learned function-role classifier would replace it.
- **Java only.** `candidate.probe` builds a class and method target, because call trees are recorded for Java only.
- **A failed routing call** is not counted as a model call or fed to the pause tracker.
