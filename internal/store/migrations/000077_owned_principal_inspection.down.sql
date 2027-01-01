BEGIN;
LOCK TABLE public.catalog_record_routes IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS(SELECT 1 FROM public.catalog_record_routes WHERE allow_owned_inspect_principal) THEN
        RAISE EXCEPTION 'disable principal access inspection opt-ins before downgrade';
    END IF;
END;
$$;
ALTER TABLE public.catalog_record_routes DROP COLUMN allow_owned_inspect_principal;
COMMIT;
