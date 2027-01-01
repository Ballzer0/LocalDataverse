BEGIN;
LOCK TABLE public.catalog_one_to_many_relationships IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS(SELECT 1 FROM public.catalog_one_to_many_relationships WHERE allow_owned_forward_write) THEN
        RAISE EXCEPTION 'disable owned forward reference write opt-ins before downgrade';
    END IF;
END;
$$;
ALTER TABLE public.catalog_one_to_many_relationships DROP COLUMN allow_owned_forward_write;
COMMIT;
