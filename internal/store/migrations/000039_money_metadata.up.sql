BEGIN;
ALTER TABLE catalog_attributes
    ADD COLUMN money_min_value double precision,
    ADD COLUMN money_max_value double precision,
    ADD COLUMN money_precision integer,
    ADD COLUMN money_precision_source integer,
    ADD COLUMN money_is_base_currency boolean,
    ADD CONSTRAINT money_facets_require_money CHECK (
        attribute_type='Money' OR (money_min_value IS NULL AND money_max_value IS NULL
            AND money_precision IS NULL AND money_precision_source IS NULL AND money_is_base_currency IS NULL)
    ),
    ADD CONSTRAINT money_facets_ordered CHECK (money_min_value <= money_max_value),
    ADD CONSTRAINT money_precision_range CHECK (money_precision BETWEEN 0 AND 4),
    ADD CONSTRAINT money_precision_source_range CHECK (money_precision_source BETWEEN 0 AND 2),
    ADD CONSTRAINT money_min_range CHECK (money_min_value BETWEEN -922337203685477 AND 922337203685477),
    ADD CONSTRAINT money_max_range CHECK (money_max_value BETWEEN -922337203685477 AND 922337203685477);
COMMIT;
