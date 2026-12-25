BEGIN;
-- Unconfigured metadata remains unknown rather than inventing a level or
-- claiming that a managed property is customizable.
ALTER TABLE catalog_attributes
    ADD COLUMN required_level text,
    ADD COLUMN required_level_can_be_changed boolean,
    ADD COLUMN required_level_managed_property_name text,
    ADD CONSTRAINT required_level_supported CHECK (
        required_level IN ('None','SystemRequired','ApplicationRequired','Recommended')
    ),
    ADD CONSTRAINT required_level_complete CHECK (
        (required_level IS NULL AND required_level_can_be_changed IS NULL AND required_level_managed_property_name IS NULL)
        OR
        (required_level IS NOT NULL AND required_level_can_be_changed IS NOT NULL AND required_level_managed_property_name IS NOT NULL
            AND required_level_managed_property_name ~ '^[a-z][a-z0-9_]{0,127}$')
    );
COMMIT;
