ALTER TABLE tasks ADD COLUMN cancel_requested boolean NOT NULL DEFAULT false;
UPDATE tasks t SET cancel_requested=true
WHERE t.status IN ('pending','running') AND EXISTS (
  SELECT 1 FROM runs r LEFT JOIN run_cancellations c ON c.run_id=r.id
  WHERE r.task_id=t.id AND r.status IN ('pending','running')
    AND (r.cancel_requested OR c.run_id IS NOT NULL)
);
