# Changelog

PolyDB follows [semantic versioning](https://semver.org); what each kind
of release may change is in [compatibility](docs/compatibility.md).

## 1.2.0-rc.1 (2026-12-14, release candidate)

A candidate for 1.2.0, to try before it becomes final. 1.1.0 stays the
version to use where it matters. Try this one on a copy of your data:
what is new here may still change before 1.2.0, syntax included, if
trying it shows a better way. What worked in 1.1 is covered by the usual
[promise](docs/compatibility.md).

### Upgrading

This version reads data directories, backups and exports from every
earlier 1.x as they are. Three things are stored that earlier versions
can't read: queues, sets and maps of more than 1,000 items (or 64 KiB),
which are now stored item by item, indexes on set and list fields, and
inference rules. The first time one is written, the data directory moves
to format 2, which earlier versions refuse to open (`… holds data in format
2, which this version doesn't read`), and so do backups made from then
on. Exports with rules or such indexes can't be imported there either.
So take a backup before upgrading if you might go back. Without any of
them, nothing changes and earlier versions still open the
directory. Text indexes are as in 1.1.

### Added

- **Inference rules** work out relations from a query: `define rule
  coauthors as find … | infer a ~coauthor{papers: count()}~> b`. `run
  rule coauthors`, or `run rules` for all in the right order, adds,
  changes and removes only what differs, and never touches relations made
  by hand; `r::rule` tells which rule made one. Also `alter rule`, `drop
  rule` (with its relations), `show rules`, `describe rule`.
- **`upsert`** creates an entity, or changes the one with the same value
  in a unique field or index: `upsert Person on npi { npi: $npi, name:
  $name }`. Add `update set …` to say what changes, or `keep` to leave an
  existing one alone. An upsert that changes nothing writes nothing.
- **`create` and `upsert` as a pipeline's last step**, once per row.
- **Indexes on sets and lists**: `define index person_tags on
  Person(tags)` answers `"vip" in p.tags`, `has` and `contains`, also
  together with another field (`on Person(tags, age)`) and in joins.
- **Queries inside expressions.** "Has no match" is now direct: `where
  not exists(p ~wrote~> Paper x where x.year > 2020)`. `exists(find …)`
  tests any query, `(find … | show avg(q.age))` is its value, and
  `p.city in (find …)` looks in its results. They can read the variables
  of the query around them.
- **Shortest paths and reachability.** `follow shortest p ~knows*~> f`
  reaches each node once, nearest first, by a shortest path, instead of
  giving a row for every path; `follow shortest path r = …` binds the
  path, and `match shortest path r = a ~knows*~> b` finds one between two
  variables. `*` has no depth limit here.
- **`relate` as a pipeline's last step** links the entities of every row:
  `find Task t, Person p | where t.email = p.email | relate t ~assigned~> p`.
  A variable holding a reference (`let b = p.boss`) now names the entity
  it refers to in data steps.

### Changed

- **Many workers can share a queue, a counter or a table of tasks.** A
  data statement outside a transaction no longer fails with `conflict`
  when another session changes the same data: it runs again by itself,
  in line. With 8 workers on one queue, pops went from 600 a second (and
  9,000 conflicts) to 6,000, and to 14,000 with 64 workers. Claiming a
  task through an index (`find Task t | where t.status = "pending" |
  limit 1 | update …`) went from 45 a second to 5,700 with 100,000
  pending, and no longer slows down as tasks are done.
- **Scripts that bind many `@handles` are fast.** Each statement copied
  all the session's handles; now it doesn't. Creating and relating
  10,000 entities with a handle each went from 29 s to 0.3 s.
- **`limit` and `sort … limit` stop earlier**: a lookup that gives every
  key of an index a value, and a scan, read only as many entries as the
  limit needs, and rows that tie on the sort key aren't all read.
- **Data changed very often is read faster**: a scan no longer steps
  through every old version of a key still in memory.
- **Large queues, sets and maps change fast.** With 100,000 items, a
  `push`, a `pop`, `m["k"] = 1` or `s ++= {5}` takes about 45 µs instead
  of 60 to 90 ms, because only the items it touches are written. So does
  changing another field of the same entity. `len`, `peek`, `m["k"]` and
  `x in s` on a field read only what they need (about 15 µs, from 3 to
  15 ms). In exchange, writing or reading such a collection whole is
  slower: showing a queue of 100,000 takes 15 ms instead of 3, and
  setting one 190 instead of 80. Lists and arrays are stored whole, as
  before. A `check` that mentions the field, or history on it, still
  reads or copies all of it on each change.
- **Permission checks, `::metadata` and kind tests read only an entity's
  header**, not all its fields, so they no longer slow down with large
  fields.
- **Joins on values without an index are fast.** `find A a, B b | where
  a.n = b.n` reads each kind once and matches by hash, instead of reading
  B again for every A: 200 rows against 200,000 take 1.6 s, where it took
  36 s and then failed. `explain` says `match … by hash`. An index is
  still better when few rows are wanted.
- **Totals and filtered scans are 2–3× faster**, and need far less
  memory. Fields read in entity order come from one pass over the data
  instead of a lookup each, and aggregates keep running totals, not the
  rows. Over a million entities, `show sum(b.n), avg(b.n)` takes 2.3 s
  instead of 8.3, and a `group by` into 1,000 groups 4.1 instead of 9.7.
  A cross product that is only counted now runs instead of reaching the
  memory limit: set `statement-timeout` to bound long statements.
- **Rows a `where` drops no longer count** against the statement's
  memory, so a long scan or join that keeps little doesn't fail with
  `limit`.

### Fixed

- A transaction that began at the very moment a definition change was
  being committed could, rarely, write data following the old
  definition.
- **Reading an entity with a list, set, map or queue while its kind was
  being altered in the background** could panic: a server answered
  `internal`, and a program embedding PolyDB could crash. Kinds of over
  1,000 entities are altered in the background.
- **The parts of an image can be read in queries**, as the spec says:
  `p.photo.format`, `p.photo.width`, `p.photo.height` and
  `p.photo.data`. Before, they were a `type` error. The format and size
  of a large image are read from its header, without loading it.
- **Following relations that lead to a field** with a pattern that names
  an entity (`follow p ~mentions~> x`) matches nothing, which looked like
  missing data. The result now has a warning that says to write
  `x.title`.
- Using an aggregate after a `let` that had already aggregated the rows
  (`let n = count() | show n, count()`) made the checker panic: a program
  embedding PolyDB could crash, and a server answered `internal`. It is
  now a `syntax` error that says what to write.
- The spec named a function that isn't public for adding base document
  formats in Go: it is `value.RegisterFormat`. The embedding guide now
  says that a `null` scanned into an `any` is `value.Null`, not `nil`.

## 1.1.0 (2026-12-08)

### Upgrading

1.1 reads data directories, backups and exports from 1.0 as they are.
One change to how data is stored: a text index defined, or rebuilt,
by 1.1 also stores each text's length, for ranking (see ranked
full-text search). Once a database has such an index, 1.0 refuses to
open the data directory (`catalog: <index>: definition has 1 extra
items`) rather than misread it. So take a backup before upgrading if
you might go back to 1.0. Text indexes from 1.0 are left as they are
until you rebuild them.

