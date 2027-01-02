ALTER TABLE public.catalog_one_to_many_relationships
    ADD COLUMN allow_owned_forward_replace boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT owned_forward_replace_requires_write
        CHECK (NOT allow_owned_forward_replace OR allow_owned_forward_write);
