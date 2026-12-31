BEGIN;
LOCK TABLE public.catalog_record_routes IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM public.catalog_record_routes WHERE allow_owned_grant_team_read) THEN
        RAISE EXCEPTION 'disable owned team read-share opt-ins before downgrade';
    END IF;
END;
$$;
DROP FUNCTION ldv_internal.grant_owned_team_read_share(uuid,uuid,uuid,uuid);
ALTER TABLE public.catalog_record_routes DROP COLUMN allow_owned_grant_team_read;
COMMIT;
