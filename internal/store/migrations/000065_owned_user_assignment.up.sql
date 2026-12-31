BEGIN;
ALTER TABLE catalog_record_routes ADD COLUMN allow_owned_assign_user boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT owned_assign_user_requires_tracked_update CHECK (
        NOT allow_owned_assign_user OR
        (allow_owned_read AND allow_owned_lifecycle AND allow_owned_update AND require_registered_teams));
COMMIT;
