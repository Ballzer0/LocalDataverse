package store

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
	"github.com/Ballzer0/LocalDataverse/internal/temporal"
)

var _ records.CustomReader = (*Store)(nil)
var _ records.ReadModel = (*Store)(nil)
var _ records.CustomDeleter = (*Store)(nil)

// Keep member classification and navigation collision rejection in sync.
const customScalarKindsSQL = "('String','Uniqueidentifier','Boolean','Integer','Picklist','Memo','BigInt','Decimal','Double','DateTime','Money')"

var recordIdentifier = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)

type customColumn struct {
	name, kind       string
	secured, primary bool
	ownedLookup      bool // separate owned lookup opt-in, read-only key addressing
}

func (s *Store) CustomRecord(ctx context.Context, p security.Principal, entitySet, id string, selected map[string]bool) (records.Record, error) {
	if id == "" {
		return records.Record{}, records.ErrNotFound
	}
	page, err := s.readCustomRecords(ctx, p, entitySet, id, selected, records.PageRequest{})
	if err != nil {
		return records.Record{}, err
	}
	return page.Rows[0], nil
}

func (s *Store) CustomRecords(ctx context.Context, p security.Principal, entitySet string, selected map[string]bool, request records.PageRequest) (records.RecordPage, error) {
	if !validCustomPage(request) {
		return records.RecordPage{}, records.ErrListLimit
	}
	return s.readCustomRecords(ctx, p, entitySet, "", selected, request)
}

func validCustomPage(request records.PageRequest) bool {
	return request.Top >= -1 && request.Top <= records.MaxCustomTop &&
		(request.Top < 0 || request.After == "") &&
		(request.Top >= 0 || (request.PageSize >= 1 && request.PageSize <= records.MaxCustomTop))
}

// relatedConstraint is constructed only after resolving and authorizing the
// relationship, never from a request's filter or column names.
type relatedConstraint struct {
	column, parentID                   string
	bridge, bridgeSource, bridgeTarget string
	ownedScope                         bool // only an explicitly authorized scoped collection
}

func (c relatedConstraint) predicate(primary string, param int) string {
	bound := fmt.Sprintf("$%d::uuid", param)
	if c.bridge == "" {
		return pgx.Identifier{customRecordSource, c.column}.Sanitize() + "=" + bound
	}
	// EXISTS scopes the authorized target rows without exposing intersect
	// data or duplicating records even if a bridge has duplicate edges.
	return "EXISTS(SELECT 1 FROM " + pgx.Identifier{"record_data", c.bridge}.Sanitize() +
		" AS bridge_row WHERE " + pgx.Identifier{"bridge_row", c.bridgeSource}.Sanitize() + "=" + bound +
		" AND " + pgx.Identifier{"bridge_row", c.bridgeTarget}.Sanitize() + "=" + pgx.Identifier{customRecordSource, primary}.Sanitize() + ")"
}

func (s *Store) readCustomRecords(ctx context.Context, p security.Principal, entitySet, id string, selected map[string]bool, request records.PageRequest) (records.RecordPage, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return records.RecordPage{}, err
	}
	defer tx.Rollback(ctx)
	route, directory, err := loadDirectory(ctx, tx, p, entitySet)
	if err == nil && !directory {
		route, err = loadCustomRouteMode(ctx, tx, p, entitySet, "read", true)
	}
	if err != nil {
		return records.RecordPage{}, err
	}
	page, err := readCustomRoute(ctx, tx, p, route, entitySet, id, selected, request, nil)
	if err != nil {
		return records.RecordPage{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return records.RecordPage{}, err
	}
	return page, nil
}

