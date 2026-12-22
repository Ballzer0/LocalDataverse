BEGIN;
ALTER TABLE catalog_record_routes ADD COLUMN emit_version boolean NOT NULL DEFAULT false;

-- Attach only from an explicit schema migration. Each INSERT and UPDATE
-- receives a fresh opaque token, including changes outside the HTTP service.
CREATE FUNCTION record_data.refresh_record_version() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
    NEW._ldv_version := pg_catalog.gen_random_uuid();
    RETURN NEW;
END;
$$;
COMMIT;
