-- A query may be listed: offered to be found and asked by a member who may open its drop, under a
-- one-line description, with a note on how to read its answer. The three belong to the version, as
-- the query does, and are no part of its hash. listing_tsv is what a question is matched against:
-- the description and the words of the name.
ALTER TABLE drop_queries
  ADD COLUMN listed      BOOLEAN NOT NULL DEFAULT false,
  ADD COLUMN description TEXT NOT NULL DEFAULT '',
  ADD COLUMN note        TEXT NOT NULL DEFAULT '',
  ADD COLUMN listing_tsv tsvector GENERATED ALWAYS AS (
    setweight(to_tsvector('simple', description), 'A') ||
    setweight(to_tsvector('simple', replace(name, '_', ' ')), 'A')) STORED;
CREATE INDEX drop_queries_listed ON drop_queries USING GIN (listing_tsv) WHERE listed;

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
