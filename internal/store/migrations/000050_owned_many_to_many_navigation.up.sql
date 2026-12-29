ALTER TABLE catalog_many_to_many_relationships
    ADD COLUMN allow_owned_read boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT owned_many_to_many_read_requires_navigation
        CHECK (NOT allow_owned_read OR allow_record_navigation);
