BEGIN;
ALTER TABLE public.catalog_record_routes ADD COLUMN allow_owned_grant_append boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT owned_grant_append_requires_consumption CHECK (NOT allow_owned_grant_append OR allow_owned_append_shares);
CREATE FUNCTION ldv_internal.grant_owned_append_share(target_table uuid, target_record uuid, target_generation uuid, recipient uuid, recipient_is_team boolean)
RETURNS boolean
LANGUAGE plpgsql
VOLATILE STRICT SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$
BEGIN
    PERFORM 1 FROM public.catalog_record_routes r
        JOIN public.catalog_tables t ON t.id=r.table_id
        JOIN ldv_internal.custom_record_identities ri ON ri.table_id=r.table_id AND ri.relation_name=r.relation_name AND ri.primary_id=t.primary_id
        WHERE r.table_id=target_table AND t.ownership='UserOwned'
          AND r.allow_owned_grant_append AND r.allow_owned_append_shares AND r.allow_owned_read AND r.allow_owned_lifecycle AND r.require_registered_teams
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
    INSERT INTO public.custom_record_shares(table_id,record_id,grantee_id,grantee_is_team,operation,lifecycle,lifecycle_generation)
        VALUES(target_table,target_record,recipient,recipient_is_team,'append',true,target_generation)
        ON CONFLICT (table_id,record_id,grantee_id,grantee_is_team,operation) DO NOTHING;
    RETURN EXISTS (
        SELECT 1 FROM public.custom_record_shares s
        WHERE s.table_id=target_table AND s.record_id=target_record
          AND s.grantee_id=recipient AND s.grantee_is_team=recipient_is_team AND s.operation='append'
          AND s.lifecycle AND s.lifecycle_generation=target_generation
    );
END;
$$;
REVOKE ALL ON FUNCTION ldv_internal.grant_owned_append_share(uuid,uuid,uuid,uuid,boolean) FROM PUBLIC;
ALTER TABLE public.catalog_record_routes ADD COLUMN allow_owned_grant_appendto boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT owned_grant_appendto_requires_consumption CHECK (NOT allow_owned_grant_appendto OR allow_owned_appendto_shares);
CREATE FUNCTION ldv_internal.grant_owned_appendto_share(target_table uuid, target_record uuid, target_generation uuid, recipient uuid, recipient_is_team boolean)
RETURNS boolean
LANGUAGE plpgsql
VOLATILE STRICT SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$
BEGIN
    PERFORM 1 FROM public.catalog_record_routes r
        JOIN public.catalog_tables t ON t.id=r.table_id
        JOIN ldv_internal.custom_record_identities ri ON ri.table_id=r.table_id AND ri.relation_name=r.relation_name AND ri.primary_id=t.primary_id
        WHERE r.table_id=target_table AND t.ownership='UserOwned'
          AND r.allow_owned_grant_appendto AND r.allow_owned_appendto_shares AND r.allow_owned_read AND r.allow_owned_lifecycle AND r.require_registered_teams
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
    INSERT INTO public.custom_record_shares(table_id,record_id,grantee_id,grantee_is_team,operation,lifecycle,lifecycle_generation)
        VALUES(target_table,target_record,recipient,recipient_is_team,'appendto',true,target_generation)
        ON CONFLICT (table_id,record_id,grantee_id,grantee_is_team,operation) DO NOTHING;
    RETURN EXISTS (
        SELECT 1 FROM public.custom_record_shares s
        WHERE s.table_id=target_table AND s.record_id=target_record
          AND s.grantee_id=recipient AND s.grantee_is_team=recipient_is_team AND s.operation='appendto'
          AND s.lifecycle AND s.lifecycle_generation=target_generation
    );
END;
$$;
REVOKE ALL ON FUNCTION ldv_internal.grant_owned_appendto_share(uuid,uuid,uuid,uuid,boolean) FROM PUBLIC;
CREATE FUNCTION ldv_internal.prune_owned_share(target_table uuid, target_record uuid, target_generation uuid,
    recipient uuid, recipient_is_team boolean, keep_read boolean, keep_write boolean, keep_delete boolean, keep_assign boolean, keep_append boolean, keep_appendto boolean)
RETURNS boolean
LANGUAGE plpgsql
VOLATILE STRICT SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$
BEGIN
    IF NOT (keep_read OR keep_write OR keep_delete OR keep_assign OR keep_append OR keep_appendto) THEN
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
          AND (NOT keep_append OR (r.allow_owned_append_shares AND r.allow_owned_grant_append))
          AND (NOT keep_appendto OR (r.allow_owned_appendto_shares AND r.allow_owned_grant_appendto))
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
          AND ((s.operation='read' AND NOT keep_read) OR (s.operation='write' AND NOT keep_write) OR (s.operation='delete' AND NOT keep_delete) OR (s.operation='assign' AND NOT keep_assign) OR (s.operation='append' AND NOT keep_append) OR (s.operation='appendto' AND NOT keep_appendto));
    RETURN true;
END;
$$;
REVOKE ALL ON FUNCTION ldv_internal.prune_owned_share(uuid,uuid,uuid,uuid,boolean,boolean,boolean,boolean,boolean,boolean,boolean) FROM PUBLIC;
-- Preserve the previous helper signature and ACL; omitted directional
-- rights are still removed even for the earlier wrapper signatures.
CREATE OR REPLACE FUNCTION ldv_internal.prune_owned_share(target_table uuid, target_record uuid, target_generation uuid,
    recipient uuid, recipient_is_team boolean, keep_read boolean, keep_write boolean, keep_delete boolean, keep_assign boolean)
RETURNS boolean
LANGUAGE sql
VOLATILE STRICT SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$
    SELECT ldv_internal.prune_owned_share(target_table,target_record,target_generation,recipient,recipient_is_team,keep_read,keep_write,keep_delete,keep_assign,false,false)
$$;
COMMIT;
