ALTER TABLE catalog_one_to_many_relationships
    DROP CONSTRAINT reference_write_requires_forward_navigation,
    DROP COLUMN allow_reference_write;
