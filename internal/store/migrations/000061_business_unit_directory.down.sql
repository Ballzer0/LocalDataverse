BEGIN;
LOCK TABLE public.business_units, catalog_tables IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS(SELECT 1 FROM catalog_tables WHERE allow_bu_directory_read OR ownership='BusinessOwned')
       OR EXISTS(SELECT 1 FROM public.business_units WHERE directory_name IS NOT NULL) THEN
        RAISE EXCEPTION 'refusing to discard active or populated business unit directory or metadata';
    END IF;
END $$;
ALTER TABLE catalog_tables DROP CONSTRAINT bu_directory_identity,
    DROP COLUMN allow_bu_directory_read,
    DROP CONSTRAINT catalog_tables_ownership_check,
    ADD CONSTRAINT catalog_tables_ownership_check CHECK (ownership IN ('UserOwned','OrganizationOwned'));
ALTER TABLE public.business_units DROP COLUMN directory_name;
COMMIT;
