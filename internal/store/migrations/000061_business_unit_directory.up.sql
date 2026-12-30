BEGIN;
-- Preserve all pre-existing unit identities and hierarchy. A name is
-- only an operator-provisioned display value, not a policy input.
ALTER TABLE public.business_units ADD COLUMN directory_name text
    CHECK (directory_name IS NULL OR
        (length(btrim(directory_name)) >= 1 AND length(directory_name) <= 160));

-- BusinessOwned is a platform-internal metadata value. Do not enable
-- arbitrary BusinessOwned custom record routes or silently rewrite
-- existing catalog-only targets.
ALTER TABLE catalog_tables DROP CONSTRAINT catalog_tables_ownership_check,
    ADD CONSTRAINT catalog_tables_ownership_check CHECK (
        ownership IN ('UserOwned','OrganizationOwned') OR
        (ownership='BusinessOwned' AND logical_name='businessunit'
         AND entity_set_name='businessunits' AND primary_id='businessunitid'
         AND primary_name='name')),
    ADD COLUMN allow_bu_directory_read boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT bu_directory_identity CHECK (NOT allow_bu_directory_read OR
        (logical_name='businessunit' AND entity_set_name='businessunits'
         AND primary_id='businessunitid' AND primary_name='name' AND ownership='BusinessOwned'));
COMMIT;
