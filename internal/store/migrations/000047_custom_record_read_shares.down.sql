BEGIN;
LOCK TABLE custom_record_shares IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM custom_record_shares) THEN
        RAISE EXCEPTION 'refusing to discard custom record shares';
    END IF;
END $$;
DROP TABLE custom_record_shares;
ALTER TABLE catalog_record_routes DROP CONSTRAINT custom_record_route_owned_identity;
COMMIT;
