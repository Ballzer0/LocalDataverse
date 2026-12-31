BEGIN;
ALTER TABLE catalog_attributes DROP CONSTRAINT ownership_navigation_read_only,
    ADD CONSTRAINT ownership_navigation_read_only CHECK (
        NOT allow_ownership_navigation_read OR
        (allow_ownership_property_read AND
         ((logical_name='ownerid' AND attribute_type='Owner') OR
          (logical_name IN ('owninguser','owningteam','owningbusinessunit') AND attribute_type='Lookup'))));
COMMIT;
