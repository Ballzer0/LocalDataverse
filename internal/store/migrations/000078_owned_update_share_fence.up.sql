BEGIN;
-- Preserve the function OID, attached triggers and existing ACL.
CREATE OR REPLACE FUNCTION ldv_internal.track_owned_identity()
RETURNS trigger
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$
DECLARE
    route_id uuid;
    route_primary text;
    old_key uuid;
    new_key uuid;
BEGIN
    IF TG_TABLE_SCHEMA <> 'record_data' OR TG_NARGS <> 0 THEN
        RAISE EXCEPTION 'invalid owned lifecycle trigger configuration';
    END IF;
    SELECT r.table_id, t.primary_id INTO STRICT route_id, route_primary
    FROM public.catalog_record_routes r JOIN public.catalog_tables t ON t.id=r.table_id
    WHERE r.relation_name=TG_TABLE_NAME AND r.allow_owned_lifecycle
      AND r.allow_owned_read AND t.ownership='UserOwned';

    IF TG_OP='TRUNCATE' THEN
        RAISE EXCEPTION 'tracked record tables must be deleted row by row';
    END IF;
    IF TG_LEVEL <> 'ROW' OR TG_WHEN <> 'AFTER' THEN
        RAISE EXCEPTION 'invalid owned lifecycle trigger event';
    END IF;
    IF TG_OP IN ('DELETE','UPDATE') THEN
        EXECUTE format('SELECT ($1).%I',route_primary) INTO old_key USING OLD;
        IF old_key IS NULL THEN
            RAISE EXCEPTION 'tracked record has no primary identity';
        END IF;
    END IF;
    IF TG_OP IN ('INSERT','UPDATE') THEN
        EXECUTE format('SELECT ($1).%I',route_primary) INTO new_key USING NEW;
        IF new_key IS NULL THEN
            RAISE EXCEPTION 'tracked record has no primary identity';
        END IF;
    END IF;
    IF TG_OP='INSERT' THEN
        INSERT INTO ldv_internal.custom_record_identities(table_id,record_id,relation_name,primary_id)
        VALUES(route_id,new_key,TG_TABLE_NAME,route_primary);
    ELSIF TG_OP='DELETE' THEN
        DELETE FROM ldv_internal.custom_record_identities WHERE table_id=route_id AND record_id=old_key;
        IF NOT FOUND THEN
            RAISE EXCEPTION 'tracked record identity missing';
        END IF;
    ELSIF TG_OP='UPDATE' THEN
        IF old_key IS DISTINCT FROM new_key THEN
            RAISE EXCEPTION 'tracked record primary identity is immutable';
        END IF;
        -- A record UPDATE relying on a share may have a repeatable-read
        -- snapshot predating a committed RevokeAccess or ModifyAccess.
        -- Share actions touch this same exact identity tuple without
        -- changing its generation. The AFTER trigger forces any stale
        -- mutation to fail with SQLSTATE 40001 and roll back the row.
        -- Lock order matches the share action: physical row, then identity.
        UPDATE ldv_internal.custom_record_identities ri SET generation_id=ri.generation_id
        WHERE ri.table_id=route_id AND ri.record_id=new_key
          AND ri.relation_name=TG_TABLE_NAME AND ri.primary_id=route_primary;
        IF NOT FOUND THEN
            RAISE EXCEPTION 'tracked record identity missing';
        END IF;
    ELSE
        RAISE EXCEPTION 'invalid owned lifecycle trigger event';
    END IF;
    RETURN NULL;
END;
$$;
COMMIT;
