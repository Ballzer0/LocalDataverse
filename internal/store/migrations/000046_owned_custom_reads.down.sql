BEGIN;
LOCK TABLE catalog_record_routes IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM catalog_record_routes WHERE allow_owned_read) THEN
        RAISE EXCEPTION 'refusing to discard active user-owned route opt-ins';
    END IF;
END $$;
ALTER TABLE catalog_record_routes DROP CONSTRAINT owned_read_only_route, DROP COLUMN allow_owned_read;
COMMIT;