### Added

- **Ranked full-text search.** `score(d.body, $q)` rates how well a
  text matches a search query (BM25: rare words and short texts weigh
  more), for `sort score(d.body, $q) desc`. Right before a `limit`,
  the text index ranks every match from its entries and the query reads
  only the best: the top 50 of 2,500 matches in 3.2 ms instead of 22 ms
  scoring each text. Text indexes store each text's length for this:
  ones defined before 1.1 keep working for `search()`, and `score()`
  asks for `rebuild index name` once. Statistics are sampled again
  after the upgrade, to add the texts' average length.
- **Purging one entity's history**, for erasure requests that can't wait
  for retention: `delete @p purge history` deletes an entity with its
  history, and `purge history of x` removes the history of an entity
  deleted earlier, or of a current one (whose history then starts again
  from its current values). Both work as pipeline steps, need admin on
  the database, and are logged by the server (user, database, entity ID,
  versions removed; never values). Backups made before still hold the
  removed versions.
- **`compact database d`** removes deleted data from the database's
  storage files now, which background compaction may otherwise take long
  to reach: run it after a batch of purges. It rewrites every blob
  segment holding unreferenced large values and compacts the key-value
  store, and needs admin on the database.
- **`default` on relation properties**, as on kind fields: used when
  `relate` doesn't give the property, and given to existing relations
  when `alter relation … add` adds a property with one. The spec already
  said properties take the same options as fields, but a default was
  refused.
