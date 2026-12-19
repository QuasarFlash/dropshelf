-- A query may be a read of one of its drop's own collections, in place of a statement or a tool
-- call. docs is the read as the publish check wrote it, kept as text so it reads back as it went
-- in. A row is exactly one of the three.
ALTER TABLE drop_queries
  ADD COLUMN docs JSON,
  DROP CONSTRAINT drop_queries_check,
  ADD CONSTRAINT drop_queries_one_kind CHECK (num_nonnulls(sql, tool, docs) = 1);

-- The built-in source for those reads keeps no answer: its cache times are zero, and only its.
ALTER TABLE connector_sources
  DROP CONSTRAINT connector_sources_cache_default_ms_check,
  DROP CONSTRAINT connector_sources_cache_min_ms_check,
  ADD CONSTRAINT connector_sources_cache_default_ms_check CHECK (cache_default_ms > 0 OR (kind = 'documents' AND cache_default_ms = 0)),
  ADD CONSTRAINT connector_sources_cache_min_ms_check CHECK (cache_min_ms > 0 OR (kind = 'documents' AND cache_min_ms = 0));
