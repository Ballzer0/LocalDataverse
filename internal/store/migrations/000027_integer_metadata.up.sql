BEGIN;
-- Unknown facets remain null; do not invent bounds for existing definitions.
ALTER TABLE catalog_attributes
    ADD COLUMN integer_min_value integer,
    ADD COLUMN integer_max_value integer,
    ADD COLUMN integer_format text,
    ADD CONSTRAINT integer_facets_require_integer CHECK (
        attribute_type = 'Integer' OR
        (integer_min_value IS NULL AND integer_max_value IS NULL AND integer_format IS NULL)
    ),
    ADD CONSTRAINT integer_facets_ordered CHECK (integer_min_value <= integer_max_value),
    ADD CONSTRAINT integer_format_supported CHECK (integer_format IN ('None','Duration','TimeZone','Language','Locale'));
COMMIT;
