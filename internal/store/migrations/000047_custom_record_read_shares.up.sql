BEGIN;
-- The runtime may only read migration/operator-managed sharing facts.
-- No API mutation or record deletion exists for these user-owned routes yet.
ALTER TABLE catalog_record_routes ADD CONSTRAINT custom_record_route_owned_identity UNIQUE (table_id, allow_owned_read);
CREATE TABLE custom_record_shares (
    table_id uuid NOT NULL,
    record_id uuid NOT NULL,
    grantee_id uuid NOT NULL,
    grantee_is_team boolean NOT NULL DEFAULT false,
    operation text NOT NULL CHECK (operation = 'read'),
    owned_read boolean NOT NULL DEFAULT true CHECK (owned_read),
    PRIMARY KEY(table_id, record_id, grantee_id, grantee_is_team, operation),
    FOREIGN KEY (table_id, owned_read) REFERENCES catalog_record_routes(table_id, allow_owned_read)
);
COMMIT;
