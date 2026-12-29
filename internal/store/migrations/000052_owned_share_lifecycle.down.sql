BEGIN;
LOCK TABLE public.catalog_record_routes,public.catalog_tables,public.custom_record_shares,ldv_internal.custom_record_identities IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS(SELECT 1 FROM public.catalog_record_routes WHERE allow_owned_lifecycle)
       OR EXISTS(SELECT 1 FROM ldv_internal.custom_record_identities)
       OR EXISTS(SELECT 1 FROM public.custom_record_shares WHERE lifecycle)
       OR EXISTS(SELECT 1 FROM pg_catalog.pg_trigger WHERE tgfoid='ldv_internal.track_owned_identity()'::regprocedure) THEN
        RAISE EXCEPTION 'refusing to discard active owned share lifecycle';
    END IF;
END $$;
DROP FUNCTION ldv_internal.track_owned_identity();
ALTER TABLE public.custom_record_shares
    DROP CONSTRAINT owned_share_lifecycle_identity,
    DROP CONSTRAINT owned_share_lifecycle_route,
    DROP CONSTRAINT owned_share_lifecycle_generation,
    DROP COLUMN lifecycle_generation,
    DROP COLUMN tracked_record_id,
    DROP COLUMN lifecycle;
DROP TABLE ldv_internal.custom_record_identities;
ALTER TABLE public.catalog_record_routes
    DROP CONSTRAINT owned_lifecycle_route_relation,
    DROP CONSTRAINT owned_lifecycle_route_flag,
    DROP CONSTRAINT owned_lifecycle_requires_owned_read,
    DROP COLUMN allow_owned_lifecycle;
ALTER TABLE public.catalog_tables DROP CONSTRAINT owned_lifecycle_table_primary;
COMMIT;
