BEGIN;
INSERT INTO business_units(id) VALUES ('ab000001-0000-4000-8000-000000000001');
INSERT INTO principals(id,business_unit) VALUES
 ('ab000001-0000-4000-8000-000000000002','ab000001-0000-4000-8000-000000000001'),
 ('ab000001-0000-4000-8000-000000000003','ab000001-0000-4000-8000-000000000001');
INSERT INTO roles(id) VALUES ('scale-reader');
INSERT INTO principal_roles VALUES ('ab000001-0000-4000-8000-000000000003','systemadministrator');
INSERT INTO group_roles(group_id,role_id,business_unit) VALUES
 ('ab000001-0000-4000-8000-000000000004','scale-reader','ab000001-0000-4000-8000-000000000001');
DO $fixture$
DECLARE
 i integer;
 tid uuid;
 physical text;
 set_name text;
BEGIN
 FOR i IN 1..120 LOOP
   tid := ('ab000002-0000-4000-8000-'||lpad(i::text,12,'0'))::uuid;
   physical := 'scale_relation_'||i;
   set_name := 'scale_records_'||i;
   EXECUTE format('CREATE TABLE record_data.%I (id uuid PRIMARY KEY, title text NOT NULL, private text)',physical);
   -- Reuse a row ID across tables so routing to the wrong table returns
   -- distinguishable data, rather than simply returning no row.
   EXECUTE format('INSERT INTO record_data.%I VALUES($1,$2,$3)',physical)
     USING 'ab000003-0000-4000-8000-000000000001'::uuid,'row-'||i,'secured-'||i;
   INSERT INTO catalog_tables(id,logical_name,schema_name,entity_set_name,primary_id,primary_name,ownership,logical_collection_name)
     VALUES(tid,'scale_item_'||i,'ScaleItem'||i,set_name,'id','title','OrganizationOwned','scale_logical_'||i);
   INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,is_primary_id,is_secured)
     SELECT ('ab000004-0000-4000-8000-'||lpad((3*i+seq)::text,12,'0'))::uuid,tid,c,c,k,c='id',c='private'
     FROM (VALUES ('id','Uniqueidentifier',0),('title','String',1),('private','String',2)) v(c,k,seq);
   INSERT INTO catalog_record_routes(table_id,relation_name) VALUES(tid,physical);
   IF i % 2 = 0 THEN
     INSERT INTO role_grants VALUES('scale-reader',set_name,'read','global');
   END IF;
   IF i % 4 = 0 THEN
     INSERT INTO role_field_grants VALUES('scale-reader',set_name,'private','read');
   END IF;
 END LOOP;
END
$fixture$;
COMMIT;
