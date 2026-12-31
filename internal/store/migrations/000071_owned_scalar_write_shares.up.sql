BEGIN;
ALTER TABLE public.catalog_record_routes ADD COLUMN allow_owned_write_shares boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT owned_write_shares_requires_scalar_update CHECK (
        NOT allow_owned_write_shares OR
        (allow_owned_read AND allow_owned_lifecycle AND require_registered_teams
         AND allow_owned_update AND allow_owned_revoke_read)),
    ADD CONSTRAINT owned_write_shares_route_identity UNIQUE(table_id,allow_owned_write_shares);

-- Only tracked Write facts are supported. The nullable generated FK
-- member keeps legacy Read facts unchanged, but forbids Write shares
-- unless the corresponding migration-defined route is enabled.
ALTER TABLE public.custom_record_shares
    DROP CONSTRAINT custom_record_shares_operation_check,
    ADD CONSTRAINT custom_record_shares_operation_check CHECK (operation='read' OR (operation='write' AND lifecycle)),
    ADD COLUMN write_share_enabled boolean GENERATED ALWAYS AS
        (CASE WHEN operation='write' THEN true ELSE NULL END) STORED,
    ADD CONSTRAINT owned_write_share_route FOREIGN KEY(table_id,write_share_enabled)
        REFERENCES public.catalog_record_routes(table_id,allow_owned_write_shares);

-- The existing RevokeAccess capability now removes both modeled
-- rights for the exact recipient, not effective access from other
-- roles or shares. CREATE OR REPLACE preserves the existing ACL.
CREATE OR REPLACE FUNCTION ldv_internal.revoke_owned_read_share(target_table uuid, target_record uuid, target_generation uuid, recipient uuid, recipient_is_team boolean)
RETURNS boolean
LANGUAGE plpgsql
VOLATILE STRICT SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM public.catalog_record_routes r
        JOIN public.catalog_tables t ON t.id=r.table_id
        JOIN ldv_internal.custom_record_identities ri ON ri.table_id=r.table_id AND ri.relation_name=r.relation_name AND ri.primary_id=t.primary_id
        WHERE r.table_id=target_table AND t.ownership='UserOwned'
          AND r.allow_owned_revoke_read AND r.allow_owned_read AND r.allow_owned_lifecycle AND r.require_registered_teams
          AND ri.record_id=target_record AND ri.generation_id=target_generation
    ) THEN
        RETURN false;
    END IF;
    DELETE FROM public.custom_record_shares s
    WHERE s.table_id=target_table AND s.record_id=target_record
      AND s.grantee_id=recipient AND s.grantee_is_team=recipient_is_team
      AND s.operation IN ('read','write') AND s.lifecycle AND s.lifecycle_generation=target_generation;
    -- Identical response for an absent share, without revealing facts.
    RETURN true;
END;
$$;
COMMIT;
