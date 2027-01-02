ALTER TABLE public.catalog_record_routes
    ADD COLUMN allow_create_multiple boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT create_multiple_requires_record_create
        CHECK (NOT allow_create_multiple OR allow_create OR allow_owned_create);
