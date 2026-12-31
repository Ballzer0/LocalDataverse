BEGIN;
ALTER TABLE catalog_attributes ADD COLUMN allow_ownership_navigation_read boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT ownership_navigation_read_only CHECK (
        NOT allow_ownership_navigation_read OR
        (allow_ownership_property_read AND attribute_type='Lookup' AND
         logical_name IN ('owninguser','owningteam','owningbusinessunit')));
COMMIT;
