-- Before 007, the worker stored the runtime position verbatim. Tool denials
-- share an event name with API decisions but carry the tool identity instead.
UPDATE run_events
SET runtime_sequence = sequence
WHERE event_type = 'approval.rejected'
  AND runtime_sequence IS NULL
  AND jsonb_typeof(payload) = 'object'
  AND payload ?& ARRAY['call_id', 'name']
  AND NOT (payload ?| ARRAY['approval_id', 'resolved_by', 'status']);
