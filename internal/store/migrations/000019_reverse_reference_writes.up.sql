ALTER TABLE catalog_one_to_many_relationships
    ADD COLUMN allow_reverse_reference_write boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT reverse_reference_write_requires_navigation
        CHECK (NOT allow_reverse_reference_write OR (allow_reverse_navigation AND allow_reference_write));
