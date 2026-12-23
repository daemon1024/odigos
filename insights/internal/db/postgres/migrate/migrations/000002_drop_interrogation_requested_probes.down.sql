-- The table as 000001 created it.
-- Probes an on-demand interrogation asked for: one row per probe and run.
-- The run and the API write the desired state (state, expires_at,
-- end_reason, kept_by, kept_at); only the interrogation reconciler on the leader
-- writes the observed columns (in_rule, being_placed, being_placed_at,
-- place_gen, applied_at, removed_at, block_reason).
CREATE TABLE IF NOT EXISTS interrogation_requested_probes (
    change_id            text PRIMARY KEY,
    interrogation_id     text NOT NULL,
    round                integer NOT NULL DEFAULT 0,
    first_seen           timestamptz NOT NULL DEFAULT 'epoch',
    namespace            text NOT NULL,
    workload_kind        text NOT NULL,
    workload_name        text NOT NULL,
    container_name       text NOT NULL DEFAULT '',
    transaction_id       bigint NOT NULL,
    language             text NOT NULL,
    target               text NOT NULL,
    category             text NOT NULL DEFAULT '',
    function             text NOT NULL DEFAULT '',
    why                  text NOT NULL DEFAULT '',
    class_name           text NOT NULL DEFAULT '',
    method_name          text NOT NULL DEFAULT '',
    package_name         text NOT NULL DEFAULT '',
    function_name        text NOT NULL DEFAULT '',
    receiver_name        text NOT NULL DEFAULT '',
    receiver_method_name text NOT NULL DEFAULT '',
    signature            text NOT NULL DEFAULT '',
    -- 'approved' (live until expires_at), 'kept' (no expiry, also after its
    -- run is gone, until someone removes it) or 'reverted'.
    state                text NOT NULL DEFAULT 'approved',
    expires_at           timestamptz NOT NULL DEFAULT 'epoch',
    kept_by              text NOT NULL DEFAULT '',
    kept_at              timestamptz NOT NULL DEFAULT 'epoch',
    end_reason           text NOT NULL DEFAULT '',
    in_rule              boolean NOT NULL DEFAULT false,
    -- Set before a rule write that adds the probe and cleared when its outcome
    -- is recorded, so a lost outcome still leaves the row to the reconciler.
    being_placed         boolean NOT NULL DEFAULT false,
    -- When being_placed was set. Until it is a few minutes old only a write
    -- that placed the probe clears it: another leader's write may still land.
    being_placed_at      timestamptz NOT NULL DEFAULT 'epoch',
    -- Bumped with every being_placed flag. An outcome is recorded only on rows
    -- whose place_gen is what the reconciler read or flagged, so a leader
    -- that lost the lease cannot overwrite a newer write's outcome.
    place_gen            bigint NOT NULL DEFAULT 0,
    applied_at           timestamptz NOT NULL DEFAULT 'epoch',
    removed_at           timestamptz NOT NULL DEFAULT 'epoch',
    block_reason         text NOT NULL DEFAULT '',
    updated_at           timestamptz NOT NULL DEFAULT 'epoch'
);
CREATE INDEX IF NOT EXISTS interrogation_requested_probes_interrogation_idx
    ON interrogation_requested_probes (interrogation_id);
-- Rows the reconciler may still have to look at.
CREATE INDEX IF NOT EXISTS interrogation_requested_probes_workload_idx
    ON interrogation_requested_probes (namespace, workload_kind, workload_name)
    WHERE in_rule OR being_placed OR state IN ('approved', 'kept');
