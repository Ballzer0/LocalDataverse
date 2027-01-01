ALTER TABLE public.catalog_one_to_many_relationships
    ADD COLUMN allow_owned_forward_write boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT owned_forward_write_requires_read_and_write
        CHECK (NOT allow_owned_forward_write OR (allow_owned_forward_read AND allow_reference_write AND allow_record_navigation));
