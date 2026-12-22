ALTER TABLE catalog_one_to_many_relationships
    DROP CONSTRAINT reference_create_requires_navigation,
    DROP COLUMN allow_reference_create;
