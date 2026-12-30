BEGIN;
LOCK TABLE public.group_teams,catalog_record_routes IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS(SELECT 1 FROM public.group_teams) OR EXISTS(SELECT 1 FROM catalog_record_routes WHERE require_registered_teams) THEN
        RAISE EXCEPTION 'refusing to discard registered group team identities or route opt-ins';
    END IF;
END $$;
ALTER TABLE catalog_record_routes DROP CONSTRAINT registered_teams_require_lifecycle,DROP COLUMN require_registered_teams;
DROP TABLE public.group_teams;
DROP FUNCTION ldv_internal.retain_group_team_identity();
COMMIT;
