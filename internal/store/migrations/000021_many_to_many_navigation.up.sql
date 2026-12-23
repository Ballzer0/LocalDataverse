ALTER TABLE catalog_many_to_many_relationships
    ADD COLUMN allow_record_navigation boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT many_to_many_navigation_sql_identifiers
        CHECK (NOT allow_record_navigation OR (
            length(intersect_entity_name) <= 63 AND
            length(entity1_intersect_attribute) <= 63 AND
            length(entity2_intersect_attribute) <= 63
        ));
