ALTER TABLE catalog_one_to_many_relationships
    ADD COLUMN allow_reference_write boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT reference_write_requires_forward_navigation
        CHECK (NOT allow_reference_write OR allow_record_navigation);
