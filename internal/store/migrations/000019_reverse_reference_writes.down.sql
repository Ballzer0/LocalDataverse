ALTER TABLE catalog_one_to_many_relationships
    DROP CONSTRAINT reverse_reference_write_requires_navigation,
    DROP COLUMN allow_reverse_reference_write;
