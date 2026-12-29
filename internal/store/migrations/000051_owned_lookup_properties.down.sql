BEGIN;
LOCK TABLE catalog_attributes IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM catalog_attributes WHERE allow_owned_lookup_property_read) THEN
        RAISE EXCEPTION 'refusing to discard active owned lookup-property opt-ins';
    END IF;
END $$;
ALTER TABLE catalog_attributes
    DROP CONSTRAINT owned_lookup_property_requires_lookup_property,
    DROP COLUMN allow_owned_lookup_property_read;
COMMIT;