// The expression expects the trusted catalog attribute alias a.
const scalarPhysicalColumnSQL = `a.attribute_type NOT IN ('Boolean','Integer','Picklist','Memo','BigInt','Decimal','Double','DateTime') OR (a.attribute_type='DateTime' AND a.datetime_behavior IS NULL) OR EXISTS (
            SELECT 1 FROM catalog_record_routes r
            JOIN pg_catalog.pg_namespace n ON n.nspname='record_data'
            JOIN pg_catalog.pg_class c ON c.relnamespace=n.oid AND c.relname=r.relation_name
            JOIN pg_catalog.pg_attribute col ON col.attrelid=c.oid
            WHERE r.table_id=a.table_id AND col.attname=a.logical_name
                AND (CASE a.attribute_type
                    WHEN 'Memo' THEN col.atttypid IN ('pg_catalog.text'::regtype,'pg_catalog.varchar'::regtype)
                    WHEN 'Boolean' THEN col.atttypid='pg_catalog.bool'::regtype
                    WHEN 'DateTime' THEN CASE a.datetime_behavior
                        WHEN 'DateOnly' THEN col.atttypid='pg_catalog.date'::regtype
                        WHEN 'UserLocal' THEN col.atttypid='pg_catalog.timestamptz'::regtype
                        WHEN 'TimeZoneIndependent' THEN col.atttypid='pg_catalog.timestamp'::regtype
                        ELSE false END
                    WHEN 'Double' THEN col.atttypid='pg_catalog.float8'::regtype
                    WHEN 'Decimal' THEN col.atttypid='pg_catalog.numeric'::regtype
                    WHEN 'BigInt' THEN col.atttypid='pg_catalog.int8'::regtype
                    WHEN 'Integer' THEN col.atttypid='pg_catalog.int4'::regtype
                    WHEN 'Picklist' THEN col.atttypid='pg_catalog.int4'::regtype
                    ELSE false
                END) AND col.attnum>0 AND NOT col.attisdropped
        )`

func loadCustomColumns(ctx context.Context, tx pgx.Tx, tableID string) ([]customColumn, error) {
	rows, err := tx.Query(ctx, `SELECT a.logical_name,CASE WHEN a.allow_ownership_property_read THEN 'OwnershipValue' WHEN a.allow_multiselect_read THEN 'MultiSelect' WHEN a.allow_lookup_property_read THEN 'LookupValue' WHEN a.attribute_type='DateTime' THEN COALESCE(a.datetime_behavior,'DateTime') ELSE a.attribute_type END,a.is_secured,a.is_primary_id,a.allow_owned_lookup_property_read,
        CASE WHEN a.allow_ownership_property_read THEN `+ownershipPropertyValidSQL+` WHEN a.allow_multiselect_read THEN `+multiSelectReadValidSQL+` WHEN a.allow_lookup_property_read THEN `+lookupPropertyValidSQL+` ELSE `+scalarPhysicalColumnSQL+` END, a.attribute_type <> 'Picklist' OR `+choiceDefinitionSQL+` IS NOT NULL
        FROM catalog_attributes a WHERE a.table_id=$1::uuid ORDER BY a.logical_name`, tableID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (c customColumn, e error) {
		var physicalTypeMatches, choiceDefined bool
		e = r.Scan(&c.name, &c.kind, &c.secured, &c.primary, &c.ownedLookup, &physicalTypeMatches, &choiceDefined)
		if e == nil && !physicalTypeMatches {
			e = fmt.Errorf("custom scalar attribute does not match its physical PostgreSQL type")
		} else if e == nil && !choiceDefined {
			e = fmt.Errorf("custom Picklist attribute lacks a local or global choice definition")
		}
		return
	})
}

func readCustomRoute(ctx context.Context, tx pgx.Tx, p security.Principal, route customRoute, entitySet, id string, selected map[string]bool, request records.PageRequest, related *relatedConstraint) (records.RecordPage, error) {
	return readCustomRouteByKey(ctx, tx, p, route, entitySet, id, nil, selected, request, related)
}

