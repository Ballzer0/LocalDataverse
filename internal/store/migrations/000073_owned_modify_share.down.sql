BEGIN;
LOCK TABLE public.catalog_record_routes IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
 IF EXISTS(SELECT 1 FROM public.catalog_record_routes WHERE allow_owned_modify_share) THEN
  RAISE EXCEPTION 'disable ModifyAccess opt-ins before downgrade';
 END IF;
END;
$$;
DROP FUNCTION ldv_internal.serialize_owned_share_change(uuid,uuid,uuid);
DROP FUNCTION ldv_internal.prune_owned_share(uuid,uuid,uuid,uuid,boolean,boolean,boolean);
ALTER TABLE public.catalog_record_routes DROP COLUMN allow_owned_modify_share;
COMMIT;
