# PolyDB Plan

Status: **Phase 0 (specifications) complete (2026-11-22).** Phase 1 (values, model, in-memory storage, engine Go API) and Phase 2 (Rhizome language) complete and merged into `master`. Phase 3 (security, wire protocol, authentication, server, Go client, CLI) complete and merged into `master`. Phase 4 (persistence: write-ahead log, LSM storage, crash safety, on-disk databases and users, `polydb init`, field history) complete and merged into `master`. Phase 5 (secondary indexes built in the background, full-text search, query planner, `explain` with plans) complete and merged into `master`. Phase 6 (large data: history sweep, planner statistics, bulk loads, blob store with streamed large values, online backup and restore, export and import, background alter kind, slow-query log, hardening) complete and merged into `master`. Phase 7 (getting v1.0 ready: limits, configuration and packaging, embedded mode, public API under internal/, documentation, database metadata, performance follow-ups, release-candidate pass and CHANGELOG) complete and merged into `master`. **Phase 8: PolyDB 1.0.0 released (2026-11-25)**, tag `v1.0.0`, MIT license, published at github.com/sandgorgon/polydb with archives for Linux and macOS (amd64, arm64) and checksums. **1.1.0 released (2026-12-08)**, tag `v1.1.0`: findings from a trial project (see 1.1 below). **Now: trying out v1.x (from 2026-11-25).** Post-1.0 work is paused while v1.0 is used in real projects; friction found is fixed in 1.0.x patches or planned for 1.1, and the order of the "After v1.0" items is decided afterwards from what real use shows.

---

## 1. Core data model

A server hosts **multiple independent databases** (decided). Each database is its own graph, with its own kinds, indexes and permissions.

```
Database ── a directed graph
 ├─ Entity     id, kind (optional), metadata{created, updated, version, labels, owner...}, fields[]
 │   └─ Field  id, name, doc, type, value, relations[]
 └─ Relation   id, type/name, from (entity|field), to (entity|field), direction, properties, doc
```

- **Relations are first-class objects** and can attach to **both entities and fields** (decided). Each relation has its own ID, a type and optional properties (for example `knows {since: 2019}`). Because relations can attach to fields, a field is a node in the graph too.
- **IDs are 128-bit and time-ordered,** generated locally. They are unique without a central coordinator, which matters later when the database is split across machines.
- **Kinds are optional schemas** (decided). A kind is a template: field names, types, docs and constraints. An entity can follow a kind, or be free-form and add fields as needed.

## 2. Type system

The distinctions below are confirmed (array vs list, map vs pair).

| Requirement | Type(s) |
|---|---|
| free form text | `text`: UTF-8, Unicode-only, **NFC-normalized on write** (via `golang.org/x/text/unicode/norm`) |
| numerics | `int` (64-bit), `float` (64-bit), `decimal` (exact), `bigint` |
| images | `image`: bytes + media type + width/height (standard library png/jpeg/gif, plus `golang.org/x/image` for webp, bmp, tiff) |
| binaries | `bytes`; large values go to a separate blob store, deduplicated by content hash |
| structured text | `doc<format>`: text plus a reference to a registered **format/codec** (json, xml, csv, or user-defined). This is the "key on how to interpret them" |
| maps | `map<K,V>` |
| key-value pairs | `pair<K,V>`: a single key and value |
| arrays | `array<T,N>`: fixed length, one element type |
| lists | `list<T>`: variable length, ordered |
| sets | `set<T>` |
| queues | `queue.fifo<T>`, `queue.lifo<T>`, `queue.ring<T,N>`, `queue.priority<T>` |
| "combination of which" | `record{...}` (nested struct) and `union<A\|B>` |
| **additions** | `bool`, `time`, `duration`, `null`, `ref` (a pointer to an entity or field) |

Queues come with their operations built into the language: push, pop, peek, size.

## 3. Query language: Rhizome

The language is named **Rhizome** (decided), with the file extension `.rhz`. One language handles both defining things and querying them. The syntax will be our own; it won't try to be compatible with SQL, Cypher or anything else. A rough sketch of the feel (not final syntax):

```
define kind Person "A human" {
  name   : text            "Full name"
  age    : int
  photo  : image
  tags   : set<text>
  inbox  : queue.priority<text>
}

create Person @alice { name: "Alice", age: 34, tags: {"eng", "ops"} }
relate @alice ~knows{since: 2019}~> @bob

find Person p where p.age > 30 and "eng" in p.tags
  | follow ~knows~> Person f
  | show p.name, f.name

push @alice.inbox "hello" priority 5
describe @alice          -- full inspection: fields, docs, relations, metadata
explain find ...         -- shows how a query will be executed
```

The language has these parts: definitions (kinds, formats, indexes), data changes (create/update/delete/relate), graph pattern matching and traversal, filters, projections, aggregates, collection and queue operations, transactions (`begin`/`commit`), and introspection commands.

**"See and reason with it"** means inspection and querying for v1: `describe`, `explain`, graph traversal, stats and graph export. **Inference rules** (relationships derived automatically from other relationships) are a planned advanced feature after v1.0. The language grammar should reserve room for a `rule` construct so it can be added without breaking changes.

## 4. Architecture

**Module path:** `github.com/sandgorgon/polydb` (decided).
**Dependencies:** Go standard library plus `golang.org/x/*`, plus two approved exceptions, both MIT and themselves standard-library only:
- `github.com/sandgorgon/9p`: the 9P access layer
- `github.com/sandgorgon/9auth` (v0.2.0+): TLS identities, key login and server pinning

Nothing else.
**Go version:** 1.26 or later (required by both libraries); PolyDB supports the two most recent Go releases, as Go itself does (decided 2026-12-05). Development uses Go 1.27.4; CI tests Go 1.26 and 1.27.
**Platforms:** Linux and macOS only. Windows isn't supported.

```
polydb/
  value/      type system, encoding/decoding, comparison, text normalization
  model/      Entity, Field, Relation, Kind
  catalog/    kinds, formats, index definitions
  storage/    KV interface + mem (testing) + lsm (disk: WAL, memtable, SSTables, compaction)
  blob/       chunked, content-addressed blob store
  keys/       maps the graph model onto ordered keys (entities, fields, out/in adjacency)
  txn/        MVCC, snapshot isolation, transactions
  index/      secondary indexes, full-text (Unicode tokenizer)
  lang/       Rhizome lexer, parser, AST
  query/      planner, optimizer, executor
  engine/     the database core; one public Go interface used by both modes
  server/     network server (primary deployment mode)
  server/ninep  9P2000 file-tree view of databases, for browsing and Unix tools
  client/     Go client package for talking to the server
  cmd/polydb  server daemon + CLI client/REPL
  tui/        after v1.0
```

**Deployment modes** (both supported from the start, server first):
1. **Server (primary):** `polydb serve` runs the daemon; apps use `client.Dial(addr)` and the CLI connects over the network. Scaling work is aimed at this mode.
2. **Embedded (secondary, like SQLite):** `engine.Open(path)` runs the same engine in-process with no server.

Both modes implement the same Go interface, so application code can switch between them. The engine is designed for embedding from day one, but polishing and packaging embedded mode comes after the server.