func readCustomRouteByKey(ctx context.Context, tx pgx.Tx, p security.Principal, route customRoute, entitySet, id string, alternate *resolvedAlternateKey, selected map[string]bool, request records.PageRequest, related *relatedConstraint) (records.RecordPage, error) {
	if id != "" && alternate != nil {
		return records.RecordPage{}, records.ErrInvalidAlternateKey
	}
	if related != nil && (id != "" || alternate != nil || (route.ownedRead && !related.ownedScope)) {
		return records.RecordPage{}, records.ErrNotFound
	}
	relation, primary := route.relation, route.primary
	columns, err := readRouteColumns(ctx, tx, route)
	if err != nil {
		return records.RecordPage{}, err
	}
	projected, projection, err := customProjection(p, entitySet, primary, columns, selected)
	if err != nil {
		return records.RecordPage{}, err
	}
	// A row token cannot reflect changes in field security. Even when
	// authorized now, a selected secured field can change visibility without
	// updating this row. Always return the current projection for such reads.
	versionSufficient := route.versioned
	for _, c := range columns {
		if (c.secured || c.kind == "LookupValue" || c.isOwnershipProperty()) && (selected == nil || selected[c.wireName()]) {
			versionSufficient = false
			break
		}
	}
	// The relation and every column come exclusively from the migration-owned
	// catalog, are checked and quoted, and are independent of request input.
	keyColumn := pgx.Identifier{primary}.Sanitize()
	from := " FROM " + pgx.Identifier{"record_data", relation}.Sanitize() + " AS " + customRecordSource
	if route.directory.enabled() {
		from = route.directory.source
	}
	if route.versioned {
		projection = append(projection, pgx.Identifier{customRecordSource, "_ldv_version"}.Sanitize()+"::text")
	}
	options := records.RequestedAnnotations(ctx)
	ownerDiscriminator := projectedOwnerDiscriminator(projected, options)
	if ownerDiscriminator {
		projection = append(projection, "CASE WHEN "+pgx.Identifier{customRecordSource, "_ldv_owner_id"}.Sanitize()+" IS NOT NULL THEN 'systemuser' ELSE 'team' END")
	}
	q := "SELECT " + strings.Join(projection, ",")
	var count *int
	var rows pgx.Rows
	if id != "" || alternate != nil {
		// Resolve the address and enforce the same row scope in one SQL
		// statement. Never resolve an owned alternate key to an unscoped
		// GUID, even as an intermediate step.
		args := []any{id}
		where := keyColumn + "=$1::uuid"
		if alternate != nil {
			args = append([]any(nil), alternate.args...)
			where = alternate.predicate
		}
		if route.ownedRead {
			where = "(" + where + ") AND " + ownedReadPredicate(p, entitySet, route, &args)
		}
		rows, err = tx.Query(ctx, q+from+" WHERE "+where+" LIMIT 2", args...)
	} else {
		limit := request.Top
		if request.Top < 0 {
			limit = request.PageSize + 1
		}
		var args []any
		var where string
		if filter := request.Filter; filter != nil {
			condition, params, err := compileCustomFilter(p, entitySet, columns, filter)
			if err != nil {
				return records.RecordPage{}, err
			}
			where, args = " WHERE "+condition, params
		}
		if route.ownedRead {
			predicate := ownedReadPredicate(p, entitySet, route, &args)
			if where == "" {
				where = " WHERE " + predicate
			} else {
				where = " WHERE (" + strings.TrimPrefix(where, " WHERE ") + ") AND " + predicate
			}
		}
		if related != nil {
			op := " WHERE "
			if where != "" {
				op = " AND "
				where = " WHERE (" + strings.TrimPrefix(where, " WHERE ") + ")"
			}
			args = append(args, related.parentID)
			where += op + related.predicate(primary, len(args))
		}
		order, orderErr := authorizeCustomOrder(p, entitySet, primary, columns, request.Order)
		if orderErr != nil {
			return records.RecordPage{}, orderErr
		}
		if request.Count {
			// Count the same authorized/filter-matching set in this page's
			// snapshot, not just the remaining rows after a continuation.
			const countCap = 5000
			var n int
			countQuery := "SELECT count(*) FROM (SELECT 1" + from + where + fmt.Sprintf(" LIMIT %d) AS matched", countCap)
			if err := tx.QueryRow(ctx, countQuery, args...).Scan(&n); err != nil {
				return records.RecordPage{}, err
			}
			count = &n
		}
		if limit == 0 {
			return records.RecordPage{Rows: []records.Record{}, Count: count}, nil
		}
		if request.After != "" {
			if (route.ownedRead || (related != nil && related.ownedScope)) && order.terms[0].column == order.key {
				// Key-only order normally needs no sort-field anchor. Owned
				// scopes also require the anchor to remain visible after
				// authorization or relationship membership changes.
				var exists bool
				anchorArgs := append(append([]any(nil), args...), request.After)
				if err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1"+from+where+" AND "+keyColumn+fmt.Sprintf("=$%d::uuid)", len(anchorArgs)), anchorArgs...).Scan(&exists); err != nil {
					return records.RecordPage{}, err
				}
				if !exists {
					return records.RecordPage{}, records.ErrInvalidContinuation
				}
			}
			where, args, err = order.after(ctx, tx, from, where, args, request.After)
			if err != nil {
				return records.RecordPage{}, err
			}
		}
		args = append(args, limit)
		rows, err = tx.Query(ctx, q+from+where+" ORDER BY "+order.sql()+fmt.Sprintf(" LIMIT $%d", len(args)), args...)
	}
	if err != nil {
		return records.RecordPage{}, err
	}
	// Retain the private discriminator only for rows decoded from this
	// result, never in the response when logical-name annotation is absent.
	var ownerTypes []string
	decode := func(r pgx.CollectableRow) (records.Record, error) {
		cells := make([]customReadCell, len(projected))
		dest := make([]any, len(projected))
		for i, column := range projected {
			dest[i] = cells[i].destination(column.kind)
		}
		var version string
		if route.versioned {
			dest = append(dest, &version)
		}
		var ownerType string
		if ownerDiscriminator {
			dest = append(dest, &ownerType)
		}
		if err := r.Scan(dest...); err != nil {
			return records.Record{}, err
		}
		if route.versioned && !validCustomGUID(version) {
			return records.Record{}, fmt.Errorf("invalid custom record version")
		}
		out := make(map[string]records.Scalar, len(projected))
		for i, column := range projected {
			value, err := cells[i].value()
			if err != nil {
				return records.Record{}, err
			}
			out[column.wireName()] = value
		}
		record := records.Record{Values: out, Version: version, VersionSufficient: version != "" && versionSufficient}
		if options.Formatted && ownerDiscriminator {
			ownerTypes = append(ownerTypes, ownerType)
		}
		if options.LookupLogicalName {
			addOwnershipLookupIdentities(&record, projected, ownerType)
		}
		return record, nil
	}
	var result []records.Record
	if id != "" || alternate != nil {
		var row records.Record
		row, err = pgx.CollectExactlyOneRow(rows, decode)
		if errors.Is(err, pgx.ErrNoRows) {
			return records.RecordPage{}, records.ErrNotFound
		}
		result = []records.Record{row}
	} else {
		result, err = pgx.CollectRows(rows, decode)
	}
	if err != nil {
		return records.RecordPage{}, err
	}
	if result == nil {
		result = []records.Record{}
	}
	page := records.RecordPage{Rows: result, Count: count}
	if id == "" && alternate == nil && request.Top < 0 && len(result) > request.PageSize {
		page.Rows = result[:request.PageSize]
		last, ok := page.Rows[request.PageSize-1].Values[primary].Text()
		if !ok || !validCustomGUID(last) {
			return records.RecordPage{}, fmt.Errorf("invalid custom cursor key")
		}
		page.NextAfter = last
	}
	if options.Formatted && !route.directory.enabled() {
		if err := addOwnershipFormattedValues(ctx, tx, p, projected, page.Rows, ownerTypes); err != nil {
			return records.RecordPage{}, err
		}
		if err := addChoiceFormattedValues(ctx, tx, route.tableID, p.UILanguageID, projected, page.Rows); err != nil {
			return records.RecordPage{}, err
		}
	}
	if options.AssociatedNavigation {
		if err := addOwnershipNavigationAnnotations(ctx, tx, route, projected, page.Rows); err != nil {
			return records.RecordPage{}, err
		}
	}
	if !route.directory.enabled() && (options.Formatted || options.LookupRequested()) {
		if err := addLookupAnnotations(ctx, tx, p, route, projected, page.Rows, options); err != nil {
			return records.RecordPage{}, err
		}
	}
	return page, nil
}

