ALTER TABLE tasks ADD COLUMN collection_guide INTEGER NOT NULL DEFAULT 0 CHECK (collection_guide IN (0, 1));
