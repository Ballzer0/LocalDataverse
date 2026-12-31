BEGIN;
ALTER TABLE public.catalog_record_routes ADD COLUMN allow_owned_grant_team_read boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT owned_grant_team_read_requires_tracking CHECK (
        NOT allow_owned_grant_team_read OR
        (allow_owned_read AND allow_owned_lifecycle AND require_registered_teams));

-- Only the application can evaluate the authenticated caller's row scope.
-- The service login receives this narrow insert capability, never generic
-- policy-table INSERT/UPDATE/DELETE. The supplied generation must still
-- identify the same tracked record and the recipient must be an active registered team.
CREATE FUNCTION ldv_internal.grant_owned_team_read_share(target_table uuid, target_record uuid, target_generation uuid, recipient uuid)
RETURNS boolean
LANGUAGE plpgsql
VOLATILE STRICT SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM public.catalog_record_routes r
        JOIN public.catalog_tables t ON t.id=r.table_id
        JOIN ldv_internal.custom_record_identities ri ON ri.table_id=r.table_id AND ri.relation_name=r.relation_name AND ri.primary_id=t.primary_id
        WHERE r.table_id=target_table AND t.ownership='UserOwned'
          AND r.allow_owned_grant_team_read AND r.allow_owned_read AND r.allow_owned_lifecycle AND r.require_registered_teams
          AND ri.record_id=target_record AND ri.generation_id=target_generation
    ) THEN
        RETURN false;
    END IF;
    PERFORM 1 FROM public.group_teams p WHERE p.id=recipient AND p.active FOR SHARE OF p;
    IF NOT FOUND THEN
        RETURN false;
    END IF;
    INSERT INTO public.custom_record_shares(table_id,record_id,grantee_id,grantee_is_team,operation,lifecycle,lifecycle_generation)
        VALUES(target_table,target_record,recipient,true,'read',true,target_generation)
        ON CONFLICT (table_id,record_id,grantee_id,grantee_is_team,operation) DO NOTHING;
    RETURN EXISTS (
        SELECT 1 FROM public.custom_record_shares s
        WHERE s.table_id=target_table AND s.record_id=target_record
          AND s.grantee_id=recipient AND s.grantee_is_team AND s.operation='read'
          AND s.lifecycle AND s.lifecycle_generation=target_generation
    );
END;
$$;
REVOKE ALL ON FUNCTION ldv_internal.grant_owned_team_read_share(uuid,uuid,uuid,uuid) FROM PUBLIC;
COMMIT;
