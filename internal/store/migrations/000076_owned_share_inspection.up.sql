BEGIN;
ALTER TABLE public.catalog_record_routes ADD COLUMN allow_owned_inspect_shares boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT owned_inspection_requires_tracked_revocation CHECK (
        NOT allow_owned_inspect_shares OR
        (allow_owned_read AND allow_owned_lifecycle AND require_registered_teams AND allow_owned_revoke_read));
COMMIT;