type customRoute struct {
	tableID, relation, primary                                                             string
	versioned                                                                              bool
	directory                                                                              directorySpec
	ownedRead, ownedLifecycle, registeredTeams                                             bool
	assignUser, assignTeam                                                                 bool
	grantUserRead, grantTeamRead, revokeRead, modifyShare, inspectShares, inspectPrincipal bool
	writeShares, grantWrite, deleteShares, grantDelete, assignShares, grantAssign          bool
	appendShares, appendToShares, grantAppend, grantAppendTo                               bool
}

func loadCustomRoute(ctx context.Context, tx pgx.Tx, p security.Principal, entitySet, op string) (customRoute, error) {
	return loadCustomRouteMode(ctx, tx, p, entitySet, op, false)
}

// Only audited reads and separately opted-in direct owned mutations may
// request owned scope. Other mutation paths use the organization-owned
// loader and cannot inherit the direct mutation opt-ins.
func loadCustomRouteMode(ctx context.Context, tx pgx.Tx, p security.Principal, entitySet, op string, allowOwnedDirect bool) (customRoute, error) {
	var route customRoute
	var ownership string
	var allowDelete, allowUpdate, allowCreate, allowOwnedDelete, allowOwnedUpdate, allowOwnedCreate, allowOwnedVersion bool
	err := tx.QueryRow(ctx, `SELECT t.id::text,r.relation_name,t.primary_id,t.ownership,r.allow_delete,r.allow_update,r.allow_create,r.emit_version,r.allow_owned_read,r.allow_owned_lifecycle,r.allow_owned_delete,r.allow_owned_update,r.allow_owned_create,r.allow_owned_version,r.require_registered_teams,
		r.allow_owned_assign_user,r.allow_owned_assign_team,r.allow_owned_grant_user_read,r.allow_owned_grant_team_read,r.allow_owned_revoke_read,
		r.allow_owned_write_shares,r.allow_owned_grant_write,r.allow_owned_modify_share,r.allow_owned_delete_shares,r.allow_owned_grant_delete,r.allow_owned_inspect_shares,r.allow_owned_inspect_principal,r.allow_owned_assign_shares,r.allow_owned_grant_assign,r.allow_owned_append_shares,r.allow_owned_appendto_shares,r.allow_owned_grant_append,r.allow_owned_grant_appendto
		FROM catalog_record_routes r JOIN catalog_tables t ON t.id=r.table_id
		WHERE t.entity_set_name=$1 AND NOT t.allow_team_directory_read AND NOT t.allow_user_directory_read AND NOT t.allow_bu_directory_read`, entitySet).Scan(&route.tableID, &route.relation, &route.primary, &ownership, &allowDelete, &allowUpdate, &allowCreate, &route.versioned, &route.ownedRead, &route.ownedLifecycle, &allowOwnedDelete, &allowOwnedUpdate, &allowOwnedCreate, &allowOwnedVersion, &route.registeredTeams,
		&route.assignUser, &route.assignTeam, &route.grantUserRead, &route.grantTeamRead, &route.revokeRead,
		&route.writeShares, &route.grantWrite, &route.modifyShare, &route.deleteShares, &route.grantDelete, &route.inspectShares, &route.inspectPrincipal, &route.assignShares, &route.grantAssign, &route.appendShares, &route.appendToShares, &route.grantAppend, &route.grantAppendTo)
	if errors.Is(err, pgx.ErrNoRows) {
		return customRoute{}, records.ErrNotFound
	}
	if err != nil {
		return customRoute{}, err
	}
	enabled := op == "read" || (op == "delete" && allowDelete) || (op == "write" && allowUpdate) || (op == "create" && allowCreate)
	if route.ownedRead {
		ownedEnabled := op == "read" || (op == "delete" && allowOwnedDelete && route.ownedLifecycle) || (op == "write" && allowOwnedUpdate && route.ownedLifecycle) || (op == "create" && allowOwnedCreate && route.ownedLifecycle)
		if ownership != "UserOwned" || !allowOwnedDirect || !ownedEnabled || allowDelete || allowUpdate || allowCreate || route.versioned {
			return customRoute{}, records.ErrNotFound
		}
		route.versioned = allowOwnedVersion
		if !security.HasPrivilege(p, entitySet, op) {
			return customRoute{}, records.ErrForbidden
		}
	} else {
		if ownership != "OrganizationOwned" || !enabled {
			return customRoute{}, records.ErrNotFound
		}
		if !security.Can(p, entitySet, op, security.Record{OrganizationOwned: true}) {
			return customRoute{}, records.ErrForbidden
		}
	}
	if !recordIdentifier.MatchString(route.relation) || !recordIdentifier.MatchString(route.primary) {
		return customRoute{}, fmt.Errorf("invalid custom record route")
	}
	if !route.ownedRead {
		var valid bool
		if err := tx.QueryRow(ctx, "SELECT "+nativeRecordTableSQL("$1", "$2"), route.relation, route.primary).Scan(&valid); err != nil {
			return customRoute{}, err
		}
		if !valid {
			return customRoute{}, fmt.Errorf("custom route lacks an isolated native table and immediate UUID primary key")
		}
	}
	if route.ownedRead {
		var valid bool
		if err = tx.QueryRow(ctx, "SELECT "+ownedReadConfigurationSQL("$1", "$2"), route.relation, route.primary).Scan(&valid); err != nil {
			return customRoute{}, err
		}
		if !valid {
			return customRoute{}, fmt.Errorf("user-owned custom route lacks valid private ownership or lifecycle configuration")
		}
		if op == "create" {
			if err = tx.QueryRow(ctx, "SELECT "+ownedCreateConfigurationSQL("$1"), route.relation).Scan(&valid); err != nil {
				return customRoute{}, err
			}
			if !valid {
				return customRoute{}, fmt.Errorf("owned create configuration could assign unauthorized relationship data")
			}
		}
		if op == "write" {
			if err = tx.QueryRow(ctx, "SELECT "+ownedUpdateConfigurationSQL("$1"), route.relation).Scan(&valid); err != nil {
				return customRoute{}, err
			}
			if !valid {
				return customRoute{}, fmt.Errorf("owned update configuration could affect records outside its scalar fields")
			}
		}
		if op == "delete" {
			if err = tx.QueryRow(ctx, "SELECT "+ownedDeleteConfigurationSQL("$1"), route.relation).Scan(&valid); err != nil {
				return customRoute{}, err
			}
			if !valid {
				return customRoute{}, fmt.Errorf("owned delete configuration could affect records outside the authorized row")
			}
		}
	}
	if op == "write" {
		if err := validateRecordEffectsOnOwnedRoutes(ctx, tx, "record_data", route.relation, false); err != nil {
			return customRoute{}, err
		}
	}
	if route.versioned && !route.ownedRead {
		if err := validateVersionedRoute(ctx, tx, route); err != nil {
			return customRoute{}, err
		}
	}
	return route, nil
}

