-- The changes an interrogation makes are InstrumentationRules labeled with its
-- id; the cluster holds them. Probes kept with the previous release are not
-- carried over.
DROP TABLE IF EXISTS interrogation_requested_probes;