- **Parameters convert on writes as literals do.** A text parameter
  written to a `doc<F>`, `time`, `date`, `duration` or `id` field is
  parsed as that type, and an ID parameter written to a `ref` field
  becomes a reference (its target checked as usual). Before, these needed
  `cast($p as doc<F>)` or a client-side `Ref` value.
- **`alter kind K set history [keep d]` and `alter kind K drop history`**
  turn a kind's history on, change its retention, or turn it off; before,
  only a field's history could be changed after `define kind`. Turning it
  on records each entity's current values (fields it added itself
  included), so reads `as of` a later time also find entities deleted
  since.
- **Formats based on json read values as their fields declare them.**
  A JSON string in a `date`, `time`, `duration` or `id` field is read as
  that type, written as the text literal would be (`"2026-12-08"`,
  `"1h30m"`), and a JSON array in a `set` field as a set. Before, no
  document could fill such a field. So `f.src->retrieved` is a date that
  compares with `d"2026-12-01"`. A string in another form is an error
  that names the field. Also read: `bytes` and `image` fields from
  base64, `pair` fields from `[key, value]` arrays, and map keys as the
  map's key type (`{"1": "a"}` fills a `map<int, text>`). Stored text
  is unchanged, and documents that were valid before read the same.
- A warning for the few types JSON has no form for (`ref`, `doc`,
  `queue.priority`, maps keyed by pairs, records or arrays), which a
  document can only leave out. It names what to declare instead, and
  comes from `define format`, from `define kind`, `alter kind`, `define
  relation` and `alter relation` when a field uses such a format, and
  from `show formats`.
- Package `value`: `ParseLiteral` reads text as a time, date, duration
  or ID the way a literal written to such a field is read;
  `JSONUnreadable` and `JSONFormatProblems` list the places in a shape
  or format that no JSON value can fill.

### Changed

- **Searches through a text index are faster**: sorting the matches
  compared IDs generically; a common word's 2,500 matches now take
  2.2 ms instead of 3.8.
- **A `limit` with no sort before it stops the work early.** The
  steps before it (`where`, `follow`, `let`, `show`, `skip`) run a row
  at a time, and the source and each `follow` stop once the limit has
  its rows, so `find … | where … | limit 50` reads until it finds 50
  matches instead of reading everything first: 16–20× faster on a
  20,000-entity scan, 26× on a follow. Rows and order are unchanged.
  As with the planner, an error that only a row past the limit would
  have raised no longer happens. `explain analyze` marks such steps
  `(streamed with the source)`. A search with a limit still reads
  every match from the text index (see ranked search).
