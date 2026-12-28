BEGIN;
ALTER TABLE catalog_record_routes
    ADD COLUMN allow_owned_read boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT owned_read_only_route CHECK (
        NOT allow_owned_read OR (NOT allow_create AND NOT allow_update AND NOT allow_delete AND NOT emit_version)
    );
COMMIT;
