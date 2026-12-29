BEGIN;
LOCK TABLE catalog_one_to_many_relationships IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM catalog_one_to_many_relationships WHERE allow_owned_reverse_read) THEN
        RAISE EXCEPTION 'refusing to discard active owned reverse-read opt-ins';
    END IF;
END $$;
ALTER TABLE catalog_one_to_many_relationships
    DROP CONSTRAINT owned_reverse_read_requires_reverse_navigation,
    DROP COLUMN allow_owned_reverse_read;
COMMIT;
