BEGIN;
LOCK TABLE catalog_attributes IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM catalog_attributes WHERE virtual_attribute_type_name IS NOT NULL) THEN
        RAISE EXCEPTION 'refusing to discard populated virtual attribute type names';
    END IF;
END $$;
ALTER TABLE catalog_attributes DROP COLUMN virtual_attribute_type_name;
COMMIT;
