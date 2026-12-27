BEGIN;
LOCK TABLE catalog_attributes IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM catalog_attributes WHERE allow_lookup_property_read) THEN
        RAISE EXCEPTION 'refusing to discard active lookup property read opt-ins';
    END IF;
END $$;
ALTER TABLE catalog_attributes DROP COLUMN allow_lookup_property_read;
COMMIT;
