-- A query may be listed: offered to be found and asked by a member who may open its drop, under a
-- one-line description, with a note on how to read its answer. The three belong to the version, as
-- the query does, and are no part of its hash.
--
-- A query may also be a read of one of its drop's own collections, in place of a statement or a
-- tool call. docs is the read as the publish check wrote it, kept as text so it reads back as it
-- went in. A row is exactly one of the three.
--
-- listing_tsv is what a question is matched against: the description and the words of the name. A
-- question finds a listed query by any of its words, so the words are kept as stems: signups finds
-- signup, and channels finds channel. The words of a name are parted at an underscore and at a
-- hyphen.
--
-- A hyphenated word is searched by its parts as well as by the one word it makes: quality finds
-- high-quality, and signups finds sign-ups. The description is kept as written, which parts a
-- hyphenated word. Beside it are its hyphenated words alone, each with its hyphens closed: the
-- inner replace drops every word that has no hyphen, so no other word is counted twice.
ALTER TABLE drop_queries
  ADD COLUMN listed      BOOLEAN NOT NULL DEFAULT false,
  ADD COLUMN description TEXT NOT NULL DEFAULT '',
  ADD COLUMN note        TEXT NOT NULL DEFAULT '',
  ADD COLUMN docs        JSON,
  ADD COLUMN listing_tsv tsvector GENERATED ALWAYS AS (
    setweight(to_tsvector('english', description), 'A') ||
    setweight(to_tsvector('english', regexp_replace(regexp_replace(description, '(^|\s)[^\s-]+(?=\s|$)', ' ', 'g'), '(\w)-(\w)', '\1\2', 'g')), 'A') ||
    setweight(to_tsvector('english', translate(name, '_-', '  ')), 'A')) STORED,
  DROP CONSTRAINT drop_queries_check,
  ADD CONSTRAINT drop_queries_one_kind CHECK (num_nonnulls(sql, tool, docs) = 1);
CREATE INDEX drop_queries_listed ON drop_queries USING GIN (listing_tsv) WHERE listed;

-- The built-in source for reads of a drop's own collections keeps no answer: its cache times are
-- zero, and only its.
ALTER TABLE connector_sources
  DROP CONSTRAINT connector_sources_cache_default_ms_check,
  DROP CONSTRAINT connector_sources_cache_min_ms_check,
  ADD CONSTRAINT connector_sources_cache_default_ms_check CHECK (cache_default_ms > 0 OR (kind = 'documents' AND cache_default_ms = 0)),
  ADD CONSTRAINT connector_sources_cache_min_ms_check CHECK (cache_min_ms > 0 OR (kind = 'documents' AND cache_min_ms = 0));

-- An admin's no to one listing, by the drop and the query's name, so it outlives a new version and
-- a new description. The query itself still runs for the page.
CREATE TABLE listing_denials (
  drop_id   TEXT NOT NULL REFERENCES drops(id) ON DELETE CASCADE,
  name      TEXT NOT NULL,
  denied_by TEXT REFERENCES users(id),
  denied_at TIMESTAMPTZ NOT NULL,
  reason    TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (drop_id, name)
);

-- An ask is a member's agent asking a listed query; a stopped one found no connection to run on.
-- Counted beside the runs, which an ask answered from the cache does not add to.
ALTER TABLE query_stats
  ADD COLUMN asks         BIGINT NOT NULL DEFAULT 0,
  ADD COLUMN asks_stopped BIGINT NOT NULL DEFAULT 0;
