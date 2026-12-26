BEGIN;
-- Memo shares the text length and format facets, but has its own
-- supported format names and Dataverse character limit.
ALTER TABLE catalog_attributes
    DROP CONSTRAINT catalog_attributes_valid_string_length,
    DROP CONSTRAINT string_format_name_supported,
    DROP CONSTRAINT custom_update_requires_supported_nonkey,
    DROP CONSTRAINT custom_create_requires_supported_nonkey,
    ADD CONSTRAINT catalog_attributes_valid_string_length CHECK (
        string_max_length IS NULL OR
        (attribute_type='String' AND string_max_length > 0) OR
        (attribute_type='Memo' AND string_max_length BETWEEN 1 AND 1048576)
    ),
    ADD CONSTRAINT string_format_name_supported CHECK (
        string_format_name IS NULL OR
        (attribute_type='String' AND string_format_name IN
            ('Text','Email','TextArea','Url','TickerSymbol','VersionNumber','Phone','Json','RichText')) OR
        (attribute_type='Memo' AND string_format_name IN ('Text','Email','TextArea','RichText'))
    ),
    ADD CONSTRAINT custom_update_requires_supported_nonkey CHECK (
        NOT allow_custom_update OR (NOT is_primary_id AND attribute_type IN ('String','Uniqueidentifier','Boolean','Integer','Picklist','Memo'))
    ),
    ADD CONSTRAINT custom_create_requires_supported_nonkey CHECK (
        NOT allow_custom_create OR (NOT is_primary_id AND attribute_type IN ('String','Uniqueidentifier','Boolean','Integer','Picklist','Memo'))
    );
COMMIT;
