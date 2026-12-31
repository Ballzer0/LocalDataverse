BEGIN;
LOCK TABLE catalog_attributes IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS(SELECT 1 FROM catalog_attributes WHERE logical_name='ownerid' AND allow_ownership_navigation_read) THEN
        RAISE EXCEPTION 'refusing to discard active polymorphic owner navigation';
    END IF;
END $$;
ALTER TABLE catalog_attributes DROP CONSTRAINT ownership_navigation_read_only,
    ADD CONSTRAINT ownership_navigation_read_only CHECK (
        NOT allow_ownership_navigation_read OR
        (allow_ownership_property_read AND attribute_type='Lookup' AND
         logical_name IN ('owninguser','owningteam','owningbusinessunit')));
COMMIT;