**Wire protocol:** our own versioned binary protocol over TCP (with TLS) and Unix domain sockets. Messages are length-prefixed frames carrying the binary value encoding from `value/`, so results don't need converting to text and back. The protocol supports multiple requests at once on one connection, streaming result rows and cancellation. The Go `client/` package is the reference implementation; clients in other languages would be written against the protocol spec later. Full details: [spec/protocol.md](spec/protocol.md).

**9P access layer:** the server can also expose databases as a 9P2000 file tree, so they can be mounted (Linux kernel 9P) and explored with `ls`, `cat`, `grep` and other Unix tools. It's read-only by default and goes through the same permission checks. It serves the "see the contents of the database" requirement and isn't meant for applications. Details: spec/protocol.md §14.

**Security (roles from the start):**
- users log in with a password (SCRAM, never sent over the wire) or a 9auth key (Ed25519, SSH-style fingerprints); TLS for network connections
- roles that bundle permissions; users are given roles
- permissions such as read, write, define (schema), relate and admin, granted at server, database or kind level (decided; entity- and field-level permissions are out of scope for v1)
- users, roles and grants are managed through the query language (`create user`, `create role`, `grant`, `revoke`) and stored in a system catalog
- every query is checked against the caller's permissions; embedded mode runs as a built-in admin unless configured otherwise

**Platform-specific choices allowed by Linux/macOS only:**
- `mmap` for reading SSTables, via `golang.org/x/sys/unix`
- POSIX file locking and `fsync`/`fdatasync`; on macOS, use `F_FULLFSYNC` for real durability
- Unix domain sockets as a local server transport alongside TCP

## 5. Scale

**Target order:** one machine with large data first, then multi-node later.

**v1 (single machine, large data):**
- the storage engine handles datasets far larger than RAM (LSM + mmap + block cache)
- blob store for large images and binaries, with chunking and dedup
- background compaction and per-kind statistics
- transformations for efficiency:
  - re-indexing
  - re-clustering entities that are traversed together
  - converting a heavily used kind to a columnar layout
  - tiered blob storage
  - live schema migration
  - export/import between databases
- backup/restore while the server is running

**Provisions in v1 so multi-node isn't a rewrite later:**
- an ID and key layout that can be split into partitions without re-keying
- a pluggable storage interface
- a WAL format that can also serve as a replication stream
- the server/engine split, so a node can later host one or more partitions

**After v1.0 (multi-node):**
- **Partitioning:** split by entity ID ranges or by kind.
- **Replication:** first by shipping the log, then Raft-based consensus.
- **Distributed queries:** cross-partition traversal and query routing.

## 6. Other things this concept needs

- transactions and concurrency control
- constraints and validation (required fields, uniqueness, type checks)
- field version history, **opt-in per kind** (or per entity/field for free-form data), with optional retention limits. When enabled, it allows viewing data as of an earlier time. MVCC keeps short-lived versions for transactions regardless; opt-in history decides what is kept after that.
- indexes and a query planner with `explain`
- blob garbage collection
- backup/restore and import/export (JSON plus a native format)
- authentication, roles and access control from the start (see section 4)
- network protocol
- observability (stats, slow-query log)
- resource limits (per-query memory and time, connection limits)
- a clear error model
- a testing approach: fuzzing the parser and encoders, plus crash-recovery tests for the storage engine

## 7. Phases

**To v1.0:**
0. **Specification:** type system, language and wire protocol specs written down and agreed. This is the most important step.
1. Value types (with normalization) + data model + in-memory storage + engine Go API
2. Language v1: parser and executor running on in-memory storage. Packages `lang` (front end and evaluator), `query` (executor) and `session` (session statements, introspection); scripts in `session/testdata/*.rhz` are run by `go test` and double as examples
3. **Server + client + binary wire protocol + CLI REPL connected to the server**, plus users, roles and permissions (still on in-memory storage)
4. Persistence: WAL + LSM, MVCC, crash recovery
5. Indexes, full-text search, planner, `explain`
6. Large-data work (planned 2026-11-24; each step a commit):
   1. History retention sweep: remove history past its retention for fields that are no longer written and for deleted entities (Phase 4 prunes only when a field is written)
   2. Statistics: sampled per-kind field and index-key stats (null share, distinct estimate, histogram), refreshed in the background after ~10% change or by `analyze kind K`; shown by `show stats kind`; the planner uses them for ranges and join fan-out, keeping counting probes for small ranges
   3. Row loading and bulk loads: profile and cut the ~6 µs per-row load cost; a bulk-load benchmark measuring write throughput and level-0 stalls, settling the compaction question with numbers
   4. Blob store: values over a threshold (~64 KiB) split into content-addressed chunks in per-database append-only blob segment files, with an index and reference counts in the store; chunks fsynced before the commit that references them; snapshot-, history- and lease-aware cleanup; rewriting mostly-dead segments; a streamed upload in the protocol (negotiated feature)
   4b. Lazy large values: a stored large value is read as a reference that statements pass along (show, store elsewhere, `len`, `=`) without loading; it is loaded only where content is needed, within a per-statement limit; uploads are validated while streaming and stored without being read back
   4c. Large-value limitations: index and unique keys of long text and bytes by start plus hash (no loading, small keys), streaming comparisons and text operators (sort, group, distinct, min/max, contains, matches, starts/ends with, substr), full-text indexing a piece at a time, checks counted against the load limit, a `max_load` session setting and server flag, the collector releasing dropped readers' segments, faster blob downloads
   5. Backup and restore while running: `backup database x to "dir"` writes a consistent snapshot of the store and the blob segments; `restore database y from "dir"` and, offline, `polydb restore`
   6. Import and export: JSON Lines and a native binary format, for whole databases or query results, keeping IDs by default (`with new ids` to copy); graph export (DOT, JSON); users, roles and grants (`export security`). Statements write a file in the backup directory or return the export as a value the client downloads, and import a file there or an upload; `polydb export` and `polydb import` wrap them
   7. Background `alter kind` for large kinds (batched, like index builds; writes to the kind pause, the new definition applies when checked) and `rebuild index`; changes that need no data work apply at once
   8. Slow-query log: statements over a threshold setting, with their plan
   9. Hardening: crash tests for blob writes, background migrations and backups; data larger than the cache; benchmarks
