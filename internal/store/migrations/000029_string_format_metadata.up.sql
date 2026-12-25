BEGIN;
-- FormatName is the source of truth; legacy Format is derived on retrieval.
-- Existing metadata is not assigned a guessed default.
ALTER TABLE catalog_attributes
    ADD COLUMN string_format_name text,
    ADD CONSTRAINT string_format_name_supported CHECK (
        string_format_name IS NULL OR
        (attribute_type='String' AND string_format_name IN
            ('Text','Email','TextArea','Url','TickerSymbol','VersionNumber','Phone','Json','RichText'))
    );
COMMIT;
