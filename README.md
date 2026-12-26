# LocalDataverse

A workspace for a local Dataverse development tool. It is a backend-only Go application with PostgreSQL, versioned golang-migrate migrations, and an OData v4–shaped API at `/api/data/v9.2/`. Use it to develop and test integrations with synthetic data; it is not Microsoft Dataverse or a drop-in replacement.

Start with the [architecture and audit guide](ARCHITECTURE.md) to trace authentication, authorization, and persistence.

**Deliberate Dataverse difference:** Tables, columns, relationships, keys, and other schema definitions change only through reviewed, versioned `golang-migrate` migrations. The implemented `EntityDefinitions` and `Attributes` subset is read-only. Normal record writes are unaffected.

## Quick start with Docker Compose

Install Docker with the Compose v2 plugin. Go and PostgreSQL do not need to be installed on your host.

**Run the tests first, with no Entra setup:**

```sh
docker compose run --rm --build test
docker compose --profile test stop test-db
```

The test container runs `go vet` and the full race-enabled Go suite, including PostgreSQL-backed HTTP and authorization tests. It uses its own disposable PostgreSQL container with in-memory storage and synthetic tokens; it doesn't touch your development database. Stop `test-db` to reset it.

**Run the API with Entra authentication:**

1. Configure a single-tenant Entra API app and client as described below. Copy `.env.example` to `.env` and fill in `ENTRA_TENANT_ID` and `ENTRA_AUDIENCE`. Leave `ENTRA_SCOPE` at `user_impersonation` unless you picked another scope.
2. In the repository directory, run:

   ```sh
   docker compose up --build -d
   docker compose logs api migrate
   docker compose run --rm api bootstrap-admin YOUR_ENTRA_USER_OBJECT_GUID
   ```

Compose waits for PostgreSQL and applies migrations before starting the API. The API is published on `127.0.0.1:8080` by default; PostgreSQL isn't published to the host. Use a delegated access token for requests. The built-in database password is for local development only. Do not deploy this Compose configuration as a public or production service.

Check `docker compose logs migrate` for the connection and inspection phases, current and target migration versions, elapsed time, and the final `complete` or `no-change` status. Failed migration runs exit nonzero, so Compose will not start a new API container through that failed dependency. The logs omit connection strings and raw SQL/driver errors. If a database is dirty, stop and inspect a backup and the failed migration before deciding how to recover; the command does not force a version, undo changes, or restart the migration automatically.

Run `docker compose down` to stop the stack and keep your data. After pulling an update, rerun `docker compose up --build -d` to rebuild and apply migrations. To discard your local database, use `docker compose down -v` (this deletes the data).

## Run without Docker

Requirements: Go 1.24.11 or later, PostgreSQL 17 (tested), and a single-tenant Entra ID app registration for the API.

1. In Entra, expose a delegated API scope (for example, `user_impersonation`) and configure the API registration to issue v2 access tokens with security group object IDs in the group claim. Configure and consent a client to request this scope. An ID token, an app-only token, and a token for Microsoft Graph must not be sent to this API.
2. Create a local database. Store configuration in your environment or a secret manager, not in Git. Run the migration and bootstrap as a database operator:

   ```sh
   export DATABASE_URL='postgres://DB_USER:DB_PASSWORD@127.0.0.1:5432/localdataverse?sslmode=disable'
   go run ./cmd/localdataverse migrate
   go run ./cmd/localdataverse bootstrap-admin YOUR_ENTRA_USER_OBJECT_GUID
   ```

3. Set `ENTRA_TENANT_ID` to your tenant GUID, `ENTRA_AUDIENCE` to the API app's client GUID (the v2 access-token audience), and `ENTRA_SCOPE` to the bare scope name. Start with `go run ./cmd/localdataverse serve`. The server binds to loopback on port 8080 by default. It does not enable anonymous access or include an insecure development token. If you need remote access, put an appropriately configured HTTPS reverse proxy in front; don't make PostgreSQL accessible to API callers.

   ```sh
   curl -H "Authorization: Bearer $ACCESS_TOKEN" \
     'http://127.0.0.1:8080/api/data/v9.2/accounts?$select=name&$count=true'
   ```

## Opt-in reference writes

Migration 17 adds `catalog_one_to_many_relationships.allow_reference_write` (false by default). A reviewed migration can enable it for an ordinary forward Lookup after enabling `allow_record_navigation`, the source route's `allow_update`, and creating the corresponding validated UUID foreign key. The source and target must be registered organization-owned custom routes. The relationship flag and the source Read, Write and Append, target Read and Append To, and secured lookup Read/Write grants are independent requirements.

