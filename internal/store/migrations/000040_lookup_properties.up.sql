BEGIN;
ALTER TABLE catalog_attributes
    ADD COLUMN allow_lookup_property_read boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT lookup_property_requires_lookup CHECK (
        NOT allow_lookup_property_read OR (attribute_type='Lookup' AND NOT is_primary_id AND logical_name ~ '^[a-z][a-z0-9_]{0,62}$')
    );
COMMIT;
