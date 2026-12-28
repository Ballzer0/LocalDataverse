BEGIN;
LOCK TABLE catalog_one_to_many_relationships IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM catalog_one_to_many_relationships WHERE allow_owned_forward_read) THEN
        RAISE EXCEPTION 'refusing to discard active owned forward-read opt-ins';
    END IF;
END $$;
ALTER TABLE catalog_one_to_many_relationships
    DROP CONSTRAINT owned_forward_read_requires_forward_navigation,
    DROP COLUMN allow_owned_forward_read;
COMMIT;
