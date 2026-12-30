BEGIN;
-- A local group team has a stable Dataverse-facing identity separate
-- from the signed Entra group object ID. Existing unregistered groups
-- retain their legacy identity until a reviewed migration maps them.
CREATE TABLE public.group_teams (
    id uuid PRIMARY KEY,
    entra_group_id uuid UNIQUE NOT NULL,
    business_unit uuid NOT NULL REFERENCES public.business_units(id),
    name text NOT NULL CHECK (length(btrim(name)) >= 1 AND length(name) <= 256),
    active boolean NOT NULL DEFAULT true
);
REVOKE ALL ON public.group_teams FROM PUBLIC;

-- Deactivate instead of deleting or reassigning identities. A stale
-- record/share must not acquire a different team through ID reuse.
CREATE FUNCTION ldv_internal.retain_group_team_identity() RETURNS trigger
LANGUAGE plpgsql SET search_path=pg_catalog,pg_temp AS $$
DECLARE
    rel record;
    collision boolean;
BEGIN
    IF TG_OP = 'INSERT' THEN
        -- A distinct mapped identity cannot take over an existing raw
        -- group owner, share or assignment. Migrations must allocate a
        -- fresh team ID (or use the exact same group ID for conversion).
        IF NEW.id <> NEW.entra_group_id THEN
            IF EXISTS(SELECT 1 FROM public.group_roles g WHERE g.group_id=NEW.id)
               OR EXISTS(SELECT 1 FROM public.accounts a WHERE a.owner_team=NEW.id)
               OR EXISTS(SELECT 1 FROM public.account_shares s WHERE s.grantee_is_team AND s.grantee_id=NEW.id)
               OR EXISTS(SELECT 1 FROM public.custom_record_shares s WHERE s.grantee_is_team AND s.grantee_id=NEW.id) THEN
                RAISE EXCEPTION 'local team ID collides with an existing legacy group identity';
            END IF;
            FOR rel IN SELECT r.relation_name,pa.atttypid
                FROM public.catalog_record_routes r
                JOIN public.catalog_tables t ON t.id=r.table_id
                JOIN pg_catalog.pg_namespace ns ON ns.nspname='record_data'
                JOIN pg_catalog.pg_class c ON c.relnamespace=ns.oid AND c.relname=r.relation_name
                JOIN pg_catalog.pg_attribute pa ON pa.attrelid=c.oid AND pa.attname='_ldv_owner_team' AND NOT pa.attisdropped
                WHERE t.ownership='UserOwned'
            LOOP
                IF rel.atttypid <> 'pg_catalog.uuid'::regtype THEN
                    RAISE EXCEPTION 'invalid legacy team ownership configuration';
                END IF;
                EXECUTE format('SELECT EXISTS(SELECT 1 FROM ONLY record_data.%I WHERE _ldv_owner_team=$1)',rel.relation_name)
                    INTO collision USING NEW.id;
                IF collision THEN
                    RAISE EXCEPTION 'local team ID collides with an existing legacy group owner';
                END IF;
            END LOOP;
        END IF;
        RETURN NEW;
    END IF;
    IF TG_OP <> 'UPDATE' THEN
        RAISE EXCEPTION 'group team identities must be retained; deactivate instead';
    END IF;
    IF NEW.id IS DISTINCT FROM OLD.id OR NEW.entra_group_id IS DISTINCT FROM OLD.entra_group_id THEN
        RAISE EXCEPTION 'group team identity and Entra group mapping are immutable';
    END IF;
    RETURN NEW;
END;
$$;
REVOKE ALL ON FUNCTION ldv_internal.retain_group_team_identity() FROM PUBLIC;
CREATE TRIGGER ldv_group_team_identity BEFORE INSERT OR UPDATE OR DELETE ON public.group_teams
    FOR EACH ROW EXECUTE FUNCTION ldv_internal.retain_group_team_identity();
CREATE TRIGGER ldv_group_team_truncate BEFORE TRUNCATE ON public.group_teams
    FOR EACH STATEMENT EXECUTE FUNCTION ldv_internal.retain_group_team_identity();
ALTER TABLE public.group_teams ENABLE ALWAYS TRIGGER ldv_group_team_identity;
ALTER TABLE public.group_teams ENABLE ALWAYS TRIGGER ldv_group_team_truncate;

ALTER TABLE catalog_record_routes ADD COLUMN require_registered_teams boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT registered_teams_require_lifecycle
    CHECK (NOT require_registered_teams OR (allow_owned_read AND allow_owned_lifecycle));
COMMIT;
