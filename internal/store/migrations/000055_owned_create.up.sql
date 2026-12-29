ALTER TABLE catalog_record_routes
    ADD COLUMN allow_owned_create boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT owned_create_requires_lifecycle
        CHECK (NOT allow_owned_create OR (allow_owned_read AND allow_owned_lifecycle));
