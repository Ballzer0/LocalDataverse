ALTER TABLE catalog_record_routes
    ADD COLUMN allow_owned_update boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT owned_update_requires_lifecycle
        CHECK (NOT allow_owned_update OR (allow_owned_read AND allow_owned_lifecycle));
