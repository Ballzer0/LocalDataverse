# Architecture and audit guide

LocalDataverse is one Go service and one PostgreSQL database. Keep it a modular monolith: one deployment, one transaction for operations that must succeed together, and clear boundaries in code. Do not fork the authorization path per table or introduce services just to organize packages.

## What runs today

| Boundary | Code | Responsibility |
| --- | --- | --- |
| Process and operator commands | `cmd/localdataverse/main.go`, `internal/store/operator.go` | Configure and start the service; run migrations and explicitly bootstrap a local administrator. The bootstrap command is not exposed over HTTP. |
| Identity | `internal/identity/entra.go` | Verify the signed token and its tenant, audience and delegated scope. Return the subject and verified group identifiers, not database permissions. |
| HTTP and OData | `internal/api/api.go` | Authenticate and resolve the local subject, parse the requested operation, call the backend, and map the result to an OData response. The API imports the record contract, not PostgreSQL. |
| Record operation contract | `internal/records/` | Defines Accounts operations, authorized result fields and backend-independent errors. Policy facts and SQL remain behind the backend. |
| Policy | `internal/security/security.go` | Evaluate operation privileges, record scope and secured-field privileges from explicit inputs. It does not read HTTP, JWTs, or PostgreSQL. |
| Metadata discovery | `internal/catalog/`, `internal/api/metadata.go`, `internal/store/catalog.go` | Typed read interface, authenticated discovery with no table-record grants implied, and migration-managed persistence. The catalog can describe custom tables; only registered organization-owned tables are advertised as custom record routes. |
| PostgreSQL | `internal/store/` | Resolve local roles and group assignments, fetch record facts, enforce policy on access, and own queries, transactions and migrations. The driver pool is private. |

**Trace a write.** Start at `ServeHTTP` and follow verified identity to `Store.Principal`. A PATCH validates its payload, then calls `PatchAccount`. That method checks secured fields, starts a transaction, locks and authorizes the record, and only then updates and commits. Compare `TestPostgresHTTPBoundary` with the policy matrix in `internal/security/security_test.go`. To trace administrator access, follow `BootstrapAdmin` to the persisted role assignment, then `Store.Principal`. A token claim cannot assign that role.

**Current limitations.** Local grants load as a snapshot before the record transaction; a grant change is not guaranteed to cancel an in-flight request. Group membership is as current as the signed token. Accounts queries are bounded in memory and not the intended large-table design. Compose is for local use, not production isolation; its database credential is not least privilege. See [compatibility gates](COMPATIBILITY.md) for the API status.

## Schema changes: migrations only

This is a deliberate exception to Dataverse Web API parity. Git is the source of truth for schema changes. Add reviewed, numbered `golang-migrate` SQL files for changes to tables, columns, relationships, keys, choices, and other schema metadata. Use the existing `migrate` command or Compose migration service, not a web endpoint or startup-time schema inference.

Quiesce the API before applying physical schema migrations and restart its database pool after success. Hot DDL is not supported: PostgreSQL prepared statements can retain prior result types. The same migration must update the metadata catalog and the PostgreSQL storage layout it describes, transactionally wherever possible. Preserve stable metadata IDs across replay and upgrades. For changes that cannot be atomic, define recovery and test interruption before shipping. Validate both a fresh database and an upgrade with existing records. Prefer a new forward migration to rewriting migration history.

`EntityDefinitions`, `Attributes`, CSDL and related metadata endpoints describe the resulting catalog. No HTTP operation may mutate schema, even for the API's System Administrator. Once a read route exists, reject unsupported mutation methods explicitly. The release must test denied HTTP schema writes and use a separate runtime database role that cannot execute DDL or mutate the catalog. The current development Compose setup does not yet enforce that database-role split.

## Design rules as the API grows

- Use a typed metadata catalog for table, column, relationship, key and operation definitions. Derive routes and metadata responses from it. Keep schema changes versioned, reviewable, and independent of application data. Do not accept client strings as SQL identifiers.
- Keep transport parsing separate from operation execution. A single execution path must authorize equivalent standalone, relationship, bulk and batch operations. Transactions belong at that execution boundary; a changeset must stop and roll back on any failed operation. Audit what happens if a grant changes during a request.
- Fail closed before disclosure, including counts, query filters, lookup expansion, errors, projections and conditional responses. Centralize the privilege decision. Make scope and secured field checks explicit, and test equivalence when policy predicates are pushed into SQL for pagination.
- Keep PostgreSQL and Entra SDK types out of transport and policy interfaces. Give the runtime database credential only the grants it needs; migrations and operator bootstrap use separate credentials once production-like separation is implemented. Keep administrator overrides within policy, not authentication or structural invariants.
- Prefer ordinary Go and small interfaces at real boundaries. A new endpoint needs an explicit privilege mapping, clear transaction semantics, and a positive and negative contract case before it is considered supported.

## Human-review gate

Before a migration trial, provide a tagged commit, a concise write/read walkthrough, an operation-to-privilege and transaction map, a migration/recovery guide, and reproducible Compose test results. An independent reviewer should trace at least a read, a denied write, a successful batch rollback test, and administrator provisioning. Review tests for unauthorized writes and unintended disclosures, check dependency and module boundaries, and tie every material finding to its resolution or a documented blocker. A clean build is not a human approval.

### Pilot custom table operations

A migration can create an organization-owned table in the `record_data` schema and register its relation name in `catalog_record_routes`. Register the table and fields in the same migration. The pilot requires a UUID primary key and matching logical column names for string and UUID properties. Noncataloged columns and unsupported types never enter the response. Custom reads use the same principal resolver and policy as Accounts but support only organization-wide read grants. A repeatable-read transaction keeps route and attribute metadata consistent with the record query. The client supplies only parameterized values or matches against catalog names; only validated, quoted catalog identifiers enter SQL. The service document and CSDL use the same registered entity set and supported column kinds. CSDL declares reads and, when migration-enabled, single-record deletes. Existing registrations are read-only by default. Deletes check the same table policy with the delete privilege and commit only if exactly one row was affected. Migration authors are responsible for configured PostgreSQL constraints and cascades; Dataverse relationship behaviors are not emulated yet. Keyed and collection reads share the same authorization and row projection. Collections apply their limit in SQL in primary-key order. Continuation uses the last UUID as a bookmark, not an authorization grant; each page reloads permissions and uses a new snapshot. Rows added or deleted between requests can affect later pages. Single-property equality filters authorize the predicate field before reading rows, even when the field is not projected. String equality uses PostgreSQL case folding, not a guarantee of identical Dataverse collation. Neither metadata response grants record access.