Use `PUT /api/data/v9.2/<source>(<guid>)/<navigation>/$ref` with JSON `{"@odata.id":"http://127.0.0.1:8080/api/data/v9.2/<target>(<guid>)"}` (the exact direct request origin), or DELETE of the same reference path with no body to clear a nullable lookup. Both return 204. References are parsed locally, never fetched. Single-valued targets may also use an exact migration-defined unsecured String, Integer or Picklist alternate key (single or composite), including in POST and PATCH bindings. They resolve to a locked target GUID inside the same authorized mutation transaction. Reverse 1:N and N:N collection POST $ref bodies and DELETE $ref $id query targets also accept these keys. Direct single-valued and collection-valued navigation GET and collection `/$count` also accept alternate source keys. Collection continuations always use the resolved primary GUID, not a mutable alias. Follow the returned link unchanged; an alias path with a skiptoken is rejected. Keyed record expansion supports alternate source keys too, with the same sibling limit, independent projection, collection options, authorization, and canonical GUID-scoped next links as GUID expansion. All supported standalone $ref mutation paths also accept exact alternate keys for the source; keyed collection removal accepts a relative child alternate-key predicate, e.g. `/<source>(code='A')/<collection>(code='B')/$ref`. GUID and alternate identities may be mixed independently. This remains a local, documentation-derived contract. Conditional ETags on standalone references are not supported yet. Update-only PATCH supports up to eight `<navigation>@odata.bind` references (service-relative or absolute same-origin) combined atomically with scalar updates, using `If-Match: *` or a concrete version token. It accepts an accompanying `If-None-Match: null`. The reference permission gates are identical. Either `<navigation>@odata.bind: null` or `<navigation>: null` clears a nullable, opted-in lookup in the same authorized transaction. A successful keyed PATCH returns a relative `OData-EntityId`. Migration 18 independently enables `allow_reference_create` on ordinary forward relationships (false by default, requires `allow_record_navigation`). POST and create-only PATCH (`If-None-Match: *`) accept up to eight non-null single-valued bindings in the same insert as scalar fields. Source Create, Read and Append, target Read and Append To, and secured lookup Read/Create are required; neither source Write nor the reference-write flag is required. Unconditional GUID-keyed PATCH also accepts non-null bindings when both relationship opt-ins, source operations, and applicable field operations are authorized before probing record existence. Deep insert, collection bindings, null upsert bindings and response representations remain unsupported.

Migration 19 independently enables `allow_reverse_reference_write` for an ordinary reverse lookup collection, requiring reverse navigation and the forward reference-write opt-in. POST `/<parent>(<guid>)/<collection>/$ref` with one absolute same-origin child `@odata.id` associates the child to that parent. DELETE `/<parent>(<guid>)/<collection>(<child-guid>)/$ref` (or `/<collection>/$ref?$id=<absolute child URL>`) removes only that specific association. Child Read/Write/Append, parent Read/Append To, and secured child lookup Read/Write grants still apply. No parent or child record is deleted; the child lookup/version is updated atomically. Both return 204 on success.

## Opt-in record versions

To prepare a custom table for optimistic concurrency, add this to a reviewed schema migration (substitute the registered physical table and metadata ID). The private column is not an API attribute:

```sql
ALTER TABLE record_data.example
    ADD COLUMN _ldv_version uuid NOT NULL DEFAULT gen_random_uuid();
CREATE TRIGGER ldv_version BEFORE INSERT OR UPDATE ON record_data.example
    FOR EACH ROW EXECUTE FUNCTION record_data.refresh_record_version();
UPDATE catalog_record_routes SET emit_version=true
    WHERE table_id='00000000-0000-4000-8000-000000000001';
```

Existing routes remain unversioned by default. An enabled route with a missing or disabled version trigger fails closed. ETags are opaque; a single weak ETag in `If-Match` enables conditional GUID-keyed PATCH or DELETE on an opted-in route. A mismatch returns 412, a missing row returns 404, and PATCH never inserts. The documented accompanying `If-None-Match: null` is accepted. A single weak ETag in `If-None-Match` on a direct keyed GET returns 304 for an unchanged, authorized projection of unsecured fields. Expanded reads, annotation preferences, or any selected secured field instead return the current data (200), even when the row token matches. `If-None-Match: null` bypasses validation on keyed custom GET. Strong tags, lists, wildcard conditional GET and unversioned-route concrete conditions remain unsupported. Read-only `EntityDefinitions` exposes the Boolean `IsOptimisticConcurrencyEnabled` for validated versioned custom routes; it is false for legacy Accounts, catalog-only, unversioned, or invalid configurations. This capability grants no record access. Select it by logical name or GUID, or filter the collection with `IsOptimisticConcurrencyEnabled eq true` (or false). Do not add the private column to attribute metadata or try to write it through HTTP.

## Compatibility in this revision

See [migration readiness and conformance gates](COMPATIBILITY.md) for the path from this initial API to application migration.

