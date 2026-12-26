BEGIN;
LOCK TABLE catalog_attributes IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM catalog_attributes WHERE datetime_behavior IS NOT NULL OR datetime_format IS NOT NULL
        OR datetime_min_supported_value IS NOT NULL OR datetime_max_supported_value IS NOT NULL
        OR datetime_can_change_value IS NOT NULL) THEN
        RAISE EXCEPTION 'refusing to discard populated DateTime metadata';
    END IF;
END $$;
ALTER TABLE catalog_attributes
    DROP COLUMN datetime_behavior,
    DROP COLUMN datetime_format,
    DROP COLUMN datetime_min_supported_value,
    DROP COLUMN datetime_max_supported_value,
    DROP COLUMN datetime_can_change_value,
    DROP COLUMN datetime_can_change_can_be_changed,
    DROP COLUMN datetime_can_change_managed_property_name;
COMMIT;
