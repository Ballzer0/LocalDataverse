BEGIN;
-- Existing read-only routes and share facts retain their original behavior.
-- A reviewed later migration must lock, seed and install both triggers
-- before opting a physical table into the tracked lifecycle.
ALTER TABLE catalog_record_routes
    ADD COLUMN allow_owned_lifecycle boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT owned_lifecycle_requires_owned_read CHECK (NOT allow_owned_lifecycle OR allow_owned_read),
    ADD CONSTRAINT owned_lifecycle_route_flag UNIQUE(table_id, allow_owned_lifecycle),
    ADD CONSTRAINT owned_lifecycle_route_relation UNIQUE(table_id, relation_name, allow_owned_lifecycle);
ALTER TABLE catalog_tables
    ADD CONSTRAINT owned_lifecycle_table_primary UNIQUE(id, primary_id);

CREATE TABLE ldv_internal.custom_record_identities (
    table_id uuid NOT NULL,
    record_id uuid NOT NULL,
    relation_name text NOT NULL,
    primary_id text NOT NULL,
    lifecycle boolean NOT NULL DEFAULT true CHECK (lifecycle),
    generation_id uuid NOT NULL DEFAULT gen_random_uuid(),
    PRIMARY KEY(table_id, record_id),
    UNIQUE(table_id, record_id, generation_id),
    FOREIGN KEY(table_id, relation_name, lifecycle)
        REFERENCES public.catalog_record_routes(table_id, relation_name, allow_owned_lifecycle),
    FOREIGN KEY(table_id, primary_id)
        REFERENCES public.catalog_tables(id, primary_id)
);
REVOKE ALL ON ldv_internal.custom_record_identities FROM PUBLIC;

-- Legacy shares have a null tracked member. For a tracked route the
-- composite route FK requires lifecycle=true, and that makes the second
-- FK a real incarnation reference. Its UUID prevents a delayed share
-- for an old incarnation from becoming a grant on a reused GUID.
-- Concurrent shares and deletes participate in PostgreSQL FK locking.
ALTER TABLE public.custom_record_shares
    ADD COLUMN lifecycle boolean NOT NULL DEFAULT false,
    ADD COLUMN lifecycle_generation uuid,
    ADD CONSTRAINT owned_share_lifecycle_generation CHECK (lifecycle = (lifecycle_generation IS NOT NULL)),
    ADD COLUMN tracked_record_id uuid GENERATED ALWAYS AS
        (CASE WHEN lifecycle THEN record_id ELSE NULL END) STORED,
    ADD CONSTRAINT owned_share_lifecycle_route
        FOREIGN KEY(table_id, lifecycle)
        REFERENCES public.catalog_record_routes(table_id, allow_owned_lifecycle)
        DEFERRABLE INITIALLY IMMEDIATE,
    ADD CONSTRAINT owned_share_lifecycle_identity
        FOREIGN KEY(table_id, tracked_record_id, lifecycle_generation)
        REFERENCES ldv_internal.custom_record_identities(table_id, record_id, generation_id) ON DELETE CASCADE;
CREATE INDEX owned_share_lifecycle_identity_idx
    ON public.custom_record_shares(table_id, tracked_record_id, lifecycle_generation)
    WHERE tracked_record_id IS NOT NULL;

-- The operator installs this same function only as two migration-owned
-- triggers on a registered table. The dedicated API login does not have
-- EXECUTE, TRIGGER, or direct identity/share write privileges.
CREATE FUNCTION ldv_internal.track_owned_identity()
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
REVOKE ALL ON FUNCTION ldv_internal.track_owned_identity() FROM PUBLIC;
COMMIT;
