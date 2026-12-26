ALTER TABLE source_schedules ADD COLUMN adaptive_min_seconds INTEGER NOT NULL DEFAULT 0
    CHECK (adaptive_min_seconds = 0 OR adaptive_min_seconds BETWEEN 60 AND 604800);
ALTER TABLE source_schedules ADD COLUMN adaptive_max_seconds INTEGER NOT NULL DEFAULT 0
    CHECK ((adaptive_min_seconds = 0 AND adaptive_max_seconds = 0) OR
           (kind = 'interval' AND adaptive_min_seconds > 0 AND adaptive_min_seconds < adaptive_max_seconds
            AND adaptive_min_seconds <= every_seconds AND every_seconds <= adaptive_max_seconds
            AND adaptive_max_seconds <= 604800 AND jitter_seconds <= adaptive_min_seconds / 2));
ALTER TABLE source_schedules ADD COLUMN adaptive_interval_seconds INTEGER NOT NULL DEFAULT 0
    CHECK (adaptive_interval_seconds BETWEEN adaptive_min_seconds AND adaptive_max_seconds);
ALTER TABLE source_schedules ADD COLUMN adaptive_changed INTEGER NOT NULL DEFAULT 0
    CHECK (adaptive_changed = 0 OR (adaptive_changed = 1 AND adaptive_interval_seconds > 0 AND pending_slot IS NOT NULL));