- **Faster queries that follow relations or search text.** Results
  are unchanged; only less is read:
  - Rows a full-text index finds aren't checked with `search()` again,
    which loaded and re-tokenized the text of every match: a search
    matching many entities is about 5× faster (9× on 35,000 matches).
  - A `follow` checks the kind of the entity it reaches without
    loading its fields, and when it neither filters on nor binds the
    relation, it reads where relations lead from the adjacency index
    without loading each relation: 1.5–2.6× faster.
  - A query reads only the fields it uses of the entities it visits
    more than once, loading an entity whole only once it has read
    several of its fields; `::id` and `::kind` no longer load the
    entity, and `sort … limit` over many rows is 2–2.6× faster.
  - Relations a `follow` binds to a variable are kept for the rest of
    the statement, so properties read after a `group by` or `sort`
    aren't loaded again. They count, with the rows, against the
    statement's memory limit.

### Fixed

- A storage table block with a malformed entry, but a valid checksum,
  could make reading it panic instead of reporting the table corrupt.
  Disk damage is caught by the checksum first, so this needed a block
  written wrong. Found by fuzzing.

## 1.0.3 (2026-12-05)

### Fixed

- **A database could fail to open after a disk error.** If syncing
  the storage manifest failed while a flush or compaction recorded its
  new tables, PolyDB deleted those tables even though the record could
  still reach the disk. The next start then failed with "table … file
  does not exist". The tables are now kept, and startup removes any
  that the manifest doesn't list. Found by the fault-injection test in
  the new CI; a new test covers every failed manifest sync.

## 1.0.2 (2026-12-05)

### Added

- Continuous integration: `go vet` and the full test suite with the
  race detector run on Go 1.26 and Go 1.27 for every push to `master`
  and every pull request.

## 1.0.1 (2026-12-05)

### Fixed

- **A bug in one request no longer stops the server.** A request that
  panics now gets an `internal` error, the panic is logged with its
  stack and the query, and only that client's connection closes (after
  its other requests finish, with GOAWAY code `internal`). Before, it
  stopped the whole server.

### Documentation

- The FAQ explains *write skew*: two transactions that each keep a
  rule across several entities can both commit and break it together.
  It shows which rules PolyDB protects and how to protect your own.
  Concepts and the Rhizome tour link to it.

## 1.0.0 (2026-11-25)

The first release. Everything below is new.

### Data

- **Entities, kinds and fields.** Entities with permanent IDs, metadata
  (created, updated, version, owner, labels, props) and documented
  fields that have their own IDs. Kinds describe fields with types,
  `unique`, `default`, `check` and optional (`?`) fields; kinds are
  extensible (entities may `add` fields of their own) or `closed`, and
  entities may have no kind at all.
- **Relations.** Named, directed links between entities or fields, with
  their own IDs and properties, indexed both ways. Relation types are
  optional and add endpoint kinds, `max in` / `max out` limits and
  `on delete cascade | restrict`.
- **Types.** `bool`, `int`, `bigint`, `float`, exact `decimal(P,S)`,
  NFC-normalized `text`, `bytes` with a media type, `image`, `time`,
  `date`, `duration`, `id`, `ref<Kind>` (with `on delete dangle |
  restrict`), `doc<json|xml|csv|tsv>` with typed derived formats and
  `->` paths, `list`, `array`, `set`, `map`, `pair`, `record`, `union`,
  `any`, and FIFO, LIFO, ring and priority queues with blocking `pop …
  wait`. No silent conversions; a total, deterministic order of values.
- **History.** Opt-in per field or kind, with retention (`history keep
  90 * 24h`), `history @x.field` and `find … as of t"…"` queries, and a
  background sweep.
- **Database metadata.** Owner and creation time, plus a note, labels
  and props that a database's administrators set with `alter database`
  and queries read as `database::…`.

### The Rhizome language

- One language for definitions, data, queries, transactions, security
  and introspection. Queries are pipelines: `find`, `where`, `follow`,
  `match`, `let`, `group by`, `having`, `sort`, `distinct`, `skip`,
  `limit`, `show`, `bind`, `union`, ending if wanted with `update`,
  `delete`, `unrelate`, `push` or `pop` applied to every row.
