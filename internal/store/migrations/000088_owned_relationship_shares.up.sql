BEGIN;
ALTER TABLE public.catalog_record_routes ADD COLUMN allow_owned_append_shares boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT owned_append_shares_require_tracked_route CHECK (
        NOT allow_owned_append_shares OR
        (allow_owned_read AND allow_owned_lifecycle AND require_registered_teams AND allow_owned_revoke_read)),
    ADD CONSTRAINT owned_append_shares_route_identity UNIQUE(table_id,allow_owned_append_shares);
ALTER TABLE public.custom_record_shares
    ADD COLUMN append_share_enabled boolean GENERATED ALWAYS AS
        (CASE WHEN operation='append' THEN true ELSE NULL END) STORED,
    ADD CONSTRAINT owned_append_share_route FOREIGN KEY(table_id,append_share_enabled)
        REFERENCES public.catalog_record_routes(table_id,allow_owned_append_shares);
ALTER TABLE public.catalog_record_routes ADD COLUMN allow_owned_appendto_shares boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT owned_appendto_shares_require_tracked_route CHECK (
        NOT allow_owned_appendto_shares OR
        (allow_owned_read AND allow_owned_lifecycle AND require_registered_teams AND allow_owned_revoke_read)),
    ADD CONSTRAINT owned_appendto_shares_route_identity UNIQUE(table_id,allow_owned_appendto_shares);
ALTER TABLE public.custom_record_shares
    ADD COLUMN appendto_share_enabled boolean GENERATED ALWAYS AS
        (CASE WHEN operation='appendto' THEN true ELSE NULL END) STORED,
    ADD CONSTRAINT owned_appendto_share_route FOREIGN KEY(table_id,appendto_share_enabled)
        REFERENCES public.catalog_record_routes(table_id,allow_owned_appendto_shares);
ALTER TABLE public.custom_record_shares
    DROP CONSTRAINT custom_record_shares_operation_check,
    ADD CONSTRAINT custom_record_shares_operation_check CHECK(operation='read' OR (operation IN ('write','delete','assign','append','appendto') AND lifecycle));
-- Existing exact revocation and replacement remove new seeded facts.
-- Issuance remains restricted to the existing four rights.
CREATE OR REPLACE FUNCTION ldv_internal.revoke_owned_read_share(target_table uuid, target_record uuid, target_generation uuid, recipient uuid, recipient_is_team boolean)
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
      AND s.operation IN ('read','write','delete','assign','append','appendto') AND s.lifecycle AND s.lifecycle_generation=target_generation;
    -- Identical response for an absent share, without revealing facts.
    RETURN true;
END;
$$;
CREATE OR REPLACE FUNCTION ldv_internal.prune_owned_share(target_table uuid, target_record uuid, target_generation uuid,
    recipient uuid, recipient_is_team boolean, keep_read boolean, keep_write boolean, keep_delete boolean, keep_assign boolean)
RETURNS boolean
LANGUAGE plpgsql
VOLATILE STRICT SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$
BEGIN
    IF NOT (keep_read OR keep_write OR keep_delete OR keep_assign) THEN
        RETURN false;
    END IF;
    PERFORM 1 FROM public.catalog_record_routes r
        JOIN public.catalog_tables t ON t.id=r.table_id
        JOIN ldv_internal.custom_record_identities ri ON ri.table_id=r.table_id AND ri.relation_name=r.relation_name AND ri.primary_id=t.primary_id
        WHERE r.table_id=target_table AND t.ownership='UserOwned'
          AND r.allow_owned_modify_share AND r.allow_owned_revoke_read
          AND r.allow_owned_read AND r.allow_owned_lifecycle AND r.require_registered_teams
          AND (NOT keep_read OR (CASE WHEN recipient_is_team THEN r.allow_owned_grant_team_read ELSE r.allow_owned_grant_user_read END))
          AND (NOT keep_write OR (r.allow_owned_write_shares AND r.allow_owned_grant_write))
          AND (NOT keep_delete OR (r.allow_owned_delete_shares AND r.allow_owned_grant_delete))
          AND (NOT keep_assign OR (r.allow_owned_assign_shares AND r.allow_owned_grant_assign))
          AND ri.record_id=target_record AND ri.generation_id=target_generation
        FOR SHARE OF r;
    IF NOT FOUND THEN
        RETURN false;
    END IF;
    IF recipient_is_team THEN
        PERFORM 1 FROM public.group_teams p WHERE p.id=recipient AND p.active FOR SHARE OF p;
    ELSE
        PERFORM 1 FROM public.principals p WHERE p.id=recipient AND p.active FOR SHARE OF p;
    END IF;
    IF NOT FOUND THEN
        RETURN false;
    END IF;
    -- Lock all modeled facts in deterministic order. Missing shares
    -- are not created by ModifyAccess; use GrantAccess instead.
    PERFORM 1 FROM public.custom_record_shares s
        WHERE s.table_id=target_table AND s.record_id=target_record
          AND s.grantee_id=recipient AND s.grantee_is_team=recipient_is_team
          AND s.lifecycle AND s.lifecycle_generation=target_generation
          AND s.operation IN ('read','write','delete','assign','append','appendto')
        ORDER BY s.operation FOR UPDATE OF s;
    IF NOT FOUND THEN
        RETURN false;
    END IF;
    DELETE FROM public.custom_record_shares s
        WHERE s.table_id=target_table AND s.record_id=target_record
          AND s.grantee_id=recipient AND s.grantee_is_team=recipient_is_team
          AND s.lifecycle AND s.lifecycle_generation=target_generation
          AND ((s.operation='read' AND NOT keep_read) OR (s.operation='write' AND NOT keep_write) OR (s.operation='delete' AND NOT keep_delete) OR (s.operation='assign' AND NOT keep_assign) OR s.operation IN ('append','appendto'));
    RETURN true;
END;
$$;
COMMIT;
