BEGIN;
ALTER TABLE catalog_record_routes ADD COLUMN allow_owned_assign_team boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT owned_assign_team_requires_tracked_update CHECK (
        NOT allow_owned_assign_team OR
        (allow_owned_read AND allow_owned_lifecycle AND allow_owned_update AND require_registered_teams));

-- Lock the actual local team, not the Entra group ID or a member claim.
-- Returning only the existing registry facts avoids granting policy UPDATE.
CREATE FUNCTION ldv_internal.lock_active_group_team(team uuid)
RETURNS TABLE (business_unit uuid, entra_group_id uuid)
LANGUAGE sql
VOLATILE STRICT SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$
    SELECT t.business_unit,t.entra_group_id FROM public.group_teams t
    WHERE t.id=$1 AND t.active
    FOR SHARE OF t;
$$;
REVOKE ALL ON FUNCTION ldv_internal.lock_active_group_team(uuid) FROM PUBLIC;
COMMIT;
