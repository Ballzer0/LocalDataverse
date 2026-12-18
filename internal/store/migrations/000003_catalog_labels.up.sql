BEGIN;
ALTER TABLE catalog_tables
    ADD COLUMN logical_collection_name text,
    ADD COLUMN display_name jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(display_name) = 'array'),
    ADD COLUMN description jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(description) = 'array');
UPDATE catalog_tables SET logical_collection_name = entity_set_name;
ALTER TABLE catalog_tables ALTER COLUMN logical_collection_name SET NOT NULL;
ALTER TABLE catalog_attributes
    ADD COLUMN display_name jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(display_name) = 'array'),
    ADD COLUMN description jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(description) = 'array');
UPDATE catalog_tables SET display_name = '[{"Label":"Account","LanguageCode":1033},{"Label":"Konto","LanguageCode":1044}]'
WHERE logical_name = 'account';
UPDATE catalog_attributes SET
    display_name = '[{"Label":"Account Name","LanguageCode":1033},{"Label":"Kontonavn","LanguageCode":1044}]',
    description = '[{"Label":"The name of the account.","LanguageCode":1033},{"Label":"Navnet på kontoen.","LanguageCode":1044}]'
WHERE table_id = (SELECT id FROM catalog_tables WHERE logical_name = 'account') AND logical_name = 'name';
COMMIT;