// A migration must install both the private UUID column and the exact
// enabled row trigger before advertising a versioned route. Fail closed
// if these disagree. Permissions and route identity were checked first.
func validateVersionedRoute(ctx context.Context, tx pgx.Tx, route customRoute) error {
	var valid bool
	err := tx.QueryRow(ctx, "SELECT "+versionConfigurationSQL("$1"), route.relation).Scan(&valid)
	if err != nil {
		return err
	}
	if !valid {
		return fmt.Errorf("versioned custom route lacks its private version column or trigger")
	}
	return nil
}

// Shared predicate for record execution and metadata discovery. relationExpr
// must be a trusted SQL expression (the bound parameter or catalog column),
// never a request value.
func versionConfigurationSQL(relationExpr string) string {
	return `EXISTS (
		SELECT 1 FROM pg_catalog.pg_class c
		JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
		JOIN pg_catalog.pg_attribute a ON a.attrelid=c.oid
		JOIN pg_catalog.pg_trigger t ON t.tgrelid=c.oid
		WHERE n.nspname='record_data' AND c.relname=` + relationExpr + `
		AND a.attname='_ldv_version' AND a.atttypid='pg_catalog.uuid'::regtype
		AND a.attnotnull AND NOT a.attisdropped AND a.attgenerated=''
		AND t.tgfoid=pg_catalog.to_regprocedure('record_data.refresh_record_version()')
		AND t.tgtype=23 AND t.tgenabled IN ('O','A')
		AND NOT t.tgisinternal AND t.tgattr::text='' AND t.tgnargs=0 AND t.tgqual IS NULL
	)`
}

