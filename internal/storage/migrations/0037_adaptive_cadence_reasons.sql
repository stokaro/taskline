ALTER TABLE source_schedules ADD COLUMN adaptive_reason TEXT
    CHECK (adaptive_reason IS NULL OR (adaptive_interval_seconds > 0 AND
        adaptive_reason IN ('requested', 'source_changed', 'linked_deadline', 'disputed_context', 'linked_pin', 'current_task', 'unchanged', 'partial')));
