# Blocks: design

This file explains what a block is, why interrogation has them, how a run reaches one, and where the design is meant to go. The rules for changing the code are in [AGENTS.md](./AGENTS.md).

## The problem

An interrogation answers a question about a workload, such as where a slow request spends its time. It is tempting to hand every new question to a model. Most of the work behind an answer is reading data and applying logic we already know, and a model there only adds cost and variance.

So we do not treat a feature as one thing. We break it into blocks and decide, block by block, whether code is enough.

## Blocks and orders

A **block** is one unit of work with a defined input and output: reading a transaction's timings, picking which function to probe, answering one round of a run. A feature is several blocks wired together, and each block has an **order**, defined by what the block chooses.

| Order | Name | The block chooses | Example |
|---|---|---|---|
| 0 | Operation | Nothing: it reads a fact or does what it is told | Create an InstrumentationRule |
| 1 | Rule | One of a listed set of outcomes, by logic we wrote | Which function holds most of the request's time |
| 2 | Learned function | One of a listed set of outcomes, by a mapping learned from data | Is this payload an attack |
| 3 | Language judgment | An outcome we could not list, inside a fixed step | Which functions does this CVE advisory affect |
| 4 | Agent | The steps themselves: what to do next and when to stop | Why did this service start failing last night |

Two terms the table relies on:

- **Listed outcomes:** every possible result is known before the block runs. The set can be a fixed list, a number in a range, or a pick from the items in the input, such as one of this transaction's functions.
- **Fixed step:** the block's place in the flow is decided in code. It is called once, with an input we assembled, and returns a reply in a shape we defined.

Four rules go with the orders:

1. **Use the lowest order that works.**
2. **A block calls only its own order or lower.**
3. **Lower orders check higher ones** before anything is changed.
4. **A block that cannot answer says so,** and the next order up takes over.

The order of a block measures how much we leave it to decide, and every step up trades predictability for reach. A feature should be mostly operations and rules, with a model only at the block where the answer cannot be listed, and code around it to check what it returns. An agent is the last resort.

## Where interrogation stands

A run is a fixed graph of nodes: `prepare`, `gate`, `gather`, `analyze`, `record`, `apply`, `confirm`, `observe`, `conclude` and the waits between them. One node, `analyze`, calls the model. The rest is code. So an interrogation is order 3 inside a fixed graph, not an agent: the model never chooses the control flow.

The `Block` interface in this codebase is, for now, a narrow case of the idea above: code that stands in for the `analyze` call. It takes the `Request` the model would get and returns the `Reply` the model would return, so the nodes after it treat both alike.

```go
type Block interface {
    Revision() string
    Analyze(req Request) (reply *Reply, answered bool, err error)
}
```

A **case** is one question that a block answers. A **goal** is a category of cases. The `cases` list in `cases.go` is the registry, handed to the workflow as `Deps.Cases`.

## How a run reaches a block

There are three paths.

| How the run starts | What happens | Model calls |
|---|---|---|
| With a case picked directly | `prepare` sets the case; the block answers every round | 0 |
| With a typed question | `gate` makes one routing call, once per run, asking which of the goal's cases the question is; if it is one, the block answers every round | 1 |
| With a typed question that is no case | The model answers each round, as before | 1 + one per round |

The routing call also says which transaction the question names, if any. It is logged as `question.routed`. The model is told to pick a case only when the question asks for what the case answers and nothing more; a question with a condition, a comparison or a second topic goes to the model.

When a block returns `answered=false`, rule 4 applies: the run is handed back to the model for the rest of the run. With no model configured, the run ends and reports the block's reason. With no model configured and no case, the run is refused.

## The blocks today

Both are order 1 and share one shape: pick a transaction, find the place the measure points at, probe the nearest unprobed functions under it, and repeat each round until nothing under it is left to probe.

- **`latency_breakdown`** (`latency.go`): where the slowest transaction spends its time. Each round it splits the average request time into holders (outside every probe, inside a probed function, in spans that are not probes) and probes under the largest.
- **`error_breakdown`** (`errors.go`): where the failing requests fail. Each round it takes the deepest probed function that fails and probes under it.

