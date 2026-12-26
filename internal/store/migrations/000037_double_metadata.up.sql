BEGIN;
ALTER TABLE catalog_attributes
    ADD COLUMN double_min_value double precision,
    ADD COLUMN double_max_value double precision,
    ADD COLUMN double_precision integer,
    ADD CONSTRAINT double_facets_require_double CHECK (
        attribute_type='Double' OR (double_min_value IS NULL AND double_max_value IS NULL AND double_precision IS NULL)
    ),
    ADD CONSTRAINT double_facets_ordered CHECK (double_min_value <= double_max_value),
    ADD CONSTRAINT double_precision_range CHECK (double_precision BETWEEN 0 AND 5),
    ADD CONSTRAINT double_min_range CHECK (double_min_value BETWEEN -100000000000 AND 100000000000),
    ADD CONSTRAINT double_max_range CHECK (double_max_value BETWEEN -100000000000 AND 100000000000);
COMMIT;
