BEGIN;
LOCK TABLE catalog_tables IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS(SELECT 1 FROM catalog_tables WHERE allow_team_directory_read) THEN
        RAISE EXCEPTION 'refusing to discard active team directory opt-in';
    END IF;
END $$;
ALTER TABLE catalog_tables DROP CONSTRAINT team_directory_identity,
    DROP COLUMN allow_team_directory_read;
COMMIT;