func (s *Store) DeleteCustomRecord(ctx context.Context, p security.Principal, entitySet, id string, version *string) error {
	return s.retryCustomDelete(ctx, p, entitySet, id, nil, version)
}

func (s *Store) DeleteCustomRecordByAlternateKey(ctx context.Context, p security.Principal, entitySet string, key records.AlternateKey, version *string) error {
	if len(key) == 0 {
		return records.ErrInvalidAlternateKey
	}
	return s.retryCustomDelete(ctx, p, entitySet, "", key, version)
}

func (s *Store) retryCustomDelete(ctx context.Context, p security.Principal, entitySet, id string, alternate records.AlternateKey, version *string) error {
	for attempt := 0; ; attempt++ {
		err := s.deleteCustomRecord(ctx, p, entitySet, id, alternate, version)
		if (version == nil && alternate == nil) || attempt == 2 || ctx.Err() != nil || !customSerializationFailure(err) {
			return err
		}
	}
}

func (s *Store) deleteCustomRecord(ctx context.Context, p security.Principal, entitySet, id string, alternate records.AlternateKey, version *string) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := deleteCustomRecordInTx(ctx, tx, p, entitySet, id, alternate, version); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func deleteCustomRecordInTx(ctx context.Context, tx pgx.Tx, p security.Principal, entitySet, id string, alternate records.AlternateKey, version *string) error {
	if id == "" && alternate == nil {
		return records.ErrNotFound
	}
	route, err := loadCustomRouteMode(ctx, tx, p, entitySet, "delete", true)
	if err != nil {
		return err
	}
	if err := validateCustomPrimary(ctx, tx, route); err != nil {
		return err
	}
	if route.ownedRead {
		if version != nil && !route.versioned {
			return records.ErrVersionUnsupported
		}
		return deleteOwnedRecord(ctx, tx, p, route, entitySet, id, alternate, version)
	}
	if err := validateRecordEffectsOnOwnedRoutes(ctx, tx, "record_data", route.relation, true); err != nil {
		return err
	}
	if alternate != nil {
		resolved, err := resolveExistingMutationKey(ctx, tx, p, route, entitySet, alternate, version)
		if err != nil {
			return err
		}
		id, err = lockResolvedAlternateRecord(ctx, tx, route, resolved)
		if err != nil {
			return err
		}
	}
	if err := requireCustomVersion(ctx, tx, route, id, version); err != nil {
		return err
	}
	relation := pgx.Identifier{"record_data", route.relation}.Sanitize()
	column := pgx.Identifier{route.primary}.Sanitize()
	tag, err := tx.Exec(ctx, "DELETE FROM "+relation+" WHERE "+column+"=$1::uuid", id)
	if err != nil {
		return err
	}
	switch tag.RowsAffected() {
	case 0:
		return records.ErrNotFound
	case 1:
		return nil
	default:
		return fmt.Errorf("custom record deletion did not affect exactly one row")
	}
}

