BEGIN;
LOCK TABLE catalog_record_routes IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS(SELECT 1 FROM catalog_record_routes WHERE allow_owned_assign_team) THEN
        RAISE EXCEPTION 'refusing to discard active team assignment opt-ins';
    END IF;
END $$;
ALTER TABLE catalog_record_routes DROP CONSTRAINT owned_assign_team_requires_tracked_update,
    DROP COLUMN allow_owned_assign_team;
DROP FUNCTION ldv_internal.lock_active_group_team(uuid);
COMMIT;