7. Getting v1.0 ready (planned 2026-11-25; each step a commit):
   1. Resource limits: a server default and ceiling for statement time; a per-statement working-memory budget (rows held for sort, group, distinct and results, and loaded large values); limits on connections in total and per user and on open transactions per session; a maximum upload size and a per-user quota on pending uploads; `show limits`
   2. Configuration and packaging: `polydb serve --config` (a plain `key = value` file mirroring the flags); a release build of Linux and macOS binaries (amd64, arm64) stamped with version and commit, with checksums; an example systemd unit
   3. Embedded mode polish: `polydb.Open(dir, opts)` and `polydb.OpenMemory()`, streaming a large value in from an `io.Reader`, runnable examples
   4. API stability review: the public API is `polydb`, `client` and `value`, everything else moves under `internal/`; documented compatibility promises for protocol 1.0, the Rhizome grammar, and the disk, backup and export format versions
   5. Documentation for people new to PolyDB. The specs (spec/) stay the precise reference; these docs teach. Rules: one idea per page, plain words before terms (and each term explained where it first appears, plus a glossary), a small example people can paste and run on every page, each page saying what to read next, and nothing in a guide that contradicts the specs. Kept in `docs/`, Markdown, readable on GitHub. Tested: a script runs every Rhizome example against a real server, so the docs can't drift from the code.
      - README.md: what PolyDB is in a paragraph (one database holding records, graphs, documents, text search and files together, queried with one language), when to use it and when not to, a 5-minute start (install, start a server, connect, make a kind, add data, query it), and links to the rest
      - docs/concepts.md: the ideas behind it, for someone who knows SQL or no database at all: databases, kinds (like tables) and fields, entities, relations (named links between entities, which is what makes it a graph), values and types, large values, indexes, transactions, users and permissions. A side-by-side "if you know SQL" table
      - docs/getting-started.md: a guided first session in the shell, building a small example (people, projects and who works on what) from nothing to useful queries
      - docs/rhizome-tour.md: the query language by example, from simple to advanced: find and where, show, sort and limit, following relations, grouping and counting, text search, changing data, transactions; each section links to the spec for the full rules
      - docs/cli.md: every `polydb` command and its flags (serve, the shell, init, backup, restore, export, import, user management, version), with the configuration file and every setting in one table
      - docs/embedding.md: using PolyDB inside a Go program (polydb.Open, OpenMemory, queries, transactions, large values), and docs/client.md: connecting to a server from Go
      - docs/operations.md: running a server for real: installing with the systemd unit, connections and TLS (9auth identity or a CA certificate), users and permissions, backups and restores, export and import, limits, the slow-query log, monitoring with show commands, upgrading
      - docs/faq.md and docs/glossary.md: common questions and mistakes (with the error messages people will see and what to do), and every term in one place
      - docs/README.md: a map of the docs, with "start here" paths for three readers: trying it out, building an application, running it in production
   6. Database metadata (added 2026-11-25 at the user's request): like entity metadata, a database has read-only `::name`, `::created` and `::owner`, and a `doc` note, `::labels` and `::props` that only admins of that database may change (`alter database x set …`). It is kept inside the database, so backups carry it, and exports carry the doc, labels and props. Shown by `describe database` and `show databases`, and read in queries as `database::…` (for example an application's `database::props.schema_version`).
   7. Phase 6 follow-ups: imports slowing as the database grows; the per-row cost of index range queries
   8. Release-candidate pass: full test, race, fuzz and crash runs on Linux and macOS; a CHANGELOG
8. **v1.0 release**: done 2026-11-25 (tag `v1.0.0`; GitHub release with archives and SHA256SUMS)

**Trying out v1.0 (from 2026-11-25):** use PolyDB in one or two real projects of different shapes (graph- or document-heavy, and plain records or large files), embedded and as a server. Write down every friction point (GitHub issues, or private notes), however small. Every week or two, sort them: bugs → a 1.0.x patch; small improvements → 1.1; anything that changes priorities → reorder the list below. The docs are tested the same way: getting stuck while following them is a doc bug.

