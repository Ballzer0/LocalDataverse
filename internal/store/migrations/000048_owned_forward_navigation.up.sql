ALTER TABLE catalog_one_to_many_relationships
    ADD COLUMN allow_owned_forward_read boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT owned_forward_read_requires_forward_navigation
        CHECK (NOT allow_owned_forward_read OR allow_record_navigation);
