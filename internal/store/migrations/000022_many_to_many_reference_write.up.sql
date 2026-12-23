ALTER TABLE catalog_many_to_many_relationships
    ADD COLUMN allow_reference_write boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT many_to_many_reference_requires_navigation
        CHECK (NOT allow_reference_write OR allow_record_navigation);
