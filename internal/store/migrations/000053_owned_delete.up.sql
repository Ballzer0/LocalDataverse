ALTER TABLE catalog_record_routes
    ADD COLUMN allow_owned_delete boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT owned_delete_requires_lifecycle
        CHECK (NOT allow_owned_delete OR (allow_owned_read AND allow_owned_lifecycle));
