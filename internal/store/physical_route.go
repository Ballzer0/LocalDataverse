package store

// Route registration is not sufficient if a relation is a view, partition,
// inheritance parent/child, or rewritten table. These audited expressions
// accept only trusted SQL aliases or parameters, never request names.
// Migrations must use isolated native record tables; arbitrary business
// trigger code and concurrent schema DDL remain operator trust boundaries.
func isolatedNativeTableSQL(alias string) string {
	return `(` + alias + `.relkind='r'
		AND NOT EXISTS(SELECT 1 FROM pg_catalog.pg_inherits i WHERE i.inhparent=` + alias + `.oid OR i.inhrelid=` + alias + `.oid)
		AND NOT EXISTS(SELECT 1 FROM pg_catalog.pg_rewrite rw WHERE rw.ev_class=` + alias + `.oid))`
}

func nativeGUIDPrimarySQL(alias, primary string) string {
	return `EXISTS(SELECT 1 FROM pg_catalog.pg_attribute pk
		JOIN pg_catalog.pg_constraint k ON k.conrelid=pk.attrelid
		AND k.contype='p' AND k.conkey=ARRAY[pk.attnum] AND k.convalidated AND NOT k.condeferrable
		WHERE pk.attrelid=` + alias + `.oid AND pk.attname=` + primary + `
		AND pk.atttypid='pg_catalog.uuid'::regtype AND pk.attnotnull
		AND NOT pk.attisdropped AND pk.attgenerated='')`
}

func nativeRecordTableSQL(relation, primary string) string {
	return `EXISTS(SELECT 1 FROM pg_catalog.pg_class physical JOIN pg_catalog.pg_namespace physical_ns ON physical_ns.oid=physical.relnamespace
		WHERE physical_ns.nspname='record_data' AND physical.relname=` + relation + `
		AND ` + isolatedNativeTableSQL("physical") + ` AND ` + nativeGUIDPrimarySQL("physical", primary) + `)`
}

func nativeBridgeTableSQL(relation string) string {
	return `EXISTS(SELECT 1 FROM pg_catalog.pg_class physical JOIN pg_catalog.pg_namespace physical_ns ON physical_ns.oid=physical.relnamespace
		WHERE physical_ns.nspname='record_data' AND physical.relname=` + relation + `
		AND ` + isolatedNativeTableSQL("physical") + `)`
}
