ALTER TABLE catalog_attributes
    ADD COLUMN allow_owned_lookup_property_read boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT owned_lookup_property_requires_lookup_property
        CHECK (NOT allow_owned_lookup_property_read OR allow_lookup_property_read);
