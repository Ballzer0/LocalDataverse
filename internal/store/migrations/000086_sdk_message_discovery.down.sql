BEGIN;
LOCK TABLE role_grants,role_field_grants,catalog_tables,catalog_attributes,catalog_record_routes,catalog_lookup_targets,catalog_one_to_many_relationships IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS(SELECT 1 FROM role_grants WHERE entity IN ('sdkmessages','sdkmessagefilters')) OR
       EXISTS(SELECT 1 FROM role_field_grants WHERE entity IN ('sdkmessages','sdkmessagefilters')) THEN
        RAISE EXCEPTION 'remove SDK discovery role and field grants before downgrade';
    END IF;
END;
$$;
DELETE FROM catalog_one_to_many_relationships WHERE id='e11d86aa-6284-4f2d-9000-000000000031';
DELETE FROM catalog_lookup_targets WHERE attribute_id='e11d86aa-6284-4f2d-9000-000000000024' AND target_table_id='e11d86aa-6284-4f2d-9000-000000000001';
DELETE FROM catalog_attributes WHERE id IN (
'e11d86aa-6284-4f2d-9000-000000000011','e11d86aa-6284-4f2d-9000-000000000012',
'e11d86aa-6284-4f2d-9000-000000000021','e11d86aa-6284-4f2d-9000-000000000022',
'e11d86aa-6284-4f2d-9000-000000000023','e11d86aa-6284-4f2d-9000-000000000024');
DELETE FROM catalog_tables WHERE id IN ('e11d86aa-6284-4f2d-9000-000000000001','e11d86aa-6284-4f2d-9000-000000000002');
ALTER TABLE catalog_record_routes DROP CONSTRAINT sdk_discovery_not_record_routes;
ALTER TABLE catalog_tables DROP CONSTRAINT sdk_message_filter_discovery_identity,DROP CONSTRAINT sdk_message_discovery_identity;
COMMIT;
