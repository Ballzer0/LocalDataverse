ALTER TABLE catalog_attributes
    ADD COLUMN allow_ownership_property_read boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT ownership_property_read_only CHECK (
        NOT allow_ownership_property_read OR (
            NOT is_primary_id AND NOT allow_lookup_property_read AND NOT allow_multiselect_read
            AND NOT allow_custom_create AND NOT allow_custom_update
            AND ((logical_name='ownerid' AND attribute_type='Owner') OR
                 (logical_name IN ('owninguser','owningteam','owningbusinessunit') AND attribute_type='Lookup'))
        )
    );
