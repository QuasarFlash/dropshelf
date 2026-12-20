-- Archived drops retain the same row and stay in drops_slug_live. The generation
-- changes when a drop goes offline so a previous browser link stays invalid.
ALTER TABLE drops
  ADD COLUMN archived_at TIMESTAMPTZ,
  ADD COLUMN archive_expires_at TIMESTAMPTZ,
  ADD COLUMN archived_bytes BIGINT NOT NULL DEFAULT 0 CHECK (archived_bytes >= 0),
  ADD COLUMN archive_generation BIGINT NOT NULL DEFAULT 0,
  ADD CONSTRAINT drops_archive_state CHECK (
    (archived_at IS NULL AND archive_expires_at IS NULL AND archived_bytes = 0)
    OR (archived_at IS NOT NULL AND expires_at IS NULL)
  );

CREATE INDEX drops_archive_expires ON drops(archive_expires_at)
  WHERE archive_expires_at IS NOT NULL AND deleted_at IS NULL;

ALTER TABLE browser_links ADD COLUMN archive_generation BIGINT NOT NULL DEFAULT 0;

ALTER TABLE upload_tickets ADD COLUMN archive_generation BIGINT NOT NULL DEFAULT 0;
