BEGIN;
ALTER TABLE catalog_record_routes ADD COLUMN allow_create boolean NOT NULL DEFAULT false;
ALTER TABLE catalog_attributes ADD COLUMN allow_custom_create boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT custom_create_requires_supported_nonkey CHECK (
        NOT allow_custom_create OR (NOT is_primary_id AND attribute_type IN ('String', 'Uniqueidentifier'))
    );
COMMIT;
