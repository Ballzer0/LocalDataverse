BEGIN;
ALTER TABLE catalog_record_routes ADD COLUMN allow_update boolean NOT NULL DEFAULT false;
ALTER TABLE catalog_attributes ADD COLUMN allow_custom_update boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT custom_update_requires_supported_nonkey CHECK (
        NOT allow_custom_update OR (NOT is_primary_id AND attribute_type IN ('String', 'Uniqueidentifier'))
    );
COMMIT;
