BEGIN;
-- The inherited Web API key is a wire alias, not a new policy identity
-- or a physical/table attribute. Existing directory shapes stay opt-in.
ALTER TABLE catalog_tables ADD COLUMN allow_principal_directory_key boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT principal_directory_key_only CHECK (
        NOT allow_principal_directory_key OR allow_user_directory_read OR allow_team_directory_read);
COMMIT;
