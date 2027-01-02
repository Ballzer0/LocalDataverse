ALTER TABLE public.catalog_record_routes
    ADD COLUMN allow_update_multiple boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT update_multiple_requires_record_update
        CHECK (NOT allow_update_multiple OR allow_update OR allow_owned_update);
