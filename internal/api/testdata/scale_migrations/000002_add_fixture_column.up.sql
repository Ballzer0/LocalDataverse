BEGIN;
ALTER TABLE record_data.scale_relation_120 ADD COLUMN note text;
INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type)
 SELECT 'ab000005-0000-4000-8000-000000000001',id,'note','Note','String'
 FROM catalog_tables WHERE logical_name='scale_item_120';
COMMIT;
