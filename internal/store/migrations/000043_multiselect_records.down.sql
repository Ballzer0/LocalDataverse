BEGIN;
LOCK TABLE catalog_attributes IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM catalog_attributes WHERE allow_multiselect_read) THEN
        RAISE EXCEPTION 'refusing to discard enabled multi-select record reads';
    END IF;
END $$;
ALTER TABLE catalog_attributes DROP COLUMN allow_multiselect_read;
COMMIT;
