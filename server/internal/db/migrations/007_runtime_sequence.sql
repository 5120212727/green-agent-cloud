-- Existing runtime submissions were stored at their original sequence.
ALTER TABLE run_events ADD COLUMN runtime_sequence bigint CHECK (runtime_sequence > 0);
UPDATE run_events SET runtime_sequence = sequence
WHERE event_type NOT IN ('approval.approved','approval.rejected','control.failed','control.timeout','control.cancelled');
CREATE UNIQUE INDEX run_events_runtime_order ON run_events(run_id, runtime_sequence)
    WHERE runtime_sequence IS NOT NULL;
