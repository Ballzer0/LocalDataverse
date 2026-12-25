BEGIN;
LOCK TABLE catalog_attributes, catalog_boolean_options IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM catalog_attributes WHERE boolean_default_value IS NOT NULL)
       OR EXISTS (SELECT 1 FROM catalog_boolean_options) THEN
        RAISE EXCEPTION 'Boolean metadata must be explicitly removed before downgrade';
    END IF;
END $$;
DROP TABLE catalog_boolean_options;
ALTER TABLE catalog_attributes DROP COLUMN boolean_default_value;
COMMIT;