`helpers.go` holds what they share: choosing the transaction, the call graph, the walk to unprobed functions, the framework filter and building a probe. The second block needed almost nothing new, which is the evidence that the shape is right for questions of this kind.

Each round is computed from that round's evidence alone. Nothing is carried between rounds. That is what makes a block replayable: a recorded request gives the same reply every time.

## Why this shape

- **Same request and reply as the model.** The rest of the graph does not know which one answered. A question can move from the model to a block, or back, without touching the nodes after it.
- **Routing by the model, answering by code.** Matching a user's free text to a case is a language judgment (order 3). Answering the case is a rule (order 1). Each part sits at its lowest order.
- **A registry entry is the whole wiring.** Adding a block does not change the workflow.
- **Revisions on runs.** A run records which block and version answered, so results can be compared across versions.

## Built to change

This design is a starting point. The blocks, the cases, the interface and the graph itself are all expected to change as we learn which questions people ask and what the data can answer.

**Every part of the workflow is a block with an order, and any of them can move.**

| Part today | Order today | How it could move |
|---|---|---|
| `analyze` | 3: the model answers a round | Down to 1 for each question a block takes over, which is what cases do |
| Routing at `gate` | 3: the model matches a question to a case | Down to 2, a learned classifier, once there are enough routed questions to train on |
| The framework filter in `helpers.go` | 1: a hard-coded list | Up to 2, a learned classifier, because the list cannot cover every library |
| The graph | Fixed in code | New nodes, such as an approval step; or up to 4 for questions whose steps cannot be written down |

A move down is always welcome when the lower order answers as well. A move up needs evidence that the lower order cannot answer. Either way the move is made on recorded data, not on a hunch.

**The `Block` interface is not final.** It stands in for one node because that is where the first two blocks fit. A block that needs a cancellable call, more evidence than the request carries, or a place at a different node should change the interface or add one beside it.

**The graph is not final either.** The nodes and routes are code we wrote for probes. A question that needs a different sequence should get one.

### What stays fixed

These hold through any change, because the rest depends on them:

- **The four rules.** They are how a change is judged.
- **Code owns the control flow** wherever the steps can be written down.
- **A higher order's output is checked in code** before anything in the cluster is changed.
- **Stored identifiers keep their meaning:** case ids, event types and revisions on past runs.
- **A run records what answered it,** so two versions can be compared.

## Where it goes next

None of this is built. These are directions the design is meant to allow, not a plan.

- **More order 1 cases on today's evidence.** Slowest endpoints, a function called too many times per request, database or outbound calls with no spans.
- **Cases that need new evidence.** Tail latency needs percentiles; a regression needs timings from before a deploy. The evidence is added to the request first.
- **Replay as the gate between orders.** Rule 1 says a higher order must earn its place. Putting recorded requests to both a block and the model, and comparing the replies, is how that is measured.
- **Blocks as tools.** The model could call order 0 and 1 blocks during `analyze`, read-only, so a question no case covers still uses them. This keeps rule 2: the higher order calls the lower.
- **Order 2 blocks.** A learned function-role classifier would replace the hard-coded framework list. It would sit behind the same kind of interface, with a rule checking its output.
- **Other kinds of change.** Blocks recommend probes only. Sampling and other changes need the apply, confirm, observe and revert steps behind an interface per kind, and an approval step before a change that drops data.
- **Hand-off across services.** Time or errors in spans that are not probes point at a downstream service or another kind of instrumentation. That holder could start a run there.

## Where the ideas come from

The ideas are established practice. What this design adds is one vocabulary for them: orders defined by what a block chooses.

- **Use code before a model:** Google, [Rules of Machine Learning](https://developers.google.com/machine-learning/guides/rules-of-ml), rule 1.
- **Fixed steps before agents:** Anthropic, [Building effective agents](https://www.anthropic.com/engineering/building-effective-agents).
- **Features built from blocks of mixed kinds:** Berkeley AI Research, [The Shift from Models to Compound AI Systems](https://bair.berkeley.edu/blog/2024/02/18/compound-ai-systems/).
- **Hand up to the next order when a block cannot answer:** the cascade in [FrugalGPT](https://arxiv.org/abs/2305.05176).
- **Code owns the control flow:** [12-Factor Agents](https://github.com/humanlayer/12-factor-agents), factor 8.
