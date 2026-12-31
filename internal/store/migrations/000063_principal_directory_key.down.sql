BEGIN;
LOCK TABLE catalog_tables IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS(SELECT 1 FROM catalog_tables WHERE allow_principal_directory_key) THEN
        RAISE EXCEPTION 'refusing to discard inherited principal directory keys';
    END IF;
END $$;
ALTER TABLE catalog_tables DROP CONSTRAINT principal_directory_key_only,
    DROP COLUMN allow_principal_directory_key;
COMMIT;
