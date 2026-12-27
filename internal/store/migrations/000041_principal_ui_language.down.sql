BEGIN;
LOCK TABLE principals IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM principals WHERE ui_language_id <> 1033) THEN
        RAISE EXCEPTION 'refusing to discard configured principal UI languages';
    END IF;
END $$;
ALTER TABLE principals DROP COLUMN ui_language_id;
COMMIT;
