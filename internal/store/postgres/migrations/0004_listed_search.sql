-- A question finds a listed query by any of its words, so the words are kept as stems: signups
-- finds signup, and channels finds channel. The words of a name are parted at an underscore and
-- at a hyphen.
--
-- A hyphenated word is searched by its parts as well as by the one word it makes: quality finds
-- high-quality, and signups finds sign-ups. The description is kept as written, which parts a
-- hyphenated word. Beside it are its hyphenated words alone, each with its hyphens closed: the
-- inner replace drops every word that has no hyphen, so no other word is counted twice.
DROP INDEX drop_queries_listed;
ALTER TABLE drop_queries DROP COLUMN listing_tsv;
ALTER TABLE drop_queries
  ADD COLUMN listing_tsv tsvector GENERATED ALWAYS AS (
    setweight(to_tsvector('english', description), 'A') ||
    setweight(to_tsvector('english', regexp_replace(regexp_replace(description, '(^|\s)[^\s-]+(?=\s|$)', ' ', 'g'), '(\w)-(\w)', '\1\2', 'g')), 'A') ||
    setweight(to_tsvector('english', translate(name, '_-', '  ')), 'A')) STORED;
CREATE INDEX drop_queries_listed ON drop_queries USING GIN (listing_tsv) WHERE listed;
