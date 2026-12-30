BEGIN;
-- An operator-provided display name is not an authentication claim or
-- a role assignment. Unknown names remain NULL, including old users.
ALTER TABLE public.principals ADD COLUMN directory_fullname text
    CHECK (directory_fullname IS NULL OR
        (length(btrim(directory_fullname)) >= 1 AND length(directory_fullname) <= 256));
ALTER TABLE catalog_tables ADD COLUMN allow_user_directory_read boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT user_directory_identity CHECK (NOT allow_user_directory_read OR
        (logical_name='systemuser' AND entity_set_name='systemusers' AND primary_id='systemuserid'
         AND primary_name='fullname' AND ownership='OrganizationOwned'));
COMMIT;
