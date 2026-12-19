BEGIN;
DELETE FROM role_field_grants WHERE role_id='scale-reader';
DELETE FROM role_grants WHERE role_id='scale-reader';
DELETE FROM group_roles WHERE role_id='scale-reader';
DELETE FROM roles WHERE id='scale-reader';
DELETE FROM principal_roles WHERE principal_id='ab000001-0000-4000-8000-000000000003';
DELETE FROM principals WHERE business_unit='ab000001-0000-4000-8000-000000000001';
DELETE FROM business_units WHERE id='ab000001-0000-4000-8000-000000000001';
DELETE FROM catalog_record_routes WHERE table_id IN
  (SELECT id FROM catalog_tables WHERE left(logical_name,11)='scale_item_');
DELETE FROM catalog_attributes WHERE table_id IN
  (SELECT id FROM catalog_tables WHERE left(logical_name,11)='scale_item_');
DELETE FROM catalog_tables WHERE left(logical_name,11)='scale_item_';
DO $fixture$
DECLARE i integer;
BEGIN
 FOR i IN 1..120 LOOP
   EXECUTE format('DROP TABLE record_data.%I','scale_relation_'||i);
 END LOOP;
END
$fixture$;
COMMIT;
