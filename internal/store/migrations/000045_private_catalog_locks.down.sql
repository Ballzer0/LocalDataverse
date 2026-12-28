BEGIN;
DROP FUNCTION ldv_internal.lock_active_principal(uuid);
DROP FUNCTION ldv_internal.lock_choice_options(uuid, integer[]);
-- Do not cascade into other operator-owned objects.
DROP SCHEMA ldv_internal;
COMMIT;
