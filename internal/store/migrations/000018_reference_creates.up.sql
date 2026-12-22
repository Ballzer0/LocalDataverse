ALTER TABLE catalog_one_to_many_relationships
    ADD COLUMN allow_reference_create boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT reference_create_requires_navigation
        CHECK (NOT allow_reference_create OR allow_record_navigation);
