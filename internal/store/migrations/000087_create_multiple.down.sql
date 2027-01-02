BEGIN;
LOCK TABLE public.catalog_record_routes IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS(SELECT 1 FROM public.catalog_record_routes WHERE allow_create_multiple) THEN
        RAISE EXCEPTION 'disable CreateMultiple opt-ins before downgrade';
    END IF;
END;
$$;
ALTER TABLE public.catalog_record_routes DROP COLUMN allow_create_multiple;
COMMIT;
