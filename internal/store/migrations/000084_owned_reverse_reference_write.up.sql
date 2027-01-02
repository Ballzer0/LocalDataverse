ALTER TABLE public.catalog_one_to_many_relationships
    ADD COLUMN allow_owned_reverse_write boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT owned_reverse_write_requires_read_and_forward_replace
        CHECK (NOT allow_owned_reverse_write OR (allow_owned_reverse_read AND allow_reverse_reference_write AND allow_owned_forward_replace));
