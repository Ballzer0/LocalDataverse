BEGIN;
-- Fixed read-only system catalog projections, never native record routes.
INSERT INTO catalog_tables(id,logical_name,schema_name,entity_set_name,primary_id,primary_name,ownership,logical_collection_name) VALUES
('e11d86aa-6284-4f2d-9000-000000000001','sdkmessage','SdkMessage','sdkmessages','sdkmessageid','name','OrganizationOwned','sdkmessages'),
('e11d86aa-6284-4f2d-9000-000000000002','sdkmessagefilter','SdkMessageFilter','sdkmessagefilters','sdkmessagefilterid','name','OrganizationOwned','sdkmessagefilters');
INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,is_primary_id) VALUES
('e11d86aa-6284-4f2d-9000-000000000011','e11d86aa-6284-4f2d-9000-000000000001','sdkmessageid','SdkMessageId','Uniqueidentifier',true),
('e11d86aa-6284-4f2d-9000-000000000012','e11d86aa-6284-4f2d-9000-000000000001','name','Name','String',false),
('e11d86aa-6284-4f2d-9000-000000000021','e11d86aa-6284-4f2d-9000-000000000002','sdkmessagefilterid','SdkMessageFilterId','Uniqueidentifier',true),
('e11d86aa-6284-4f2d-9000-000000000022','e11d86aa-6284-4f2d-9000-000000000002','name','Name','String',false),
('e11d86aa-6284-4f2d-9000-000000000023','e11d86aa-6284-4f2d-9000-000000000002','primaryobjecttypecode','PrimaryObjectTypeCode','EntityName',false),
('e11d86aa-6284-4f2d-9000-000000000024','e11d86aa-6284-4f2d-9000-000000000002','sdkmessageid','SdkMessageId','Lookup',false);
INSERT INTO catalog_lookup_targets VALUES('e11d86aa-6284-4f2d-9000-000000000024','Lookup','e11d86aa-6284-4f2d-9000-000000000001');
INSERT INTO catalog_one_to_many_relationships(id,schema_name,referencing_attribute_id,referenced_table_id,referenced_navigation,referencing_navigation)
VALUES('e11d86aa-6284-4f2d-9000-000000000031','sdkmessageid_sdkmessagefilter','e11d86aa-6284-4f2d-9000-000000000024','e11d86aa-6284-4f2d-9000-000000000001','sdkmessageid_sdkmessagefilter','sdkmessageid');
ALTER TABLE catalog_tables ADD CONSTRAINT sdk_message_discovery_identity CHECK (
    (id='e11d86aa-6284-4f2d-9000-000000000001' AND logical_name='sdkmessage' AND entity_set_name='sdkmessages' AND primary_id='sdkmessageid' AND primary_name='name' AND ownership='OrganizationOwned')
    OR (id<>'e11d86aa-6284-4f2d-9000-000000000001' AND logical_name<>'sdkmessage' AND entity_set_name<>'sdkmessages'));
ALTER TABLE catalog_tables ADD CONSTRAINT sdk_message_filter_discovery_identity CHECK (
    (id='e11d86aa-6284-4f2d-9000-000000000002' AND logical_name='sdkmessagefilter' AND entity_set_name='sdkmessagefilters' AND primary_id='sdkmessagefilterid' AND primary_name='name' AND ownership='OrganizationOwned')
    OR (id<>'e11d86aa-6284-4f2d-9000-000000000002' AND logical_name<>'sdkmessagefilter' AND entity_set_name<>'sdkmessagefilters'));
ALTER TABLE catalog_record_routes ADD CONSTRAINT sdk_discovery_not_record_routes CHECK (
    table_id NOT IN ('e11d86aa-6284-4f2d-9000-000000000001','e11d86aa-6284-4f2d-9000-000000000002'));
COMMIT;
