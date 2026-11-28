-- A kept job says the partition it was submitted to ('' when to a
-- cluster), for the lists to filter by. Jobs kept before have none.
ALTER TABLE {db}.jobs ADD COLUMN IF NOT EXISTS partition LowCardinality(String) DEFAULT '' AFTER cluster;
