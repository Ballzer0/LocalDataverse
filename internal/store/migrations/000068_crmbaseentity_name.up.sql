BEGIN;
-- This is a keyless abstract EDM base, not a routable catalog table.
-- Fail migration on a conflicting existing logical name, never rename it.
ALTER TABLE public.catalog_tables ADD CONSTRAINT catalog_reserves_crmbaseentity
    CHECK (logical_name <> 'crmbaseentity');
COMMIT;
