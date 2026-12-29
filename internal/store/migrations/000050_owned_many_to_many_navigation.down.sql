BEGIN;
LOCK TABLE catalog_many_to_many_relationships IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM catalog_many_to_many_relationships WHERE allow_owned_read) THEN
        RAISE EXCEPTION 'refusing to discard active owned many-to-many read opt-ins';
    END IF;
END $$;
ALTER TABLE catalog_many_to_many_relationships
    DROP CONSTRAINT owned_many_to_many_read_requires_navigation,
    DROP COLUMN allow_owned_read;
COMMIT;