// Check only after the operation and all supplied fields are authorized.
// Hold the row lock until the mutation commits; concurrent changes invalidate
// the repeatable-read snapshot and are retried from the permission checks.
func requireCustomVersion(ctx context.Context, tx pgx.Tx, route customRoute, id string, version *string) error {
	if version == nil {
		return nil
	}
	if !route.versioned {
		return records.ErrVersionUnsupported
	}
	relation := pgx.Identifier{"record_data", route.relation}.Sanitize()
	column := pgx.Identifier{route.primary}.Sanitize()
	var current string
	err := tx.QueryRow(ctx, "SELECT _ldv_version::text FROM "+relation+" WHERE "+column+"=$1::uuid FOR UPDATE", id).Scan(&current)
	if errors.Is(err, pgx.ErrNoRows) {
		return records.ErrNotFound
	}
	if err != nil {
		return err
	}
	if current != *version {
		return records.ErrVersionMismatch
	}
	return nil
}

func customProjection(p security.Principal, entitySet, primary string, columns []customColumn, selected map[string]bool) ([]customColumn, []string, error) {
	available := make(map[string]bool, len(columns))
	var projected []customColumn
	var projection []string
	primaryFound := false
	for _, c := range columns {
		if !supportedCustomColumn(c) {
			continue
		}
		available[c.wireName()] = true
		if c.name == primary {
			primaryFound = c.validPrimary()
		} else if selected != nil && !selected[c.wireName()] {
			continue
		}
		if security.CanField(p, entitySet, c.name, "read", c.secured) {
			projected = append(projected, c)
			expr := c.valueSQL()
			if c.kind == "MultiSelect" {
				// Bound the transfer for malformed operator-supplied arrays;
				// the null-element sentinel is rejected by the typed decoder.
				expr = fmt.Sprintf("CASE WHEN cardinality(%s)>%d THEN ARRAY[NULL]::integer[] ELSE %s END", expr, records.MaxMultiSelectValues, expr)
			} else if c.kind != "Boolean" && c.kind != "Integer" && c.kind != "Picklist" && c.kind != "BigInt" && c.kind != "Double" && !isTemporalColumn(c) {
				expr += "::text"
			}
			projection = append(projection, expr)
		}
	}
	if !primaryFound {
		return nil, nil, fmt.Errorf("custom route requires an unsecured UUID primary key")
	}
	for name := range selected {
		if !available[name] {
			return nil, nil, records.ErrInvalidProjection
		}
	}
	return projected, projection, nil
}

func isTextColumn(c customColumn) bool { return c.kind == "String" || c.kind == "Memo" }

func isTemporalColumn(c customColumn) bool {
	return c.kind == temporal.DateOnly || c.kind == temporal.UserLocal || c.kind == temporal.TimeZoneIndependent
}

func supportedCustomColumn(c customColumn) bool {
	return recordIdentifier.MatchString(c.name) && (isTextColumn(c) || c.kind == "Uniqueidentifier" || c.kind == "LookupValue" || c.isOwnershipProperty() || c.kind == "Boolean" || c.kind == "Integer" || c.kind == "Picklist" || c.kind == "MultiSelect" || c.kind == "BigInt" || c.kind == "Decimal" || c.kind == "Double" || isTemporalColumn(c))
}

func (c customColumn) validPrimary() bool {
	return supportedCustomColumn(c) && c.kind == "Uniqueidentifier" && c.primary && !c.secured
}

func (s *Store) CustomReadSets(ctx context.Context) ([]records.ReadSet, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	out, err := nativeReadSets(ctx, tx, "")
	if err != nil {
		return nil, err
	}
	if len(out) != 0 {
		if err := addLookupBindings(ctx, tx, out); err != nil {
			return nil, err
		}
	}
	out, err = appendDirectoryReadSets(ctx, tx, out)
	if err != nil {
		return nil, err
	}
	if err := addOwnershipNavigationBindings(ctx, tx, out); err != nil {
		return nil, err
	}
	out, err = appendSDKDiscoveryReadSets(ctx, tx, out)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return out, nil
}