| Area | Implemented | Not implemented |
| --- | --- | --- |
| Identity | Single-tenant Entra v2 delegated bearer tokens; signed group IDs; provisioned active local users | App-only auth, Microsoft Graph group-overage resolution, multi-tenancy |
| Roles | Cumulative direct and group assignments; 8 operation names; basic, BU, descendant-BU and organization privilege depths; team inheritance and record shares in policy | Full hierarchy, access-team, miscellaneous/privacy behavior, field sharing, and Dataverse administration APIs |
| Record and field access | User-owned Accounts data, record-scope enforcement on CRUD, separate secured-column create/read/write grants, and local System Administrator bypass of those permissions | General custom-table metadata, team-owner creation over HTTP, assignment/sharing actions, relationship operations |
| Custom tables | Opt-in, migration-registered organization-owned tables: GUID-keyed and paged collection GET with basic projection for String, Memo, UUID, Boolean, Integer and single-select Choice columns, with table and field authorization. Collections support `$top` up to 1,000, or deterministic paging with `Prefer: odata.maxpagesize` and `@odata.nextLink`. | Collections support grouped equality, inequality, and negation on readable String, Memo, UUID, Boolean, Integer and single-select Choice fields, literal matching on strings, sorting on up to eight fields, and filtered counts capped at 5,000. Migration opt-ins enable GUID-keyed DELETE and update-only PATCH (requires `If-Match: *` and explicitly writable fields). Custom collection POST supports migration-enabled String, Memo, UUID, Boolean, Integer and single-select Choice fields and a generated or caller-supplied primary GUID. Migration-enabled single-valued lookup navigation supports authorized GET between organization-owned custom tables and is discoverable via CSDL property and entity-set binding. Independently enabled single-valued PUT/DELETE $ref supports authorized relationship replacement and clearing; update-only PATCH also supports atomic @odata.bind with scalar fields. Separately enabled create bindings support POST and create-only PATCH with existing single-valued targets. Separately enabled reverse lookup collections reuse authorized projection, filters, ordering, inline or segment counts, and paging. Independently opted-in reverse $ref POST and targeted DELETE reuse child lookup mutation authorization. Migration 21 enables many-to-many collection GET, count and keyed expansion in both directions through a private intersect table with validated UUID foreign keys; normal target filtering, field permissions, sorting and paging still apply. Migration 22 independently enables N:N collection POST and targeted DELETE $ref for pure unique-pair bridges, with both endpoint privileges and no endpoint record changes. GUID-keyed custom reads can expand up to eight enabled single-valued lookups or reverse collections, each with optional nested projection. Expanded collections support nested comparison and string filters, multi-field ordering, and explicit per-relationship limits. Without a limit, collections use bounded pages and scoped continuations. GUID-keyed create-only PATCH uses `If-None-Match: *`. Unconditional GUID-keyed PATCH supports atomic upsert with both create and write privileges and enabled fields, including non-null single-valued binding when both relationship opt-ins are enabled. Versioned custom routes emit opaque weak ETags and support single-token conditional PATCH/DELETE and safe direct conditional GET. Custom direct GET, conditional and unconditional PATCH, and DELETE accept exact migration-defined alternate key predicates composed of unsecured String, Integer or single-select Choice members, with shared authorization, projection and version handling. Alternate-key create-only PATCH authorizes all URL members as create inputs, generates the GUID and never overwrites an existing key. Unconditional alternate-key upsert requires both branch grants and Read, uses immutable addressing members, and shares atomic non-null lookup binding support with GUID or alternate-key targets. Boolean properties require physical PostgreSQL boolean columns and return JSON true/false/null; matching CSDL and metadata discovery are supported. Migration 24 enables independently opted-in Boolean create and update with native JSON Booleans or null, preserving field authorization and the existing atomic mutation paths. Migration 25 adds native signed 32-bit Integer records (`Edm.Int32`, PostgreSQL `integer`), independent create/update opt-ins, exact integer comparisons, including gt/ge/lt/le with OData null and negation semantics, and numeric ordering with pagination. Base Integer metadata is discoverable. Migration 26 adds single-select Picklist record values as Int32 with existing local/global option definitions, native numeric querying (including ranges) and independent mutation opt-ins; supplied non-null choices must belong to the bound definition. Migration 27 adds read-only IntegerAttributeMetadata keyed and collection casts (MinValue, MaxValue, Format) and enforces explicitly configured bounds on writes. Migration 32 adds Memo (multiline text) records with text/character-varying storage, native string/null projection, filters and ordering, independent mutation opt-ins, and migration-defined length bounds; record request bodies still have the existing 64 KiB transport limit. Global Boolean option sets, multi-select and state/status choices, formatted value annotations, additional scalar types, other alternate-key types and non-Int32 range comparisons remain open. Continuation URLs are relative and tokens are specific to this emulator. |
| Metadata discovery | Read-only `EntityDefinitions` and scoped `Attributes` list/keyed queries by logical name or metadata ID; basic `$select`, exact-name and supported attribute-type filters, keyed table `$expand` for Attributes and all three relationship discovery collections, with nested projection/filter, localized labels and single-LCID `LabelLanguages`; concrete String, GUID, Lookup and Picklist casts (local and global option-set expansion), global single-select definition list and keyed reads, with migration-defined `MaxLength` and lookup `Targets`; service root and CSDL describe the supported metadata types; Accounts seeded by migration. One-to-many and many-to-one metadata discovery from migration-defined lookup targets, including the typed `RelationshipDefinitions` endpoint. Migration 20 adds read-only many-to-many metadata, keyed by the same GUID on either entity and the root cast, with intersect and navigation property names. Migration 23 adds read-only alternate key metadata at `EntityDefinitions(...)/Keys` and schema-wide Keys expansion, including ordered members and physically checked unique-constraint status. Migration 28 adds migration-managed RequiredLevel complex metadata and exact enum path filters on keyed-table attribute collections and nested Attributes expansion. Migration 29 adds StringAttributeMetadata FormatName and compatible legacy Format, with exact derived-cast filters. Migration 30 adds BooleanAttributeMetadata DefaultValue and local BooleanOptionSetMetadata expansion with localized true/false labels. Keyed typed attribute OptionSet and GlobalOptionSet navigation returns the configured Picklist definition through either name, and Boolean OptionSet returns its local definition, with projection and localization. Migration 31 adds AttributeTypeName, EntityLogicalName, IsPrimaryName and exact type/name/identity/security filters; base metadata supports the complete legacy AttributeTypeCode enum, including explicitly configured Image and MultiSelect Virtual type names (discovery only). Migration 32 adds MemoAttributeMetadata MaxLength, Format and MemoFormatName on keyed/collection casts and supported format filters. | Remaining catalog properties and types, other collection expansion, other metadata filters, per-user locale settings, other casts, global Boolean option sets, collection-valued binding arrays, and complete record CSDL coverage. Schema mutation via HTTP is deliberately unsupported. |
| Web API | Service document, `$metadata`, partial `WhoAmI` (UserId), GUID-key Accounts CRUD, `$select`, `$count`, `$top`, simple equality and ordering on unprotected properties; bounded multipart `$batch` with ordered independent GET and custom record mutations, and multiple atomic changesets (collection POST, GUID/alternate-key conditional and unconditional PATCH, DELETE, single and collection references, earlier-create Content-ID body and request-target references), structural property PUT/DELETE, JSON GET and primitive GET `/$value` (raw UTF-8 text, null is 204, unavailable field is 404) | Deferred $id queries, other key types and relationship navigation, Accounts upsert and server-driven paging, ETags, general OData expressions, FetchXML, remaining `$expand` paths, bulk operations, actions/functions, and platform-wide entity parity |

