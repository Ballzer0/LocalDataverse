BEGIN;
-- Explicit, migration-owned opt-in to the fixed read-only team projection.
-- This does not grant runtime rights or allow generic public-table routes.
ALTER TABLE catalog_tables ADD COLUMN allow_team_directory_read boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT team_directory_identity CHECK (NOT allow_team_directory_read OR
        (logical_name='team' AND entity_set_name='teams' AND primary_id='teamid'
         AND primary_name='name' AND ownership='OrganizationOwned'));
COMMIT;
