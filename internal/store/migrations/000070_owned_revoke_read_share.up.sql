BEGIN;
ALTER TABLE public.catalog_record_routes ADD COLUMN allow_owned_revoke_read boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT owned_revoke_read_requires_tracking CHECK (
        NOT allow_owned_revoke_read OR
        (allow_owned_read AND allow_owned_lifecycle AND require_registered_teams));

-- Revocation is allowed only for a single exact tracked Read fact.
-- Do not consult recipient activation or roles; a dormant share must
-- be removable without restoring its recipient's underlying access.
CREATE FUNCTION ldv_internal.revoke_owned_read_share(target_table uuid, target_record uuid, target_generation uuid, recipient uuid, recipient_is_team boolean)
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
          AND r.allow_owned_revoke_read AND r.allow_owned_read AND r.allow_owned_lifecycle AND r.require_registered_teams
          AND ri.record_id=target_record AND ri.generation_id=target_generation
    ) THEN
        RETURN false;
    END IF;
    DELETE FROM public.custom_record_shares s
    WHERE s.table_id=target_table AND s.record_id=target_record
      AND s.grantee_id=recipient AND s.grantee_is_team=recipient_is_team
      AND s.operation='read' AND s.lifecycle AND s.lifecycle_generation=target_generation;
    -- Identical response for an absent share, without revealing facts.
    RETURN true;
END;
$$;
REVOKE ALL ON FUNCTION ldv_internal.revoke_owned_read_share(uuid,uuid,uuid,uuid,boolean) FROM PUBLIC;
COMMIT;
