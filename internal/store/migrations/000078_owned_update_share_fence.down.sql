BEGIN;
-- Do not silently restore the known stale-snapshot vulnerability on a
-- database with active API share-revocation routes. Quiesce the service
-- and disable those routes before a deliberate rollback.
LOCK TABLE public.catalog_record_routes IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS(SELECT 1 FROM public.catalog_record_routes WHERE allow_owned_revoke_read) THEN
        RAISE EXCEPTION 'disable share revocation routes before downgrading the owned update fence';
    END IF;
END;
$$;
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
        IF NOT EXISTS(SELECT 1 FROM ldv_internal.custom_record_identities WHERE table_id=route_id AND record_id=new_key) THEN
            RAISE EXCEPTION 'tracked record identity missing';
        END IF;
    ELSE
        RAISE EXCEPTION 'invalid owned lifecycle trigger event';
    END IF;
    RETURN NULL;
END;
$$;
COMMIT;
