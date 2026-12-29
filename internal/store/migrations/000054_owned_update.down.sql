BEGIN;
LOCK TABLE catalog_record_routes IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS(SELECT 1 FROM catalog_record_routes WHERE allow_owned_update) THEN
        RAISE EXCEPTION 'refusing to discard active owned update opt-ins';
    END IF;
END $$;
ALTER TABLE catalog_record_routes DROP CONSTRAINT owned_update_requires_lifecycle,
    DROP COLUMN allow_owned_update;
COMMIT;
