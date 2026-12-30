ALTER TABLE catalog_record_routes
    ADD COLUMN allow_owned_version boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT owned_version_requires_lifecycle
        CHECK (NOT allow_owned_version OR (allow_owned_read AND allow_owned_lifecycle));
