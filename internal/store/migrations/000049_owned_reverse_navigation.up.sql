ALTER TABLE catalog_one_to_many_relationships
    ADD COLUMN allow_owned_reverse_read boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT owned_reverse_read_requires_reverse_navigation
        CHECK (NOT allow_owned_reverse_read OR allow_reverse_navigation);