**1.1: findings from a trial project (planned 2026-12-08; released as 1.1.0 on 2026-12-08, tag `v1.1.0`).** A project trying out PolyDB ran a spike against 1.0.3: schema load, upserts, database builds and switches, and a catalog of 17 user queries on a database of 444k entities and 1.3M relations. The spike is rerun against 1.1 before the release.
   1. **Profile the per-row costs first** (done 2026-12-08, see the log). At 50,000 experts a text-index match costs about 11 µs, a relation followed about 22 µs, a row through `show` about 12 µs. Suspects: rows a text index found being checked again with `search()` (loading the entity and tokenizing its text), although the index and `search()` follow the same rules; `follow` and `show` decoding whole entities to read a field or two. Fix what the profile shows; results unchanged.
   2. **json formats convert by declared type** (decided 2026-12-08; done 2026-12-08, see the log). Today a json-derived format accepts `date` and `time` fields that no document can satisfy (JSON strings parse to text and `Conform` doesn't convert text), and a `set` field accepts only an empty one. Following the decimal precedent (`settleNumbers`): where the shape declares `date`, `time` or `duration`, a JSON string in that type's literal form is read as that type; where it declares a `set`, a JSON array is read as a set. The stored text is unchanged; only the parsed value is typed, so `->retrieved` is a `date`. Types with no JSON form (`bytes`, `id`, refs, `image`, queues) are refused at `define`. types.md §6.2 and rhizome.md §5.3, §8.6 updated.
   3. **`limit` ends work early.** (done 2026-12-08, see the log) The executor materializes each step's rows before the next, so `search(…) | limit 50` reads every match and `follow … | limit 100` follows every relation. Run the steps before the first `sort`, `group by` or `distinct` a row at a time and stop once the limit is met; `show` before `limit` evaluates only the rows kept. Results and order unchanged.
   4. **Ranked full-text search.** (done 2026-12-08, see the log) Text indexes already store positions and counts (2026-11-23). Add a relevance score (BM25) usable in `sort`, with a top-N path for `sort score desc | limit n`, so the best matches cost n rows, not all of them.
   5. **Purge one entity's history.** (done 2026-12-08, see the log) Erasure requests need a person gone now, but a deleted entity of a history kind stays readable through `as of` until its retention ends, and nothing removes it sooner. A statement (for example `purge history of #id`, or a `delete … purge history` form) removes its stored versions; admin only, logged.
   6. **Small fixes:** (done 2026-12-08, see the log) change a kind-level `history keep` with `alter kind` (today only a field's can be); accept a text parameter for a `doc<f>` field (now needs `cast`) and an ID parameter for a `ref<K>` field (now needs `value.Ref`); allow `default` on relation properties.

**After v1.0 (paused while v1.0 is tried out; order to be decided from real use):**
- 9P access layer (`server/ninep`, protocol.md §14; moved after v1.0 on 2026-11-25, an addition rather than core; drafted steps and findings kept for then):
  1. 9P library support (`github.com/sandgorgon/9p`, needs the owner's approval): 9P2000.u `Tattach`/`Tauth` carry a numeric user ID and `Rerror` an error number, which the library doesn't read or write yet, so Linux kernel mounts fail at attach; tests that replay the kernel's message shapes; PolyDB moves to the new release
  2. Server and transports: the `FileSystem`/`File` backend, a Unix socket in the data directory (OS peer credentials, mapped like `PEER`), TCP with 9auth mutual TLS (client certificate required, its fingerprint registered to a user), plain TCP on loopback with `--insecure`; `polydb serve --9p`, `--9p-tcp`; each open file reads one snapshot, released on close or after 5 minutes; `Tflush` cancels; per-connection request and fid limits
  3. The read-only tree: databases, `kinds/<Kind>/<id>/` (fields, fieldinfo, meta, describe, out, in), `entities/`, `relations/`, `schema/`; values as raw bytes, text or Rhizome literals, with exact sizes; large values streamed from the blob store; relations as symlinks with .u and path files without; kind directories listed in ID order and streamed; permissions as on the native protocol, hidden kinds invisible
  4. Query files: `query/clone`, `query/<N>/ctl`, `data`, `error`; tsv (default), json and rhizome output; results streamed; query directories freed with their connection
  5. Writable fields (`--9p-writable`, off by default): a write to `fields/<name>` is buffered and applied as one `set` when the file is closed; editors that save by writing a temporary file and renaming it over the target (9ed does) work: temporary files in `fields/` live only in memory, and renaming one onto a field sets it; everything else stays a permission error
  6. Clients and interop: `polydb 9p ls|cat|get|query` for machines without kernel 9P (macOS); tests and documented recipes for 9sh (`bind dial(...)`), 9mux (`browse unix:…`), 9ed editing a field through a 9sh namespace, the library's `9pc`, and Linux kernel mounts (a script run as root where the 9p module is available)
  7. Hardening: fuzzing walks and names, permission and snapshot tests, `Tflush` and concurrency tests, listing a kind of a million entities, benchmarks (reading a large value, listing, query files)
  Findings (2026-11-25): the 9p library's 9P2000.u attach doesn't read the numeric user ID the Linux kernel sends, and its .u errors carry no error number, so kernel mounts fail until the library is fixed (a change to that repo, needing its owner's approval). 9sh's `dial` (9auth mutual TLS, or a Unix socket) fits the planned transports; 9mux browses only plain TCP or a Unix socket, so it reaches PolyDB by the socket; 9ed saves by creating a temporary file and renaming it over the target, so writable fields would need in-memory temporary files in `fields/` (a spec amendment); the 9P socket should default to the data directory, not `/var/run/polydb`
- multi-node: partitioning, replication, distributed queries
- re-clustering entities traversed together, columnar layout for heavily used kinds, tiered blob storage (deferred 2026-11-24)
- large collections stored element by element (types.md §13; deferred 2026-11-24): done 2026-12-14 for queues, sets and maps, see the log
- inference rules
- TUI (with `golang.org/x/term`)

## 8. Known constraints and risks

- **Writing our own storage engine is the biggest effort and risk.** It is doable, but correctness under crashes needs heavy testing, including crash tests on both Linux and macOS (their `fsync` behaviour differs).
- **Server-first means the wire protocol is a public contract early.** It needs versioning from the first release.
- **A custom binary protocol is harder to debug** than a text one. We'll need a protocol dump/trace tool in the CLI, and only Go has a client until others are written.
- **Roles from the start add a permission check to every operation.** It must be cheap, and it has to be designed into the query planner rather than added afterwards.
- Partitioning provisions add design work in v1 that won't pay off until multi-node arrives.

---

## 9. Open questions

None. All planning questions are settled; next step is Phase 0 (specifications).

## 10. Decisions log

| Date | Decision | Notes |
|---|---|---|
| 2026-11-21 | Relations attach to both entities and fields | Fields are graph nodes too |
| 2026-11-21 | "Reason with it" = inspecting/querying in v1 | Inference rules come after v1.0; reserve grammar space |
| 2026-11-21 | Type distinctions confirmed | array = fixed length, list = variable; map = collection, pair = single key/value |
| 2026-11-21 | Server and embedded both supported; server first | Embedded (SQLite-like) is secondary, same engine interface |
| 2026-11-21 | Scale: single machine with large data first, multi-node later | v1 includes provisions for partitioning |
| 2026-11-21 | Normalize text to NFC; `golang.org/x/*` allowed | Also enables x/image, x/sys, x/term |
| 2026-11-21 | TUI after v1.0 | |
| 2026-11-21 | Linux and macOS only | No Windows support |
| 2026-11-21 | Kinds are optional schemas | Entities can be free-form or follow a kind |
| 2026-11-21 | Custom binary wire protocol | TCP + TLS and Unix sockets; versioned; Go client is the reference |
| 2026-11-21 | Roles and permissions from the start | Managed through the query language; checked on every query |
| 2026-11-21 | Field history is opt-in | Per kind, or per entity/field for free-form data; optional retention |
| 2026-11-21 | Permissions at server, database and kind level | No entity- or field-level permissions in v1 |
| 2026-11-21 | Multiple databases per server | Each database is an independent graph |
| 2026-11-21 | Project tracked in git | Repository initialized |
| 2026-11-21 | Query language named **Rhizome**, extension `.rhz` | Web search: only conflict is RhizomeDB (abandoned 2023). Weave and Strand rejected for conflicts. Trademark search (USPTO/EUIPO) still to do before public release |
| 2026-11-21 | Go module path `github.com/sandgorgon/polydb` | |
| 2026-11-22 | Specs agreed: types, Rhizome language, wire protocol | See spec/ |
| 2026-11-22 | 9P access layer for browsing and Unix tools | Uses `github.com/sandgorgon/9p` (approved dependency exception); requires Go 1.26+; becomes Phase 7 |
| 2026-11-22 | 9auth for identities and key login | `github.com/sandgorgon/9auth` approved. Used for the server TLS identity, `KEY` login (replaces the post-v1 client-certificate plan), CLI server pinning and remote 9P over TLS. `LoadFrom` added upstream and released as v0.2.0 |
| 2026-11-22 | Go upgraded to 1.27.4 | Official release installed in `~/.local/go` |
| 2026-11-22 | One store per database | Server-level data (users, roles, database list) gets its own system store. Dropping a database removes its store |
| 2026-11-22 | One record per field | An entity is a header record plus one record per field, keyed by entity and field name, so a field write never rewrites the whole entity (key layout in `keys/`) |
| 2026-11-22 | Catalog IDs in keys and stored types | Kinds, relation types and derived formats are referenced by ID; relation types are registered on first use. Renames rewrite one definition |
| 2026-11-22 | Catalog lives in the database's store | Written in the same atomic batch as the data it goes with; transactions read an immutable cached snapshot |
| 2026-11-22 | Field IDs assigned when a field is first written | `::id` always works and any field can be related at any time |
| 2026-11-22 | Guarded reads for constraint checks | Snapshot isolation plus read guards on the keys and ranges a check depends on, so `unique`, `max out/in` and `restrict` hold under concurrency. Definition changes write a catalog-version key that every data writer guards |
| 2026-11-22 | Phase 4 storage choices | Durable commits by default with group commit (a `relaxed` setting for bulk loads); no block compression yet, with a per-block compression type in the format; leveled compaction; opt-in field history and `as of` built in Phase 4 |
| 2026-11-22 | One compaction at a time, for now (confirmed 2026-11-23) | Flushes run independently, but compactions are serialized, so a long deep compaction delays level 0→1 and sustained writes faster than the disk can compact (bulk loads) can stall at 12 level-0 tables. Revisit once the system is in real use, if stalls show up: run level 0→1 alongside deeper compactions, and slow writes gradually instead of stopping them |
| 2026-11-23 | Phase 5 index and search choices | Non-unique and text indexes are built in the background, resuming after restarts, and used once ready (unique indexes stay synchronous); `search()` on a field without a text index scans with the same rules; full-text tokenizes Unicode letters and digits, ignoring case and accents, with CJK characters as single words; queries take all-words, phrases, `-word`, `prefix*` and `OR`; no stemming or ranking yet (term positions and counts are stored so BM25 can come later); the planner estimates with counting probes, and stored statistics wait for Phase 6; absent and null values aren't indexed |
| 2026-11-23 | Query planner rules | Plans never change results or row order: an index answers a condition only when every entity the condition passes is sure to be in it; rows that an index or an earlier condition rules out skip the other conditions, so errors those would raise on them don't happen (spec/rhizome.md §7.5). `explain` shows each variable's path and estimate; `explain analyze` adds actual rows and times |
| 2026-11-24 | Phase 6 choices | Blobs live in separate append-only segment files, not in the LSM store (written once instead of rewritten by compaction, no 64 MiB record limit, no cache pollution), with content-hash chunks and reference counts in the store; clients upload large values by a streamed protocol upload; backup is a physical snapshot of files (export is the portable form); import and export run in the client over the protocol, and server side for admins within a configured directory; imports keep IDs by default; statistics are sampled in the background rather than updated on every write; a slow-query log comes in Phase 6, resource limits in Phase 8 |
| 2026-11-24 | Deferred until after v1.0 | Re-clustering entities traversed together, a columnar layout for heavily used kinds, and tiered blob storage: each needs real workloads to design against |
| 2026-11-24 | Compaction revisited with numbers (Phase 6 step 3) | A bulk load of 10 million entities on disk (4 durable writers) stalled 11 times for 49 s of 253 s with one compaction at a time. Now up to two compactions run at once on different levels (`MaxCompactions`), and writes stall at 24 level-0 tables instead of 12 (bloom filters keep reads cheap): no stalls, 47,300 entities/s, write amplification 5.2 |
| 2026-11-24 | Blob store details (Phase 6 step 4) | The spec's 16 KiB threshold (an engine setting, not per database) and 1 MiB chunks. Instead of reference counts, a use record per (blob, entity) plus a dirty mark on entities that may have dropped one: concurrent writers of the same content never contend on a shared counter, and the collector re-checks only marked entities. Leases read stored content from the blob store, pinning its segments, instead of holding it in memory. Uploads (`blob-write` feature) are referenced by lease token in a request's `blob_params`, which also lets a blob from a result be passed back without resending it. Out-of-line collections (types.md §13) remain open |
| 2026-11-24 | Lazy large values (Phase 6 step 4b) | A stored large value reads as `value.Lazy` (its reference plus a reader that pins the segments it reads, released explicitly or when garbage). `Eval` loads; `EvalLazy` doesn't, and is used where values are only passed along: `show`, field values in `create`/`update`/`add`, `if`/`coalesce` branches, `count`, `typeof` and type tests; `len` and `=`/`!=` use the reference. Loading counts against a per-statement limit (engine `MaxLoad`, default 256 MiB) and is cached per statement. Results stay lazy for the server and the embedded API (as `*polydb.Blob`), and are loaded otherwise. Unique constraints and indexes on large fields load them, since keys hold content. Uploads are NFC-normalized and validated while streaming, so a statement stores them without reading them back. Per 64 MiB value, client and server together: peak live heap for upload and store 132 → 9 MiB, fetch 137 → 9 MiB (and 4× faster: readers fetch 1 MiB at a time and keep the last chunk), updating another field 196 → 0.2 MiB |
| 2026-11-24 | Large-value limitations (Phase 6 step 4c) | Keys of text and bytes longer than 256 bytes hold the first 256 bytes, 0x00 0x02 and the SHA-256: small keys, no loading, exact equality and uniqueness, correct order against everything except other long values sharing the 256 bytes (hash order). So range and `starts with` probes with a longer bound scan, and top-N reads on through such a group. Comparisons, sort, group/distinct, min/max and the text operators read large values in 64 KiB pieces (`lang.Evaluator.Order`, with each value's first 256 bytes cached); functions that build new values still load. Full-text indexing tokenizes a piece at a time. `max_load` is a session setting (default from the server's `--max-load`), also a QUERY option; checks and defaults count against it. The collector runs a garbage collection when a removable segment is held only by readers, so dropped lazy values release it. Blob.Reader fetches 1 MiB pieces and implements WriterTo (io.Copy was bypassing its buffer and fetching 8–32 KiB at a time). Fetch of 64 MiB: 520 → 102 ms. Fixed on the way: statistics sampling panicked on blob references (not keyable now); a client's next request in a transaction could see `txn_busy` (the transaction is now freed before the request's last message). Collections stored element by element are deferred until after v1.0 |
| 2026-11-24 | Backup and restore (Phase 6 step 5) | A backup writes one snapshot of the store as compacted tables in the last level (`lsm.Build`), rather than copying the store's files: it needs no memtable flush or pinned versions, works for in-memory databases too, holds only the latest version of each key, and restores as fast as a copy (opening it is enough). Blob segments are copied whole, pinned, as long as they are when the backup starts; the snapshot's read transaction keeps the collector from deleting any it can read. `BACKUP` (JSON: format, database, time, snapshot sequence, every file's size and SHA-256) is written last, by rename, so a directory without it is unfinished; restore checks every file while copying it. Restore reserves a database number, copies without the engine lock, then registers the name; an interrupted restore leaves an unlisted directory that startup deletes. Statement paths are relative to the backup directory (`--backup-dir`, default `<data-dir>/backups`) so that remote admins can't write elsewhere; `backup database` needs admin on the database, `restore database` admin on the server and a new name. Users and grants aren't in a database backup. Measured on disk, 165 MiB (200,000 entities, 100 MiB of large values): backup 232 MiB/s, restore 512 MiB/s |
| 2026-11-24 | Export and import (Phase 6 step 6) | One record stream with two encodings: JSON Lines (values in an exact JSON form: plain JSON where it has the type, a one-key `$tag` object otherwise; types.md §12.3) and native (length-prefixed binary values). Definitions are Rhizome `define` statements, ordered so they run (a kind cycle is broken with `alter kind … add`); import accepts only definitions, runs them in a scratch database, compares each with the target's by its canonical statement, and creates the missing ones. Large values go once each as blob and 1 MiB data records, and import streams them into the blob store, so neither side loads them. Entities keep IDs, field IDs and metadata (`Tx.ImportEntity`; ref targets aren't checked, since they may come later); `with new ids` remaps entities, fields and relations and rewrites refs, not plain ids. Imports commit in batches of up to 4,000 records or 8 MiB, retrying conflicts; a failure keeps earlier batches. Query results export as rows, csv, dot or a JSON graph (the result's entities plus the relations among them). `export security` carries users with their PBKDF2 credentials (or `without passwords`), keys, roles, memberships and grants with kinds by name; import keeps existing users' passwords and keys unless `replace`, and skips grants on missing databases or kinds. Exports without a path are returned as a bytes value held in the database's blob store, so the client downloads them in pieces. Measured on disk (200,000 entities and 32 MiB of large values): export about 100,000 entities/s, import about 43,000/s, near the engine's bulk write speed |
| 2026-11-25 | Background alter kind (Phase 6 step 7) | Option B, chosen over writes continuing (A, kept for later if needed): altering a big kind is planned maintenance. A change is sorted by what it needs: nothing (applies at once; unique keys of a dropped `unique` go by range delete), a check of every entity (no rewrite, so versions don't move), or a rewrite. Up to 1,000 entities run in the statement; larger kinds run in the background: writes stop (every write guards the kind's alter key, which the alter sets, so earlier writers conflict), a read-only check in batches (keys of newly unique fields written there, removed on failure), a switch to the new definition, then a rewrite in batches while reads convert unrewritten entities (dropped fields hidden, values conformed, own fields shown as declared) and the planner ignores the kind's indexes. The job's state lives in a meta key per kind, loaded at open before anything reads or writes, so it resumes after a restart. `show alters` reports it; `rebuild index` deletes an index's entries and builds it again. Found on the way: a transaction re-sorted all its buffered keys for every scan, so transactions that read what they wrote were quadratic; keys now stay sorted with a small unsorted tail, and a 200,000-entity alter on disk went from 7,600 to 40,000 entities/s |
| 2026-11-25 | Slow-query log (Phase 6 step 8) | Statements at or over a server threshold (`--slow-query`, default 1 s, 0 off) are logged with their time, user, database, text, rows and error, and for queries the source's plan with rows bound. Kept in memory (the latest 256, `show slow queries`, server admins only, since texts hold literals) and handed to a hook the server writes to its log; no persistent table, the server log keeps history. The plan is described only when the statement's run passes the threshold (`query.Context.PlanIfSlower`), so fast statements pay only two clock reads. Passwords in `create user`/`alter user` are hidden; parameters appear by name only; waiting pops are left out |
| 2026-11-25 | Hardening (Phase 6 step 9) | Crash tests on the power-cut file system (vfs.Mem.Crash, torn writes) for large values written, shared, overwritten and deleted by concurrent writers while the collector frees blobs, moves chunks and deletes segments; for background alters cut at any phase; for backups and restores (whole or refused, the source untouched, no leftover directories); for exports to a file (whole or absent). Fault injection (vfs.Faulty) over writes with large values, collection and a backup. Every acknowledged change survives, an in-flight one may or may not, nothing is half done, and the store collects and verifies its indexes after. A correctness test reads through a 64 KiB block cache over 10 MB of tables. `POLYDB_BENCH=<entities>` reports on disk; 1 million entities (674 MiB, 64 MiB cache): load 50,900 entities/s (4 writers, durable), point reads 50,200/s, index equality 12,600 queries/s, index range of 100 rows 448/s, unindexed filtered scan 220,000 entities/s, large values 186 MB/s written and 1.6 GB/s read, backup 137 MB/s, restore 378 MB/s, export 60,900 and import 19,700 entities/s (import slows with size: a follow-up), background alter 23,700 entities/s |
| 2026-11-25 | Remaining phases to v1.0 | The 9P access layer moves after v1.0 (an addition, not core), with its drafted steps and findings kept under "After v1.0". Phase 7 is now getting v1.0 ready: resource limits (per-query memory and time, connection limits, upload quotas), embedded mode polish and packaging, API stability review; Phase 8 is the release |
| 2026-11-25 | Resource limits (Phase 7 step 1) | engine.Options.Limits holds every limit (statement time, statement memory 1 GiB, connections 1,000 total / 100 per user, 16 transactions per session, 4 GiB uploads, 16 GiB per-user upload quota; negative = none). `max_memory` replaces `max_load`: one budget for loaded large values and the rows a statement holds, estimated per step and charged as sources bind rows. Sessions and request options may lower the time and memory limits; only server admins raise or lift them, and admins may connect past the total. Estimates, not exact accounting. |
| 2026-11-25 | Configuration and packaging (Phase 7 step 2) | `serve --config` reads `key = value` lines named like the flags; flags override the file; sizes take units (KiB…TiB, KB…TB). A `version` package: the release build stamps it with -ldflags, `go install …@vX` reports the module version, a checkout reports 1.0.0-dev; `polydb version` adds commit, time and Go version. scripts/release.sh builds static, trimmed linux/darwin × amd64/arm64 archives with the example config and a hardened systemd unit (packaging/), plus SHA256SUMS. |
| 2026-11-25 | Embedded mode (Phase 7 step 3) | `polydb.Open(dir, opts)` and `OpenMemory(opts)` return `*Embedded`: a DB that owns its engine (Close closes both), runs as admin, and uses `Options.Database` (default `main`, created if missing). Options expose only what an application needs (durability, cache, statement time and memory, backup directory), no engine types, so the engine can move under internal/. `Upload` streams a large value from an io.Reader into the blob store (an hour to use it) and returns a Blob parameter; the `Uploader` interface covers it and `*client.Conn`. Runnable examples in example_test.go. |
| 2026-11-25 | API stability (Phase 7 step 4) | Public packages: `polydb`, `client`, `value` (plus the `polydb` command); the rest moved under `internal/`. Public APIs no longer show internal types: `Embed` is unexported (tests in the module reach it through internal/hook), `WithTrace` gives text, a `Blob` reads through a public `BlobSource` (the client's own source carries the lease token, replacing NewLeasedBlob/Token/SplitParams), MetaOf/PropsOf moved into the client. `client.Dial` returns `*Conn` (also fixes a non-nil DB on error); `polydb.Version()` replaces `client.Version`. Promises in docs/compatibility.md: data, backups and exports readable by any later 1.x; Rhizome adds only contextual keywords; error codes stable; protocol minors additive; interfaces may gain methods (BlobSource excepted). |
| 2026-11-25 | Documentation (Phase 7 step 5) | README.md and docs/: getting started, concepts (with an SQL comparison), a Rhizome tour (including metadata), the CLI and every setting, embedding and client from Go, operations, compatibility, FAQ with every error code, glossary, and a map with reading paths. Every ```rhizome block runs in TestDocs (fresh database per page; `error` blocks must fail, `norun` skipped) and TestDocLinks checks links and anchors. Found on the way: unique-constraint errors now name the field; protocol spec's connection-limit code is `limit`; `role` and `where` are reserved, so the FAQ explains backticks. |
| 2026-11-25 | Database metadata (Phase 7 step 6) | Asked for by the user. Stored in the database's own store (meta key `database`), so backups carry it all, owner and creation time included. `create database` records `::created` and `::owner`; `alter database d set doc = …, ::labels ±= …, ::props ±= …, ::props.key = …` needs admin on d, runs outside transactions; `::name`, `::created`, `::owner` read-only. Read as `database::x` in any expression (current metadata, even in `as of`), `describe database d`, and new `show databases` columns (owner, created, labels, doc). Exports carry doc, labels and props in the header; import merges (doc replaced if given, labels added, export's props win), keeping the target's owner and creation time. |
| 2026-11-25 | Phase 6 follow-ups (Phase 7 step 7) | Measured first. Import didn't slow much with size (−5% to 400k); it was single-threaded and ~25% costlier per entity than a load. Found and fixed: (1) a transaction's write buffer merged every 512 new keys into one sorted list, copying it whole each time (quadratic per large transaction, and much of the GC load): now sorted runs merged like a binary counter, each key copied ~log n times (load +20%, import +14% single-threaded); (2) import batches commit on 4 workers while the reader decodes, with a barrier before relations; a failure keeps the batches that committed and reports their count. (3) Range queries re-checked conditions the index range already held and, as both bounds read the same field, loaded the whole entity: conditions an index holds exactly (plain int/text/date/time/duration/bool key, same-type short values, every part of the condition used) are skipped on its rows, explain says `, exact`; the graph remembers the last single field read. 1M on disk: range 100 rows 448 → 6,906 q/s, equality 12.6k → 18.0k q/s, import 19.7k → 38.6k/s; others unchanged. |
| 2026-11-25 | Release-candidate pass (Phase 7 step 8) | Every fuzz target 1 min (18, no failures), crash/fault/kill tests ×10, index-build crash 40 rounds, planner differential 20 rounds, full race suite, vet and builds for linux and darwin, `go mod tidy -diff` clean and `go mod verify`, a trial release (1.0.0-rc.1) with README and CHANGELOG in the archives. CHANGELOG.md written for 1.0.0 (unreleased): features by area, known limitations, plans after 1.0. Open for the release: a LICENSE (the owner's choice) and the release date. |
| 2026-11-25 | v1.0.0 release (Phase 8) | User chose the MIT license, a public GitHub repository and pushing master only (phase branches stay local; their history is in master). Tag `v1.0.0` (annotated) on the phase-7 merge; archives built from the clean tagged tree; checked as a new user would (download, checksum, run; `go install …@v1.0.0`). |
| 2026-11-25 | Pause post-1.0 work to try out v1.0 | User agreed: use v1.0 in real projects before starting 9P, inference rules or the deferred storage work. Several of those were deferred "until a workload needs it", and real use finds the bugs, rough edges and doc gaps that tests miss. Fixes go out as 1.0.x/1.1; the order of the After v1.0 list is decided from what is found. |
| 2026-12-08 | json formats convert by declared type (1.1 step 2) | Chosen over only refusing such fields at `define`: typed dates in documents are useful (when a source was retrieved, say), and it extends the decimal precedent. ISO strings become `date`/`time`/`duration` and arrays become sets where the shape says so; the stored text is unchanged; types with no JSON form are refused at `define` |
| 2026-12-08 | Per-row costs (1.1 step 1) | Profiled on the trial project's database; garbage collection was over half the CPU. Found and fixed: (1) rows from a text index ran `search()` again, loading and tokenizing every match, though the index follows the same rules (FuzzSearch now checks the index alone; a new test covers a transaction's own writes); (2) a `follow` loaded the whole entity it reached to check its kind: `Tx.EntityKind` reads only the entity record; (3) it loaded every relation record even when nothing used the properties: `Tx.Edges` reads the adjacency keys alone, used when the step neither filters on nor binds the relation; (4) the graph cache loaded an entity whole on its second visit: the first visit now notes only the kind, later ones keep the fields read, and an entity loads whole after four; `::id`/`::kind` don't load; (5) relations bound to a variable were evicted at 16,384 and reloaded by later steps: kept for the statement and counted with the rows against `max_memory`. Trial probes: search of 34,851 matches 406 → 40 ms, follow of 12,442 279 → 38 ms, follow and show 291 → 87 ms, follow-group-sum over 105,225 2.6 → 0.9 s. BenchmarkQueries (new follow, follow_show, follow_sum and search_common cases): follow 1.5–2.6×, common-word search 4.8×, top 1.9–2.6×, unindexed scans unchanged (first tries cost scans 5–10% until the first visit went back to noting only the kind) |
| 2026-12-08 | json formats convert by declared type (1.1 step 2) | Strings at `date`, `time`, `duration` and `id` places are read with `value.ParseLiteral`, the same function text literals written to fields now use, so the two can't drift; arrays at `set` places become sets; `map<date, …>` keys and unions (first alternative that parses, unless the union offers text or any) follow. Changed from the plan: `id` is converted rather than refused, since §10.1 already reads text literals as ids; `queue.fifo/lifo/ring` already accepted JSON arrays; and types with no JSON form are a warning at `define format`, not an error, because 1.x promises to import any earlier export, and a 1.0 format with an optional `bytes?` field holds valid documents. No stored document changes meaning: no JSON string could fill these places before |
| 2026-12-08 | JSON forms for more types (1.1 step 2, extended) | Following the usual JSON conventions (Protocol Buffers' JSON mapping, OpenAPI `format: byte`, Go's encoding/json): `bytes` and `image` from base64 (standard or URL-safe, padding optional; images checked as on any write), `pair` from a `[key, value]` array, map keys as the key type (numbers and bools from their text form, no surrounding spaces). Still no JSON form, by choice: `ref` (a reference in document text can't be kept checked; `id` says honestly that it isn't), `doc` (a record shape does the job without a second parse), `queue.priority` (no convention), composite map keys. The warning for those names the alternative and is given where users see it: `define format`, `define`/`alter kind` and `define`/`alter relation` for fields using the format at any depth, and `show formats`. `show formats` gives it as a warning, not a new column, since 1.x keeps a statement's result the same |
| 2026-12-08 | Small fixes (1.1 step 6) | `alter kind K set history [keep d]` / `drop history` (`history` is reserved, so `drop history` can't be a field). The engine already re-derived each field's history from the kind on alter, but turning a kind's history on didn't list existing entities in `keys.HistKind` or baseline the fields they added, so `as of` lost entities created before the change: fixed with the change. Parameters convert on writes exactly as literals (§10.1), safe because every execution is checked with its own parameter values; only scalars, so a list parameter isn't converted element by element. Relation property defaults apply on `relate` and backfill on `alter relation … add`, as kinds do |
| 2026-12-08 | Purge one entity's history (1.1 step 5) | Both forms: `delete x purge history` and `purge history of x`, also as pipeline steps, so an erasure can find the person by email. Admin on the database, checked in the executor so every form and transactions are covered; logged through `Options.OnPurge` after commit only, without values. Removes `keys.HistoryEntity`, the life record and the `HistKind` entry, and marks blobs for the collector. A current entity's history restarts from its current values with a life record created now, so `as of` before the purge finds nothing rather than an entity with empty fields; deleting an entity of a kind without history now removes a life record too, which only a purge can have left. Not covered, and said so in the spec: backups and exports made before, and the LSM files until compaction rewrites them (`CompactAll` exists but no statement runs it) |
| 2026-12-08 | `compact database d` (1.1 step 5, added) | A purge leaves the removed versions in LSM files until compaction reaches them, unbounded for cold data, and large values in blob segments the collector rewrites only when mostly garbage. `compact database` seals the active blob segment, runs the collector rewriting every sealed segment with any garbage (live entries plus headers less than the segment size), then `CompactAll` (flush, so the WAL segments go too, and every level into the last, dropping tombstones). Synchronous like backup, admin on the database, not in a transaction. Collections are now serialized by a mutex, since compact can run beside the hourly sweeper. A test reads every file on disk: a purged note and photo are there before and gone after; with a purge alone they stay |
| 2026-12-08 | A limit ends work early (1.1 step 3) | A limit before any step needing all rows (sort, group by, distinct, union, bind, data step, aggregate) streams the steps before it a row at a time: the source (`openSource` returns a run func; the planned path emits rows directly unless permuted/top, which still collect and sort) and every follow (emit returns an error, `errEnough`, that stops hops). Kept ordered as before so results match: a random test compares streamed and full runs over 400 pipelines, planner on and off (643 match, 0 differ; 2 errors only the full run reaches, as the planner already allows). Benchmarks on 20k people: scan+limit 25.7→1.3 ms, follow+limit 2.1→0.08 ms, search+limit 3.8→3.5 ms because the text probe materializes and sorts all postings during planning; left for step 4 (top-N ranked search). `NoStream` in query.Context for tests; trace gives streamed steps a negative time, shown blank in explain analyze |
| 2026-12-08 | Ranked full-text search (1.1 step 4) | `score(v.f, q)`: BM25 (k1 1.2, b 0.75, Lucene idf), summed over the positive items; a prefix counts per matching word, a phrase per start; exclusions add nothing; no filtering (0 without the words). Needs a text index on the field (the first), checked at run time. Lengths: a text index marked Scored (catalog flag appended optionally, so 1.0 catalogs read unchanged) stores per entity and field an entry for the empty word holding the length in words; indexes from 1.0 still answer search(), and score() asks for a rebuild (RebuildIndex sets the flag). No automatic migration, so upgrading never takes an index out of service. Corpus (N, avglen) from kind statistics (statsVersion 2 adds word totals from the length entries; stale when a scored index became ready after the sample), else an exact scan of the length entries; df exact from postings. In-memory running totals were rejected: every path writing index entries (save, builder, rebuild, drop) would need to keep them, and snapshots would race. One scorer per statement (graph.scoring) so the ranked path and per-row score() agree bit for bit; the arithmetic lives once in fulltext.Scorer. Ranked top-N (rankN): text path + `sort score(same) desc [, more] | [skip] limit` → TextRank scores all matches from postings and lengths (point reads under a tenth of the corpus, else one pass), sort by (score desc, ID), bind until n clean rows (ties read only when more sort keys follow), the sort step orders them. Verified: hand-computed BM25 in search.rhz, a random comparison of 300 ranked queries against scoring each text (planner off), FuzzSearch extended to scores (246k runs), an engine test for 1.0 indexes, rebuild, restart, updates and stats. 20k people: common word top 50 21.9 → 3.2 ms (disk 25.6 → 6.0), rare 1.9 → 1.2 ms. Found on the way: matched IDs were sorted with value.Compare; bytes.Compare makes every indexed search faster (common word 3.8 → 2.2 ms, with a limit 3.1 → 1.5 ms). The probe keeps its matches so ranking doesn't read the postings twice |
| 2026-12-08 | 1.1.0 release-candidate pass | Every fuzz target 1 min (19), crash/fault/kill tests ×10, index-build crash 40 rounds, planner, stream and rank comparisons 20 rounds, full race suite and vet on Go 1.27.4 (all earlier runs here were on 1.26.0), builds for linux and darwin, `go mod tidy -diff` and `go mod verify`, a trial 1.1.0-rc.1 build. Found and fixed: FuzzBlock: an entry's huge shared length went negative and panicked instead of reporting the block corrupt (from 1.0; needs a malformed block with a valid checksum); `score()` wrapped engine errors in a second `unsupported` ("unsupported: unsupported: …") and hid their codes. Added TestCrashCompact: `compact database` under a power cut. Checked downgrade: 1.0.3 refuses a data directory with a text index defined by 1.1 ("definition has 1 extra items") and resamples v2 statistics; nothing else stored changed; the CHANGELOG has an Upgrading note. The public `value` package gains `ParseLiteral`, `JSONUnreadable`, `JSONFormatProblems`, listed in the CHANGELOG. A checkout reports 1.1.0-dev. Releases are built with Go 1.27.4 (`GOTOOLCHAIN=go1.27.4`) |
| 2026-12-08 | Trial spike rerun against the 1.1 candidate | Same database (built by 1.0.3) and machine, 1.0.3 and 1.1 each on a copy: every catalog query returns the same rows; p95 2.5 s → 955 ms (1), 111 → 4.8 ms (2a), 7.8 → 2.2 s (2b), 304 → 94 ms (4), 1.36 s → 504 ms (10), the rest 1.3–5× faster. Ranked and paged variants 5–103 ms. On the database built by 1.0.3, `score()` asked for `rebuild index`; six rebuilds took about 13 s, then ranking 34,851 matches for the best 5 took 46 ms. Upserts, database builds over the socket and the switch unchanged. 1.0 frictions 2–6 confirmed fixed against the trial's schema. Found and fixed: `compact database` left the write-ahead log out of its sizes (a fresh 82 MB database reported 63 → 79 MB); now counted (`wal.Log.Bytes`, `lsm.Metrics.LogBytes`). Operations guide: purging someone deleted earlier takes two steps (an `as of` query can't change data): their ID as of a time they existed, then `purge history of $id`. Reworded "ref target … is not a K" to "is not of kind K" |
| 2026-12-08 | v1.1.0 release | User approved the release after the trial spike rerun. CHANGELOG dated; master fast-forwarded to `v1.1` (pushing master only, as for 1.0); annotated tag `v1.1.0`; archives built from the clean tagged tree with Go 1.27.4 (`GOTOOLCHAIN=go1.27.4 scripts/release.sh 1.1.0`) |
| 2026-12-13 | 1.1.1 fixes from a review against the goals | Image parts (`p.photo.width`, `format`, `height`, `data`), specified in types.md §5 but never implemented: read in the checker's `member` only, so they can't be assigned; a large image's header is read without loading it; `.format` parses although `format` is a keyword. `follow`/`match` nodes that reach only fields warn instead of silently matching nothing (results unchanged; never for fields of kinds the user can't read). Docs: `value.RegisterFormat`, `null` scanned into `any` (kept as `value.Null`: changing it would break 1.x programs) |
| 2026-12-13 | Five improvements approved after the review | Graph reachability and shortest paths, `relate` in pipelines, hash joins, faster totals, and large collections by item; everything else after v1.0 stays paused. Unreleased work goes on the `development` branch, not on branches named for versions |
| 2026-12-13 | `shortest` | `follow shortest` / `match shortest`: breadth first, each node once by one shortest path, no depth limit for `*`. A contextual word, so a kind named `shortest` still works. Chosen over changing `*~>`, whose one row per path must stay |
| 2026-12-13 | Hash joins | Chosen by the planner for equalities with no index when the inner side is scanned; same rows and order as the nested loop (a random test compares them). Keys treat refs as IDs and all numbers as one class. Rows a filter drops no longer count against memory |
| 2026-12-14 | Faster totals | A transaction cursor walks the snapshot when keys are read in ascending order, and falls back to lookups, waiting longer each time, when they turn out sparse. Aggregates are worked out as rows pass. 1M rows: sum and avg 8.3 → 2.3 s, group by 9.7 → 4.1 s |
| 2026-12-14 | Collections stored item by item | Queues, sets and maps over 1,000 items or 64 KiB; back to one record at half. Lists and arrays stay whole (often vectors; positions shift). Items are found by an ID in the field's record, a sixth element that older versions refuse; the directory's format moves to 2 only when first needed, so a directory without large collections still opens in 1.1. Values above the engine stay whole, so nothing else had to change; the paths that matter bypass that (Push, Pop, EditItems, FieldItems). Tested by running random statements against an engine storing by item and one storing whole, the whole suite at a threshold of 2, and crash tests. 100,000 items: push 60 ms → 45 µs; whole reads about 5× slower. Found on the way: permission checks loaded whole entities; reads during a background alter panicked on collections |
