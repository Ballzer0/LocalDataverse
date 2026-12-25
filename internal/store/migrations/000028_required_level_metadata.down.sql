BEGIN;
LOCK TABLE catalog_attributes IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM catalog_attributes WHERE required_level IS NOT NULL) THEN
        RAISE EXCEPTION 'RequiredLevel metadata must be explicitly removed before downgrade';
    END IF;
END $$;
ALTER TABLE catalog_attributes
    DROP COLUMN required_level,
    DROP COLUMN required_level_can_be_changed,
    DROP COLUMN required_level_managed_property_name;
COMMIT;
