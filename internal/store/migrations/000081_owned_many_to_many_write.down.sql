BEGIN;
LOCK TABLE public.catalog_many_to_many_relationships IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS(SELECT 1 FROM public.catalog_many_to_many_relationships WHERE allow_owned_reference_write) THEN
        RAISE EXCEPTION 'disable owned many-to-many write opt-ins before downgrade';
    END IF;
END;
$$;
ALTER TABLE public.catalog_many_to_many_relationships DROP COLUMN allow_owned_reference_write;
COMMIT;