// Native record shape and current write capability share the same
// migration catalog and physical eligibility checks as CSDL. The SDK
// message-filter projection consumes this without a separate policy model.
func nativeReadSets(ctx context.Context, tx pgx.Tx, logicalFilter string) ([]records.ReadSet, error) {
	rows, err := tx.Query(ctx, recordEffectCTEs+`, read_routes AS MATERIALIZED (
		SELECT r.*,(r.allow_delete AND `+safeRecordEffectRootSQL("'record_data'", "r.relation_name", true)+`) OR
		(r.allow_owned_delete AND `+ownedDeleteConfigurationSQL("r.relation_name")+`) AS readable_delete,
		((r.allow_update AND `+safeRecordEffectRootSQL("'record_data'", "r.relation_name", false)+`) OR
		(r.allow_owned_update AND `+ownedUpdateConfigurationSQL("r.relation_name")+`)) AS readable_update,
		(r.allow_create OR (r.allow_owned_create AND `+ownedCreateConfigurationSQL("r.relation_name")+`)) AS readable_create
		FROM catalog_record_routes r JOIN catalog_tables t ON t.id=r.table_id
		WHERE ($1='' OR t.logical_name=$1) AND NOT t.allow_team_directory_read AND NOT t.allow_user_directory_read AND NOT t.allow_bu_directory_read AND ((t.ownership='OrganizationOwned' AND NOT r.allow_owned_read AND `+nativeRecordTableSQL("r.relation_name", "t.primary_id")+`)
			OR (t.ownership='UserOwned' AND r.allow_owned_read AND `+ownedReadConfigurationSQL("r.relation_name", "t.primary_id")+`))
	)
	SELECT t.id::text,t.entity_set_name,t.logical_name,t.primary_id,r.readable_delete,r.readable_update,r.readable_create,(r.allow_update_multiple AND r.readable_update),(r.allow_create_multiple AND r.readable_create),
		COALESCE(a.logical_name,''),COALESCE(CASE WHEN a.allow_ownership_property_read AND `+ownershipPropertyValidSQL+` THEN 'OwnershipValue' WHEN a.allow_multiselect_read AND `+multiSelectReadValidSQL+` THEN 'MultiSelect' WHEN a.allow_lookup_property_read AND `+lookupPropertyValidSQL+` THEN 'LookupValue' WHEN a.attribute_type='DateTime' THEN a.datetime_behavior ELSE a.attribute_type END,''),COALESCE(a.is_secured,false),COALESCE(a.is_primary_id,false),
        COALESCE(((r.readable_create AND a.allow_custom_create) OR (r.readable_update AND a.allow_custom_update))
			AND (NOT r.allow_owned_read OR `+ownedScalarInputValidSQL("r.relation_name")+`),false)
		FROM read_routes r JOIN catalog_tables t ON t.id=r.table_id
		LEFT JOIN catalog_attributes a ON a.table_id=t.id
		ORDER BY t.entity_set_name COLLATE "C",a.logical_name COLLATE "C"`, logicalFilter)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []records.ReadSet
	var current records.ReadSet
	validKey := false
	flush := func() {
		if validKey && recordIdentifier.MatchString(current.EntitySet) && recordIdentifier.MatchString(current.LogicalName) {
			out = append(out, current)
		}
	}
	for rows.Next() {
		var metadataID, set, logical, key string
		var deletable, updatable, insertable, updateMultiple, createMultiple bool
		var column customColumn
		var writable bool
		if err := rows.Scan(&metadataID, &set, &logical, &key, &deletable, &updatable, &insertable, &updateMultiple, &createMultiple, &column.name, &column.kind, &column.secured, &column.primary, &writable); err != nil {
			return nil, err
		}
		if current.EntitySet != set {
			flush()
			current = records.ReadSet{MetadataID: metadataID, EntitySet: set, LogicalName: logical, PrimaryKey: key, Deletable: deletable, Updatable: updatable, Insertable: insertable, UpdateMultiple: updateMultiple, CreateMultiple: createMultiple}
			validKey = false
		}
		if supportedCustomColumn(column) {
			current.Properties = append(current.Properties, records.ReadProperty{Name: column.wireName(), Kind: column.kind, ReadOnly: !writable || column.kind == "LookupValue" || column.isOwnershipProperty()})
		}
		if column.name == key {
			validKey = column.validPrimary()
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	flush()
	rows.Close()
	return out, nil
}
