ALTER TABLE catalog_attributes
    ADD COLUMN string_max_length integer,
    ADD CONSTRAINT catalog_attributes_valid_string_length
        CHECK (string_max_length IS NULL OR (attribute_type = 'String' AND string_max_length > 0));
