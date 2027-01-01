BEGIN;
ALTER TABLE public.catalog_record_routes ADD COLUMN allow_owned_inspect_principal boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT owned_principal_inspection_requires_tracking CHECK (
        NOT allow_owned_inspect_principal OR
        (allow_owned_read AND allow_owned_lifecycle AND require_registered_teams));
COMMIT;
