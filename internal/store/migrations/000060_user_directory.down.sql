BEGIN;
LOCK TABLE public.principals, catalog_tables IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS(SELECT 1 FROM catalog_tables WHERE allow_user_directory_read)
       OR EXISTS(SELECT 1 FROM public.principals WHERE directory_fullname IS NOT NULL) THEN
        RAISE EXCEPTION 'refusing to discard active or populated user directory';
    END IF;
END $$;
ALTER TABLE catalog_tables DROP CONSTRAINT user_directory_identity,
    DROP COLUMN allow_user_directory_read;
ALTER TABLE public.principals DROP COLUMN directory_fullname;
COMMIT;
