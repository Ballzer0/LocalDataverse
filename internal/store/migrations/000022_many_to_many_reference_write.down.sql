ALTER TABLE catalog_many_to_many_relationships
    DROP CONSTRAINT many_to_many_reference_requires_navigation,
    DROP COLUMN allow_reference_write;
