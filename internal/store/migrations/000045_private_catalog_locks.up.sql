BEGIN;
-- PostgreSQL row-lock clauses require UPDATE privilege, even when the
-- application never writes the locked catalog row. Keep that privilege
-- with the migration owner; operators can grant these two narrow calls
-- to the runtime role without granting catalog/policy UPDATE.
CREATE SCHEMA ldv_internal;
REVOKE ALL ON SCHEMA ldv_internal FROM PUBLIC;

CREATE FUNCTION ldv_internal.lock_choice_options(choice uuid, options integer[])
RETURNS SETOF integer
LANGUAGE plpgsql
VOLATILE STRICT SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$
BEGIN
    IF cardinality($2) NOT BETWEEN 1 AND 150
       OR array_ndims($2) IS DISTINCT FROM 1
       OR array_lower($2, 1) IS DISTINCT FROM 1 THEN
        RAISE EXCEPTION 'invalid option lock request' USING ERRCODE = '22023';
    END IF;
    IF (SELECT count(DISTINCT requested.value) FROM unnest($2) AS requested(value))
        <> cardinality($2) THEN
        RAISE EXCEPTION 'invalid option lock request' USING ERRCODE = '22023';
    END IF;
    RETURN QUERY
        SELECT o.value FROM public.catalog_choice_options o
        WHERE o.choice_id = $1 AND o.value = ANY($2)
        ORDER BY o.value
        FOR KEY SHARE OF o;
END;
$$;
REVOKE ALL ON FUNCTION ldv_internal.lock_choice_options(uuid, integer[]) FROM PUBLIC;

-- Only the active principal's business unit is returned. A SHARE lock
-- prevents concurrent modification/deactivation until account creation
-- commits. Authorization and ancestry resolution stay in application code.
CREATE FUNCTION ldv_internal.lock_active_principal(principal uuid)
RETURNS SETOF uuid
LANGUAGE sql
VOLATILE STRICT SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$
    SELECT p.business_unit FROM public.principals p
    WHERE p.id = $1 AND p.active
    FOR SHARE OF p;
$$;
REVOKE ALL ON FUNCTION ldv_internal.lock_active_principal(uuid) FROM PUBLIC;
COMMIT;