The secured example column is `secret`. It is not queryable and is omitted from unauthorized read projections. Clients cannot supply ownership or role fields. Unknown query options are rejected rather than ignored. The collection implementation is capped at a 10,000-row database scan and fails instead of silently truncating authorization results.

Only a local database assignment grants System Administrator; a token's Entra app roles do not grant that role. A System Administrator still needs a valid token and an active local account. There is no HTTP bootstrap route. Provision non-admin subjects in `principals` and assign roles via `principal_roles` or `group_roles`; grant operations in `role_grants` and secured field rights in `role_field_grants`. See the migration and the PostgreSQL test fixtures for concrete examples. For real deployments, give the API a dedicated DB credential without migration/bootstrap or policy-table write privileges. This local slice is not a hardened production security boundary: it does not implement database row-level security or continuous Entra access evaluation. Entra group membership is as current as the presented access token; overage tokens fail closed.

## Tests

```sh
go vet ./...
go test -race -cover ./...
LOCALDATAVERSE_STORE_TEST_DSN='postgres://DB_USER:DB_PASSWORD@127.0.0.1:5432/DISPOSABLE_DB?sslmode=disable' go test -race -count=1 ./...
```

Use a disposable, otherwise-empty database for integration tests; the tests run migrations and create and clean up fixtures. The suite tests signed synthetic tokens, a privilege/depth matrix, protected column and query behavior, and real-PostgreSQL HTTP CRUD and access denial. It does not contact a live Entra tenant or compare behavior with a Dataverse sandbox.

Next compatibility milestones: read-only metadata discovery backed by the migration-managed catalog, then metadata-driven record operations and relationships, conditional writes and alternate keys, and transactional batch plus bulk verbs. Build a replayable conformance suite alongside these changes. Add positive and negative permission contract cases before exposing each new route.
