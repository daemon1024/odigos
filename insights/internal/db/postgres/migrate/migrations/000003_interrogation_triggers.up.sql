-- One run per alert firing: a second delivery of the same firing finds the
-- run the first one started. The key lives in the run's request, so it is
-- forgotten with the run.
CREATE UNIQUE INDEX IF NOT EXISTS interrogation_alert_key_idx
    ON adk.sessions ((state->'request'->'trigger'->'alert'->>'key'))
    WHERE app_name = 'interrogation' AND state->'request'->'trigger'->'alert'->>'key' IS NOT NULL;

-- Which alerts start interrogations. One row, id 1; with none, no alert
-- does. alert_names is an RE2 pattern the whole alertname must match.
-- changes is JSON with the change kinds a run started by an alert may make.
CREATE TABLE IF NOT EXISTS interrogation_trigger_settings (
    id          smallint PRIMARY KEY,
    enabled     boolean NOT NULL DEFAULT false,
    namespaces  text[] NOT NULL DEFAULT '{}',
    alert_names text NOT NULL DEFAULT '',
    changes     jsonb NOT NULL DEFAULT '{}',
    updated_at  timestamptz NOT NULL DEFAULT now()
);