- Graph patterns: directions, alternatives, any type, bound relations,
  property filters, multi-hop (`*1..3`) paths that never revisit an
  entity, and whole-path variables.
- Full-text search with `search(field, "query")`: words, phrases,
  prefixes, exclusions and `OR`, case- and accent-insensitive.
- Parameters (`$name`), session handles (`@name`), aggregates, and
  functions for text, numbers, time, collections, queues, graphs and
  documents.
- `describe`, `show` (kinds, relations, indexes, stats, alters, users,
  sessions, limits, slow queries and more), `explain` and `explain
  analyze`. Errors have stable codes, positions and suggested fixes.

### Storage

- A write-ahead log and LSM tree per database, with crash recovery,
  checksummed files and snapshot isolation (MVCC). Commits are durable
  by default; `relaxed` durability for bulk loads never loses part of a
  commit.
- Large values (over 16 KiB) in content-addressed, append-only blob
  segments, streamed in and out without being held in memory, with
  garbage collection that respects snapshots, history and uploads.
- Background `alter kind` for large kinds, and `rebuild index`.

### Indexes and queries

- Value, multi-field, unique, document-path and full-text indexes,
  built in the background.
- A cost-based planner using sampled statistics (`analyze kind`):
  index ranges and lookups, join ordering, early stops for
  `sort … limit`, and index ranges that answer conditions exactly so
  rows aren't checked again. Plans never change results.

### Server, protocol and security

- `polydb serve`: a binary, multiplexed protocol over TLS 1.3 (TCP port
  7377) and Unix sockets, with streaming results, cancellation, flow
  control, compression and keepalives.
- Logins by SCRAM-SHA-256 with channel binding, by 9auth key, or by
  operating-system user on the Unix socket. Servers are trusted by
  fingerprint (pinned or trust-on-first-use) or by a CA certificate.
- Users, roles, and `read`, `write`, `relate`, `define` and `admin`
  permissions on the server, a database or a kind; entities of kinds a
  user can't read are invisible.
- Resource limits: statement time and memory (as session ceilings),
  connections in total and per user, open transactions, upload size
  and a per-user upload quota; `show limits`.
- A slow-query log with each statement's plan.

### Operations

- Online `backup database` and `restore database` (and `polydb restore`
  offline), checked file by file.
- `export` and `import` of databases (JSON Lines or native), query
  results (also CSV, Graphviz DOT and JSON graphs) and users,
  permissions and keys, streamed both ways, with `with new ids` to copy.
- A configuration file (`polydb serve --config`), release archives for
  Linux and macOS on amd64 and arm64 with checksums, an example
  configuration and a hardened systemd unit.

### Go packages

- `polydb`: the application interface (`DB`, `Tx`, `Rows`, `Stmt`,
  `RetryTx`, typed `Scan`) and an embedded database
  (`polydb.Open`, `polydb.OpenMemory`) with streaming uploads.
- `client`: the same interface over the network (`client.Dial`).
- `value`: PolyDB's value types.
- Everything else is internal; see [compatibility](docs/compatibility.md).

### Tools and documentation

- The `polydb` command: an interactive shell with parameters and
  transactions, scripts, `init`, `export`, `import`, `restore`,
  `whoami` and `version`.
- A README, a getting-started guide, concepts, a language tour, guides
  for Go, the CLI and operations, an FAQ and a glossary; every example
  in them is run by the tests. Full specifications for the types, the
  language and the protocol.

### Known limitations

- One server is one machine: no replication or partitioning yet.
- A query reads one database; text sorts by code point (no
  language-aware collation); search has no stemming or relevance
  ranking yet.
- Kinds have no inheritance; relation types set maximums, not minimums.
- Metadata can't be indexed.
- Large lists, sets and maps are stored whole, not element by element.

### Planned after 1.0

- A 9P interface for browsing databases as files, a terminal UI,
  replication and partitioning, inference rules, and storage layouts
  tuned to real workloads.
