# Rhizome Language Specification

Status: **Agreed** (2026-11-22)
Related: [plan.md](../plan.md) section 3, [types.md](types.md)

Rhizome is PolyDB's language for defining, changing, querying and inspecting data. A single language covers schema, data, graph traversal, queues, transactions, security and introspection.

### Style decisions (agreed 2026-11-21)
- **Queries are pipelines.** Steps are joined with `|` and read top to bottom. A `match` step handles complex graph shapes.
- **Edges use tilde arrows:** `~type~>` outgoing, `<~type~` incoming, `~type~` either direction.
- **Keywords are lowercase only.** Names are case-sensitive.
- **Statements end with `;`.** Comments are `//` and `/* */`. The REPL adds the `;` itself when you press Enter on a complete statement. To continue a pipeline on the next line, end the line with `|`; an empty line runs whatever has been typed. Unterminated text, raw text and comments continue onto the next line.

---

## 1. Lexical structure

### 1.1 Source text
- Source is UTF-8 and is NFC-normalized before parsing (types.md §4.6). Invalid UTF-8 is a syntax error.
- Whitespace (space, tab, newline) separates tokens and has no other meaning.

### 1.2 Comments
```
// to end of line
/* block comment, can span lines; does not nest */
```

### 1.3 Names
- **Identifiers** (kinds, fields, relation types, variables, databases, users, roles, formats, indexes) follow types.md §14: a Unicode letter or `_` first, then letters, digits or `_`, up to 255 code points. They are case-sensitive: `Person` and `person` are different.
- A name that clashes with a keyword, or contains other characters, can be written in backticks: `` `order` ``, `` `first name` ``.
- **Conventions** (not enforced): kinds in `PascalCase`; fields, relations and variables in `snake_case`.

### 1.4 Special prefixes

| Prefix | Meaning | Example |
|---|---|---|
| `@` | session handle: a named reference kept for the current session only (decided: no persistent entity names in v1; `@@` is reserved for them later) | `@alice` |
| `#` | ID literal | `#01JD8X3K7M0000Q2W5ZB9N4T6R` |
| `$` | parameter supplied by the client | `$min_age` |
| `::` | metadata access | `p::created`, `p.name::doc` |

### 1.5 Keywords
Keywords are reserved and lowercase only:

```
alter and as asc begin between bind by cast commit create database default
define delete desc describe distinct doc drop exists explain false find follow
for format from grant group has having history if in index inf infer is keep kind
let limit match matches nan not null of on or password pop priority push read
relate relation restrict revoke role rollback rule set show skip sort to true union
unique unrelate unset update use user where with write
```

Reserved now for future features (kind reuse and others), so they can't be used as bare names: `derive when then trigger view extends trait`.

**Contextual keywords** are special only in particular positions and can be used as names elsewhere. Examples: `add extensible closed cascade dangle max out path only analyze upsert run`, type names like `text` and `list`, and the `show` targets like `kinds` and `stats`. For example, `max` is an aggregate function in expressions but a limit in `max out 1`. The grammar (§15) marks every keyword: quoted words not in the list above are contextual.

### 1.6 Literals

| Type | Examples |
|---|---|
| bool, null | `true`, `false`, `null` |
| int | `42`, `-7`, `1_000_000`, `0x1F`, `0b1010` |
| bigint | `123456789012345678901234567890n` |
| float | `3.14`, `1e-9`, `2.0`, `nan`, `inf`, `-inf` |
| decimal | `19.99d`, `0.10d` |
| text | `"hello\n"`. Escapes: `\n \t \r \\ \" \u{1F600}` |
| raw text | `` r`C:\no\escapes` ``, can span lines |
| bytes | `x"deadbeef"` (hex), `b64"3q2+7w=="` (base64) |
| time | `t"2026-11-21T14:30:00Z"` |
| date | `d"2026-11-21"` |
| duration | `250ms`, `1h30m`, `-5s` |
| id | `#01JD8X3K7M0000Q2W5ZB9N4T6R` |
| list | `[1, 2, 3]` |
| set | `{"eng", "ops"}` (no colons) |
| map / record | `{name: "Ann", age: 3}`, `{"key with space": 1, 42: "x"}` |
| pair | `"k" => 1` |

- An **unquoted key** in `{k: v}` is a text key; a quoted or computed key is an expression.
- `{}` with no target type is an empty map. Assigned to a `set<T>` field, it is an empty set.
- Arrays, records and queues are written with list or map literals and checked against the field's declared type.
- Because there is no implicit `int` ↔ `float` conversion (types.md §10), `2` is an int and `2.0` is a float.

---

## 2. Model refresher

- A **server** hosts many **databases**. A session works in one database at a time (`use`).
- A database holds **entities** with **fields**, connected by **relations**.
- Relations go from an entity or field to an entity or field. They have a type name, an ID and optional properties.
- **Kinds** (entity schemas), **relation types**, **formats** and **indexes** are optional definitions in the database catalog.

### 2.1 Addressing things

| Expression | Refers to |
|---|---|
| `p` | a variable bound to an entity, field or relation in a pipeline |
| `@alice` | a session handle |
| `#01JD...` | anything by ID |
| `p.name` | the value of field `name` |
| `p.name::id`, `p.name::doc`, `p.name::type`, `p.name::declared` | metadata of the field (`declared` is false for fields this entity added itself) |
| `p::id`, `p::kind`, `p::created`, `p::updated`, `p::version`, `p::labels`, `p::owner` | entity metadata |
| `p::props.source` | a custom metadata property |
| `r.since`, `r::type`, `r::from`, `r::to`, `r::rule` | relation property and metadata (`rule` names the rule that inferred it, null if it was made by hand; §5.5) |
| `database::name`, `database::created`, `database::owner`, `database::doc`, `database::labels`, `database::props.x` | metadata of the database in use (§4) |

`p.name` gives the field's *value*. To use the field itself as a graph node, for example to relate it, write the field path in a relation position (`relate p.address ~located_in~> c`). The parser knows from context that a node is meant.

---

## 3. Statements overview

| Group | Statements |
|---|---|
| Databases and session | `create database`, `alter database`, `drop database`, `use`, `set`, `show databases`, `describe database`, `backup database`, `restore database`, `compact database`, `export`, `import` |
| Definitions | `define kind / relation / format / index / rule`, `alter …`, `drop …` |
| Data | `create`, `upsert`, `update`, `delete`, `relate`, `unrelate`, `push`, `pop`, `run rule` |
| Queries | pipelines starting with `find` |
| Transactions | `begin`, `commit`, `rollback` |
| Security | `create user / role`, `alter user`, `drop user / role`, `grant`, `revoke` |
| Introspection | `describe`, `explain`, `show …`, `history`, `analyze kind` |

Each statement ends with `;`.

---

## 4. Databases and session

```
create database sales;
use sales;
drop database sales;             // needs admin; asks for confirmation in the CLI
show databases;                  // with each one's owner, creation time, labels and doc
describe database sales;         // all of its metadata

alter database sales set doc = "Orders for the EU shop", ::labels ++= {"prod"};
alter database sales set ::props.schema_version = 4;   // needs admin on sales

set timeout = 30s;               // session settings
set max_rows = 10000;
set max_memory = 1073741824;     // bytes a statement may hold: its rows and loaded large values
show limits;                     // this session's settings and the server's limits

backup database sales to "nightly/mon";      // while it runs; needs admin on sales
restore database sales_copy from "nightly/mon";  // creates sales_copy; needs admin
compact database sales;          // removes deleted data from its files now (§10); needs admin on sales

export database sales to "sales.jsonl";          // or without "to": returned as a bytes value
export database sales as native;
import into database sales2 from "sales.jsonl";  // or from $file, an uploaded export
import into database sales from $file with new ids;
export (find Person p ~knows~> Person f) as dot; // also jsonl, native, csv, graph
export security to "security.jsonl";             // users, roles, grants, password hashes
export security without passwords;
import security from "security.jsonl" replace;
```

Queries can't span databases in v1.

**Database metadata.** Like an entity (§2.1), a database has metadata. PolyDB keeps its `::name`, `::created` (the time of `create database`) and `::owner` (the user who created it). Admins of the database may set a `doc` note, `::labels` (a set of text) and `::props` (a map with text keys), for facts about the data as a whole: what it holds, `prod` or `test`, or the version of an application's data layout.

- `alter database d set …` takes one or more of: `doc = <text>` (`null` removes it); `::labels` with `=`, `++=` or `--=` and a set of text; `::props` with `=` or `++=` and a map, or `--=` and a set of keys; `::props.key = <value>`. Values are constants or parameters. It needs `admin` on d, isn't allowed inside a transaction, and `::name`, `::created` and `::owner` are read-only (`constraint`).
- Queries read the database in use's metadata as `database::name`, `database::created`, `database::owner`, `database::doc`, `database::labels` and `database::props` (`database::props.key` for one prop), anywhere an expression goes; a database made before metadata existed has null `::created` and `::owner`. `describe database d` lists it all, and `show databases` adds each database's owner, creation time, labels and doc. Reading needs some permission on the database, like `use`.
- The metadata is stored in the database, so a backup carries all of it and a restored database keeps its owner and creation time. An export carries the doc, labels and props; `import` merges them into the target: the export's doc replaces the target's when it has one, labels are added, and props are merged with the export's values winning. The target keeps its own owner and creation time.

**Limits.** A server bounds what one statement, connection or user may use, so that a heavy query or client can't starve the others (`polydb serve` flags or its configuration file; `polydb.Options` for an embedded database):

| Limit | Default | Enforced |
|---|---|---|
| statement time (`--statement-timeout`) | none | the session's `timeout` starts at it; a session may lower it, only a server admin raise it or set `0s` |
| statement memory (`--max-memory`) | 1 GiB | the session's `max_memory` starts at it, with the same rule. It counts the rows a statement's steps hold (for `sort`, `group by`, `distinct`, its result, and as a source binds them, so a runaway cross product stops early; rows that are only counted or totalled are not held, so `statement-timeout` is what bounds those) and the large values it loads (types.md §13.1) |
| connections (`--max-connections`) | 1,000 | logged-in connections; server admins may go past it so they can always get in. Connections still logging in are bounded the same way |
| connections per user (`--max-user-connections`) | 100 | each user |
| open transactions (`--max-transactions`) | 16 | per session |
| upload size (`--max-upload`) | 4 GiB | each upload (protocol.md §7) |
| upload quota (`--upload-quota`) | 16 GiB | the bytes of a user's uploads not yet expired, used or not |

Going over a limit fails the statement, upload or login with `limit` (or `permission`, for a session trying to raise one); a request option (protocol.md §6) follows the same rules as `set`. `show limits` lists this session's settings and the server's limits. A negative value given to the server means no limit.

**Backups.** `backup database` writes the database as of one commit to a directory, while it keeps taking reads and writes: the key-value store's latest data written as compacted files, the blob segments copied, and a `BACKUP` file listing every file with its SHA-256, written last. History versions are data, so they are in the backup; users, roles and grants are server-wide and aren't. It returns the path, keys, files and bytes. `restore database` creates a new database from a backup, checking every file as it copies it; it never replaces an existing database (drop it first, or restore under another name and switch). Paths are directories relative to the server's backup directory (`polydb serve --backup-dir`, default `<data-dir>/backups`); a backup's directory must not exist yet. On a stopped server, `polydb restore [--database name] dir` does the same from any directory. Embedded programs call `DB.Backup` and `Engine.RestoreDatabase` with any path. A backup records the first format that can hold its data (types.md §13.2), and a version that doesn't read that format refuses to restore it.

**Export and import.** An export is a portable copy, read and written a record at a time, so neither side holds it in memory:

- **Formats:** `jsonl` (JSON Lines, the default: one record per line, values in their JSON form, types.md §12.3) and `native` (the binary value encoding, smaller and faster). Large values are written once each, in pieces, before the first entity using them.
- **A database export** holds the database's doc, labels and props (merged on import, see Database metadata above), its definitions (as `define` statements, run on import like any other), then every entity (ID, kind, metadata, fields, the definitions of fields it added itself) and every relation, as of one snapshot. History versions aren't exported: a backup keeps them.
- **`import into database d`** creates the definitions d lacks; ones it has must be the same, or the import fails naming the difference before writing anything. IDs are kept, and one that exists is an error; `with new ids` gives every entity, field and relation a new ID and rewrites the refs pointing at them (plain `id` values are kept), which copies data into a database that has it. An export may only hold definitions, entities and relations: any other statement in it is refused. Entities and relations are written in batches of transactions, several committing at once (relations only once every entity is in); an import that fails keeps the batches that committed, and says how many entities and relations that is. Ref targets aren't checked, since they may come later in the export.
- **`export (query)`** writes a query's result: `jsonl` and `native` as rows (whole entities and relations as maps), `csv` with a header and plain cells (text as is, numbers, times and IDs in their usual forms, bytes in base64, collections as JSON), and `dot` (Graphviz) or `graph` (JSON: `{"nodes": […], "edges": […]}`) with the result's entities as nodes, labelled by kind and a `name`, `title` or `label` field, and as edges the relations in the result and those between its nodes. A graph names large values without their content.
- **`export security`** holds every user (with password credentials: salted PBKDF2 hashes, never the passwords, but still worth guessing at, so the file is a secret; `without passwords` leaves them out), key fingerprints, roles and memberships, and grants, with kinds by name so they apply to restored or imported databases. **`import security`** creates the users and roles that don't exist and adds memberships and grants; a user that exists keeps its password and keys unless `replace` is given; grants on databases or kinds that don't exist are skipped and counted.
- **Where:** `to "path"` writes a file in the backup directory, which must not exist yet; without it the export is the statement's result, a bytes value the client downloads in pieces (a security export comes from memory, the others from the database's blob store). `from` takes a path there, or the export itself, usually a parameter uploaded with `Conn.Upload`. `polydb export` and `polydb import` do this from the command line.
- **Permissions:** exporting a database needs read on all of it (a database-level grant); importing needs admin on the target. Exporting a query needs what the query needs. `export security` and `import security` need admin on the server.

---

## 5. Definitions

### 5.1 Kinds

```
define kind Person "A human being" {
  name     : text                         "Full name"
  email    : text unique                  "Login email"
  age      : int? check age >= 0
  joined   : date default today()
  photo    : image?
  tags     : set<text> default {}
  manager  : ref<Person>? on delete restrict
  inbox    : queue.priority<text>
  salary   : decimal(12,2)? history keep 365 * 24h
}
```

**Field rules:**
- A field whose type isn't `?` is **required**: it must be given on `create` unless it has a `default`. A `?` field may be absent or null.
- **Field options**, in any order after the type:

  | Option | Meaning |
  |---|---|
  | `"doc string"` | documentation |
  | `unique` | no two entities of this kind may have equal values (creates an index automatically) |
  | `default <expr>` | value used when not given on create |
  | `check <expr>` | must be true on every write; the field's own name refers to the new value. It only applies while the field holds a value, so an absent or null optional field passes |
  | `on delete dangle\|restrict` | for refs (types.md §4.12) |
  | `history [keep <duration>]` | keep old versions of this field (opt-in history) |

**Kind options:**
```
define kind Invoice closed { ... }       // entities may not add their own fields
define kind Person history { ... }       // history on for every field of the kind
```

**Kind modes** (decided):

| Mode | Declared fields | Extra fields added to one entity with `add` (§6.2) |
|---|---|---|
| **extensible** (default) | enforced | allowed |
| `closed` | enforced | not allowed |
| no kind (kindless entity) | none | allowed |

- In every mode, **`set` only changes fields that already exist**. Writing to an unknown field is an error, which catches typos like `emial`, and the message suggests the closest existing field. New fields are always created on purpose with `add`.
- Fields added to one entity are full fields, like declared ones: they have their own ID, type, doc, and can take part in relations. They exist only on that entity, not on others of the same kind.
- `alter kind Person set closed;` and `alter kind Person set extensible;` switch modes. Switching to closed fails if existing entities have added fields; the error reports how many.
- `alter kind Person set history;` turns on history for every field of the kind, and `alter kind Person set history keep 720h;` turns it on or changes how long it keeps versions. `alter kind Person drop history;` turns it off; fields with their own `history` option keep theirs. Turning history on records each entity's current values, so its history starts complete (§10). Retention applies from the change: a shorter `keep` lets the next sweep remove what is now older than it.
- `alter kind Person add …` adds a declared field for *every* entity of the kind. If some entities already added a field of that name, the alter fails unless the types match. When they match, those fields become declared fields.
- Kinds have no inheritance in v1 (decided). Each entity has exactly one kind. `extends` and `trait` are reserved for possible field reuse later.

**Changing and removing kinds:**
```
alter kind Person add nickname : text? "Informal name";
alter kind Person drop nickname;
alter kind Person alter age : int? check age between 0 and 150;
alter kind Person rename to Human;
drop kind Person;                // fails while entities of this kind exist
```
An `alter` that existing data doesn't satisfy (for example adding a required field without a default) fails, with a count of the entities that don't fit.

**How an alter runs.** It does only the work the change needs:

- **At once, touching no entity**, when stored data stays valid: docs, renames, history settings, defaults, adding an optional field without a default to a closed kind, removing a check or `unique` (its keys go with it), making a field optional, switching to extensible.
- **Checking every entity** when the change adds a rule: a new or changed check, `unique` (which also writes its keys), making a field required, switching to closed. Entities aren't rewritten.
- **Rewriting every entity** when their records change: a type that converts values (types.md §10.1), a dropped field, a new field with a default or a required one, a field some entities may hold themselves (any new field of an extensible kind), a change of `on delete`.

A kind of up to 1,000 entities is checked and rewritten in the altering statement, all or nothing. A larger one is altered **in the background**, and the statement returns at once with a `background` warning:

1. Writes to the kind stop: creating, changing or deleting its entities fails with a `constraint` error saying it is being altered, and a write that began before the alter can't commit after it. Reads go on, and other kinds aren't affected.
2. Every entity is checked against the new definition, in batches, while reads still see the old one. If any doesn't fit, the alter fails: nothing changes and writes resume.
3. The new definition becomes current, and entities are rewritten in batches; until it reaches one, a read shows it through the new definition (dropped fields hidden, values converted). The kind's indexes aren't used meanwhile.
4. Writes resume.

`show alters` lists each kind's latest background alter: its phase (`checking`, `rewriting`, `done`, `failed`), progress, whether it rewrites, when it started and finished, and the first error with a count of the others. A kind being altered can't be altered, dropped or indexed again until it finishes. An alter that a restart interrupts resumes where it was.

**Rebuilding an index:** `rebuild index person_age;` deletes an index's entries and builds them again from the data: at once for a small kind, otherwise in the background, like a new index, which queries don't use until it is ready. A unique index checks for duplicates as it rebuilds. It needs `define` permission on the kind.

### 5.2 Relation types (optional)

Relations can be created with any type name, no definition needed. Defining a relation type adds rules and docs:

```
define relation knows from Person to Person "Personal acquaintance" {
  since : int?
}
define relation located_in from any to City;
```
- `from` and `to` take a kind name, `any`, or `field` (meaning the relation must start or end on a field rather than an entity).
- Properties use the same field syntax and options as kinds, except `unique`. A `default` is used when `relate` doesn't give the property, and `alter relation … add` with a default gives it to existing relations, as `alter kind … add` does for entities.

**Relation options** (after the `from … to …` part):

```
define relation spouse    from Person to Person max out 1 max in 1;
define relation placed_by from Order  to Customer max out 1 on delete restrict;
```

| Option | Meaning |
|---|---|
| `"doc string"` | documentation |
| `max out N` | a node may have at most N outgoing relations of this type (decided: maximums only in v1) |
| `max in N` | a node may have at most N incoming relations of this type |
| `on delete cascade` (default) | deleting an entity at either end also deletes these relations |
| `on delete restrict` | deleting an entity at either end fails while these relations exist |

- `relate` fails with a `constraint` error if it would exceed a maximum.
- Minimums ("every Order must have a customer") aren't in v1. They may be added later as checks at commit time.
- Relation types that aren't defined use `cascade` and have no maximums.
- `alter relation` works like `alter kind`: `add`, `drop` or `alter` properties, `rename to`, or `set` an option (for example `alter relation spouse set max out 2;`). Setting a lower maximum fails if existing relations exceed it.
- In definitions, a doc string can be written bare (`"Full name"`) or with the keyword (`doc "Full name"`). In value positions (`create`, `add`), the `doc` keyword is required, so a doc can't be mistaken for a value.

### 5.3 Formats (derived)

Base formats (json, xml, csv, tsv) are built in; others are added in Go (types.md §6.1). Derived formats are defined here:

```
define format invoice : json "Customer invoice" {
  number : text
  total  : decimal(12,2)
  lines  : list<record{ sku: text, qty: int }>
}
```

A format based on json reads strings and arrays as its shape declares them: `"2026-12-08"` in a `date` field is a date, an array in a `set` field a set (types.md §6.2).

**Table formats** (decided 2026-11-22) are derived formats on `csv` or `tsv`. Their fields describe the *columns* of each row, and the option `header` says the first line names the columns:

```
define format contacts : csv header;          // rows become maps: ->[0]->email
define format staff : csv header "Staff export" {
  name   : text                               // found by its header name
  email  : text at 4                          // column 4 (counting from 0), whatever its header says
  age    : int?                               // an empty cell is null
  status : text default "active"              // an empty or missing cell is "active"
}
define format points : tsv { x: int, y: float }   // no header: columns in declared order
```
- **Finding columns:** `at n` picks a column by position. Otherwise a column is found by its name in the header, or, without a header, by its place in the declaration. Two columns can't read the same position.
- **Undeclared columns** in a file are ignored. The document's text is still stored in full.
- **Cells** are converted from text to the column's type: `bool` (`true`/`false`, any case), the number types, `date`, `time`, `duration`, `id`, or `text` (`any` reads as text). Spaces around non-text values are ignored. A value that doesn't convert makes the document invalid, and the error names the row and column.
- **Empty or missing cells:** a `default` gives its value, which must be a constant; a `?` column gives null; a required `text` column gives `""` for an empty cell. Anything else, including a required column missing from the header, makes the document invalid. This catches a renamed column, unless the column is optional.
- A byte order mark at the start of the header, which spreadsheet exports often add, is ignored. A header naming the same column twice is an error for that column; pick one with `at`.
- Rows read as records, so paths are typed: for `doc<staff>`, `->[0]->age` is `int?`.
- `header`, `at` and `default` only apply to csv and tsv formats.

### 5.4 Indexes

```
define index person_age on Person(age);
define index order_lookup on Order(customer, placed);     // multi-field
define unique index sku on Product(sku);
define text index person_bio on Person(bio);              // full-text
define index cfg_port on Server(config->server->port);    // inside a doc
define index person_tags on Person(tags);                // each element of a set or list
drop index person_age;
```
- Indexes are built in the background. `show indexes` reports their progress.
- **Sets and lists.** An index on a field of type `set<T>` or `list<T>`, where T is a simple type (no collection, document, media, union or `any`), holds an entry for each different element. It answers membership conditions: `x in p.tags`, `p.tags has x` and `p.tags contains x`, also in a join (`q in p.friends`), but not comparisons of the whole set, `not in`, or a sort by it. One field of a multi-field index may be a set or list (`on Person(tags, age)`), and it can't be in a `unique` index. Maps and queues can't be indexed. An entity with an empty set isn't in the index.
- Relation adjacency (out and in, by type) is always indexed and doesn't need defining.

### 5.5 Inference rules

```
define rule coauthors "People who wrote a paper together" as
  find Person p
  | follow p ~wrote~> x <~wrote~ Person q
  | where p::id < q::id
  | group by p as a, q as b
  | infer a ~coauthor{papers: count(), since: min(x.year)}~> b;

run rule coauthors;        // bring its relations up to date
run rules;                 // all rules, in an order that works
alter rule coauthors as find … | infer …;
drop rule coauthors;       // and the relations it inferred
show rules;  describe rule coauthors;
explain run rule coauthors;    // try it without changing anything
```

A rule derives relations from a query. Each row of the query gives one relation, written as in `relate` (§6.4) in the last step, `infer`, which exists only in rules. After `group by`, its properties may use aggregates.

- **Inferred relations are stored**, as ordinary relations: queries follow them and permissions, `delete`, backups and `as of` treat them like any other. `r::rule` tells them apart.
- **They change when the rule runs**, not when the data does. A run computes the query and makes the rule's relations exactly its result, in one transaction: it adds what is new, changes properties that differ, removes what no longer follows and leaves the rest untouched, with their IDs. So a run with nothing new writes no relations. It returns a row per rule: `rule`, `infers`, `relations` (how many it now has), `added`, `changed`, `removed`, `time`.
- **Only the rule's own relations are touched.** Those made with `relate`, or by another rule, stay even if they have the same type and ends. Removing an inferred relation by hand lasts until the next run.
- **One relation per pair.** Rows with the same ends and properties give one relation; the same ends with different properties are an error (group by both ends). For a relation with no direction, pick one order, as with `p::id < q::id` above.
- **Rules can build on rules.** `run rules` runs a rule that reads a type after the rules that infer it. `run rule x` runs only that one. A rule can't read the type it infers, directly or through others; to follow a relation any number of steps, use a depth (`~part_of*~>`). So that the order is known, a rule names the types it reads: `~*~` isn't allowed, and `degree` needs its type as a text.
- **The query** may use parameters, given with `run rule`; a rule's result then depends on them. It can't use handles, change data or bind handles.
- **`alter rule`** replaces the query, and the doc (kept only if given again); the relations follow at the next run. It can't change the type inferred.
- **Definitions a rule uses stay usable.** Dropping or renaming a kind, field or relation type so that a rule no longer works is refused, naming the rule.
- **Permissions.** Defining, changing and dropping a rule needs `define` on the database, and dropping also `relate`. Running one needs `read` and `relate` on the whole database, since a run by someone who sees only part of it would remove relations that do follow.
- **Limits.** A run is one statement: its time, and the memory for its result, count towards the limits (§4).

---

## 6. Data statements

### 6.1 Create

```
create Person @alice { name: "Alice", email: "a@x.io", age: 34, tags: {"eng"} };
create Person { name: "Bob", email: "b@x.io" };
create @n { title: "Loose note", body: "no kind" };   // kindless entity
create @m { title: "Standup",
            room: "B2" doc "Building and room" };     // kindless, field with doc
create Person @carol { name: "Carol", email: "c@x.io" }
  add hobby : text = "chess" doc "Main hobby";        // kinded entity plus its own extra field
```
- `@handle` after the kind is optional. It binds the new entity to a session handle.
- **With a kind**, the `{ … }` part may only contain declared fields. `create Person { name: "Carol", emial: "c@x.io" }` fails (did you mean `email`?). Extra fields go in `add` clauses, which follow the same rules as `update … add` (§6.2) and are only allowed on extensible kinds.
- **Without a kind**, every field in `{ … }` is new and has type `any`. Use an `add` clause instead to give one a specific type.
- `doc "..."` after a value sets the field's documentation. Declared fields take their doc from the kind.
- `create` returns the new entity's ID.

**Upsert** creates an entity, or changes the one that is already there:

```
upsert Person @p on npi { npi: $npi, name: $name, age: 41 };
upsert Person on npi { npi: $npi, name: $name } update set name_variants ++= {$name};
upsert Source on url { url: $url, fetched: now() } keep;
```
- `on` names what tells entities apart: a `unique` field, or all the fields of a `unique index`, in any order. Each needs a value that isn't null.
- If no entity has those values, `upsert` does what `create` does, so every required field needs a value. `add` clauses aren't allowed.
- If one has them, then:
  - without anything more, the fields given in `{ … }` are set, and others keep their value. Fields that already have the value aren't written: an upsert that changes nothing leaves the entity's modified time and history alone.
  - `update …` runs its clauses (§6.2) on the entity instead. The fields in `{ … }` are then only for creating.
  - `keep` leaves the entity as it is.
- It returns the entity's `id`, and `created`: whether it is new. The handle names it either way.
- Two sessions that upsert the same new entity at once create it once (§9).

### 6.2 Update

```
update @alice set age = 35, email = "alice@x.io";
update @alice unset age;                             // age is optional (int?)
update @alice set age += 1;                          // numeric
update @alice set tags ++= {"ops"}, tags --= {"eng"}; // set add and remove
update @alice set name ++= " Jr.";                   // text append
update @alice set ::labels ++= {"vip"};              // metadata
update @n set title = "Renamed note";               // existing field on a kindless entity
update @n set titel = "x";                           // ERROR: no field 'titel' (did you mean 'title'?)

// Adding and removing fields on one entity
update @alice add hobby : text = "chess" doc "Main hobby";
update @n add pinned : bool = true, scores : list<int> = [1, 2];
update @n add attrs = {k: "v"};                      // type omitted: the field is 'any'
update @n set scores[0] = 10, attrs["k"] = "w";      // list index, map key
update @alice drop hobby;
update #01JD8X3K7M0000Q2W5ZB9N4T6R set age = 36;
```
- `+=`, `-=`, `*=` and `/=` are **numeric only**.
- `++=` appends text, bytes or lists, adds to sets and merges into maps. The right side is always a value of the same type (a set to add to a set, a list to append to a list).
- `--=` removes from lists (every equal element), sets (members) and maps (by key; the right side is a set of keys).

**Statement forms:**
- **`set`** changes the value of a field that already exists, either declared by the kind or added earlier. It never creates fields.
- **`add name [: type] = value [options]`** creates a new field on this entity only:
  - It fails if a field of that name already exists, or if the entity's kind is `closed`.
  - If the type is omitted, the field's type is `any`.
  - Options are the same as for kind fields (§5.1): a doc string, `check`, `history`, and `on delete` for refs. `unique` and `default` aren't allowed, because they only make sense across a kind.
- **`drop name`** removes a field this entity added. Declared fields can't be dropped per entity. Use `unset` for optional ones, or `alter kind … drop`.
- **`unset name`** removes the value of an optional declared field, or of an added field, so the field reads as absent.
- `describe` shows which fields come from the kind and which the entity added. In queries, `p.hobby::declared` is `true` for declared fields and `false` for added ones.
- Adding or dropping fields needs `write` permission on the entity's kind.

### 6.3 Delete

```
delete @alice;
```
- What happens to relations is set **per relation type** (decided, §5.2):
  - By default (`cascade`), deleting an entity also deletes relations of that type touching it or its fields.
  - If any relation touching the entity or its fields has a type marked `on delete restrict`, the delete fails and the error lists them.
  - Either way, relations never dangle.
- The delete also fails if a `restrict` ref points to the entity (types.md §4.12).
- `explain delete @alice;` shows what a delete would remove or what would block it, without running it.

### 6.4 Relate and unrelate

```
relate @alice ~knows{since: 2019}~> @bob;
relate @alice ~knows~> @bob as @k;                 // handle to the relation itself
relate @alice.address ~located_in~> @springfield;  // from a field
unrelate @alice ~knows~> @bob;                     // all 'knows' relations between them
unrelate @k;                                       // one specific relation
```
- Several relations of the same type between the same two nodes are allowed. Each has its own ID.

### 6.5 Queue operations

```
push @alice.inbox "hello" priority 5;
push @worker.jobs @task1;                          // fifo, lifo, ring: no priority
pop @alice.inbox;                                  // returns the value, or null if empty
pop 10 from @alice.inbox;                          // up to 10 values
pop @worker.jobs wait 30s;                         // waits up to 30s for an item, then null
```
- **`wait <duration>`** makes `pop` block until an item arrives or the time runs out (decided 2026-11-22). This lets workers wait for jobs without polling.
  - Waiters on the same queue are served in the order they started waiting.
  - Not allowed inside a transaction.
  - The maximum wait is a server setting (default 15 minutes).
  - The wait can be cancelled by the client (protocol.md §12).
`peek`, `len` and reading in pop order are functions (§8.4), so they can be used in queries without changing the queue. `peek` and `len` don't read the rest of a large queue (types.md §13.2).

### 6.6 Data changes inside pipelines

Any pipeline can end with a data step, which applies to every row:

```
find Person p | where p.age > 120 | update p set ::labels ++= {"check_age"};
find Person p | where p::labels has "spam" | delete p;
find Person p | follow p ~knows r~> Person f | where r.since < 1990 | unrelate r;
find Worker w | where w.idle | pop w.jobs as job | show w.name, job;
find Task t, Person p | where t.email = p.email | relate t ~assigned{by: "import"}~> p;
find Person p | where p.boss is not null | let b = p.boss | relate p ~reports_to~> b;
find Person p | where p.public | upsert Expert on key { key: p.npi, name: p.name };
```

- `create` and `upsert` make one entity per row. They can't name it (`@handle`).

- `relate` creates one relation per row, and another one if it is run again. It can't name the relation (`as @handle`), since there may be many.
- In a pipeline, a variable holding a reference or an ID (`let b = p.boss`) names the entity it refers to. Written directly, `p.boss` means the field itself (§6.4), not the entity.

---

## 7. Queries (pipelines)

A query starts with `find` and continues with steps, each beginning with `|`. Every step takes a stream of **rows** (named variables) and produces a new stream.

### 7.1 `find`: the starting point

```
find Person p                  // every Person entity
find p                         // every entity, any kind (full scan; explain warns)
find Person p, Company c       // all pairs (explain warns)
find @alice as p               // start from a handle
find #01JD... as x             // start from an ID
find Person p in [@alice, @bob]
```

### 7.2 Steps

| Step | Purpose | Example |
|---|---|---|
| `where <cond>` | keep rows where the condition is true | `\| where p.age > 30 and "eng" in p.tags` |
| `follow <pattern>` | move along relations, adding a variable | `\| follow p ~knows~> Person f` |
| `match <pattern>` | require a graph shape (joins on shared variables) | `\| match p ~works_at~> Company c <~works_at~ f` |
| `let x = <expr>` | compute a new variable | `\| let full = p.first ++ " " ++ p.last` |
| `group by <expr> as x` | group rows; later steps can use aggregates | `\| group by p.city as city` |
| `having <cond>` | filter groups | `\| having count() > 5` |
| `sort <expr> [asc\|desc], …` | order rows | `\| sort p.age desc, p.name` |
| `distinct [<expr>, …]` | remove duplicate rows | `\| distinct f` |
| `skip n` / `limit n` | paging | `\| skip 20 \| limit 10` |
| `show <expr> [as name], …` | choose output columns | `\| show p.name, f.name as friend` |
| `bind <var> as @handle` | save exactly one result to a session handle | `\| bind p as @alice` |
| `union ( <pipeline> )` | add rows from another pipeline | `\| union (find Bot b \| show b.name)` |
| `update`, `delete`, `relate`, `unrelate`, `pop`, `push` | data changes (§6.6) | |

If there is no `show`, the output is every bound variable. Entities are shown with their ID, kind and all fields.

### 7.3 Graph patterns

```
p ~knows~> Person f              // outgoing 'knows' to a Person
p <~manages~ Person boss         // incoming 'manages'
p ~knows~ f                      // either direction
p ~knows|likes~> f               // either relation type
p ~*~> x                         // any relation type
p ~knows r~> f                   // bind the relation as r (r.since, r::id)
p ~knows{since: 2019}~> f        // relation property must equal this value
p ~knows*1..3~> Person fof       // 1 to 3 hops
p ~knows*~> fof                  // 1 or more hops (capped by session setting max_depth, default 10)
p.address ~located_in~> City c   // starting from a field
p ~mentions~> x.title            // ending at a field
```
- The kind after an arrow is optional. Leaving it out matches any kind.
- **Multi-hop paths never visit the same entity twice** (no cycles).
- `follow` and `match` can bind the whole path: `| follow path pth = p ~knows*1..3~> f`, then `len(pth)` and `nodes(pth)`.
- **Each path is a row:** a multi-hop pattern gives one row per path, so an entity that several paths reach comes back several times. In a well-connected graph the paths multiply with every hop.
- **Shortest paths:** `follow shortest p ~knows*~> f` instead reaches each node once, nearest first, by a shortest path, so it answers "everything reachable" and "how far" at a cost that grows with the graph, not with its paths. `| follow shortest path pth = p ~knows*~> f` binds that path; `| match shortest path pth = a ~knows*~> b` finds one between two bound variables, and gives no row when there is none. Where several paths are equally short, one is chosen. It applies to the pattern's multi-hop steps, and needs at least one. `*` has no limit here (`max_depth` doesn't apply); `*2..3` keeps the nodes whose shortest path has 2 to 3 hops. The start itself is never reached. `shortest` is a contextual word.
- **Relations to fields:** a node without a field stands for an entity, so `p ~mentions~> x` doesn't match relations that lead to a field; `p ~mentions~> x.title` does. A query whose node reached only fields gets a warning that says so.
- **`follow` vs `match`:** `follow` can only add new variables at the end of a pattern. `match` can connect variables that are already bound and so check whole shapes (triangles, shared neighbours).

### 7.4 A complete example

```
// Engineers over 30 and their friends-of-friends at the same company
find Person p
  | where p.age > 30 and "eng" in p.tags
  | follow p ~works_at~> Company c
  | follow p ~knows*2~> Person fof
  | match fof ~works_at~> c
  | distinct p, fof
  | sort p.name
  | show p.name, fof.name as colleague, c.name as company
  | limit 50;
```

### 7.5 How queries run

A planner chooses how a `find` over kinds finds its rows. Plans change speed, never results: a query gives the same rows, in the same order, as if every kind were scanned in ID order, every combination formed, and every step run as written.

- **Where conditions.** The `where` steps right after `find` are split into the conditions joined by `and`, and each one is checked as soon as the variables it reads are bound.
- **Access paths.** For each variable, the planner picks the cheapest of:
  - a scan of the kind;
  - a lookup by entity (`p = @alice`, `p in [@a, @b]`, `p = o.owner`);
  - an ordered index (a value index, a unique index or a unique field), for `=`, `in`, `<`, `<=`, `>`, `>=`, `between` and `starts with` on its fields, or on its doc path;
  - a text index, for `search()`.

  The values compared with must not depend on the variable itself: constants, parameters, handles, or variables bound earlier.
- **When an index can't answer.** An index holds only entities that have a value, other than null, for every one of its fields. It answers a condition only when every entity the condition lets through is sure to be in it. So `= null` is never answered from an index, and a multi-field index answers a condition on its first fields only when the conditions also constrain its other fields or those fields are required. Indexes still building aren't used.
- **Joins.** With several variables, the one with the fewest estimated entities is bound first, and the others follow through indexes or lookups that use it, so `find Customer c, Order o | where o.customer = c and c.email = $e` reads one customer and their orders. A variable linked to earlier ones only by equalities that no index answers (`find A a, B b | where a.n = b.n`) is found by a **hash join**: its entities are read once and kept by the values compared, and each earlier row looks its matches up. The entities kept count against the statement's memory.
- **`sort … | limit n`.** Right after the where steps, this reads an index in order and stops once it has the rows the limit keeps. It applies when the sort's first key is an indexed field whose values are all in the index, or when sorting descending, where entities without a value come last.
- **`sort score(…) desc | limit n`.** When the variable is found through a text index for `search(v.f, q)` and the steps after the where steps sort by `score(v.f, q)` with the same field and query, descending (other sort keys may follow), then keep a limited number of rows (`[skip m] limit n`), the index scores every match from its entries alone, without loading entities. The query then reads entities best first, until it has n + m that pass the conditions (and, when more sort keys follow, the ones tying with the last on score). The sort step orders them as it would all the matches.
- **Work queues kept in an index.** When entities leave the front of an index range one after another (`status = "pending"`), their deleted entries stay on disk until compaction. The database remembers where the range's first live entry is, so taking the next one costs the same however many were taken.
- **`… | limit n` without a sort.** When a `limit` comes before any step that needs all its rows (`sort`, `group by`, `distinct`, `union`, an aggregate, `bind` or a data step), the steps before it (`where`, `follow`, `match`, `let`, `show`, `skip`) run a row at a time, and the source and every `follow` stop once the limit has its rows. `find Doc d | where d.status = "open" | limit 50` reads entities until it has found 50 open ones, not all of them. The rows and their order are the same as if every step ran to the end.
- **Aggregates.** `group by`, and aggregates over the whole stream, keep running totals for each group as its rows are read, not the rows. When the steps before are ones that run a row at a time (as for `limit`), the rows aren't kept at all, so the statement's memory holds only the groups, and what `collect` gathers.
- **Estimates.**
  - A constant index range is counted, up to 1000 entries.
  - A larger range is estimated from the kind's **statistics**, and so is a lookup per row of an earlier variable: the kind's entities divided by the key's distinct values.

  Statistics come from a random sample of up to 10,000 entities per kind. For each field, and each doc path of an index key, they record how many entities have a value or null, an estimate of the distinct values, the most common values and a histogram of the rest. The database samples a kind when it has no statistics yet, and again once about a tenth of it has changed (or at least 50 entities); `analyze kind K` samples one at once. Without statistics, the planner guesses.
- **Exact ranges.** When an index range holds a condition exactly, the rows it finds aren't checked against that condition again, so a query like `find P p | where p.n between $a and $b | show count()` reads only the index. That's the case for every part of the condition (`between` makes two) when the key is a plain field of type `int`, `text`, `date`, `time`, `duration` or `bool`, and the value compared with has that same type (short text: long text keys hold only a prefix and hash). Documents, refs, ids, floats, decimals, `starts with` and mixed types are still checked on each row.
- **Errors.** A row that an index or an earlier condition rules out isn't checked against the other conditions. An error that one of them would have raised on that row, such as comparing an int with text, doesn't happen. Likewise, rows past a limit that stops early are never read, so an error one of them would have raised doesn't happen.

---

## 8. Expressions

### 8.1 Operators, highest precedence first

| Level | Operators |
|---|---|
| 1 | `.` field, `::` metadata, `[ ]` index or key, `->` inside a doc, `( )` call |
| 2 | unary `-` |
| 3 | `*` `/` `%` |
| 4 | `+` `-` (numbers, and time with durations: §8.2), `++` (join text, bytes or lists; union of sets; merge maps), `--` (remove from lists, sets or maps) |
| 5 | `=` `!=` `<` `<=` `>` `>=`, `in`, `not in`, `has`, `is`, `between … and …`, `matches`, `starts with`, `ends with`, `contains` (these don't chain: `a < b < c` is a syntax error) |
| 6 | `not` (so `not a = b` means `not (a = b)`) |
| 7 | `and` |
| 8 | `or` |
| 9 | `=>` (builds a pair) |

- `x in coll` / `coll has x` test membership. `has` is the same test written the other way round, which reads better for sets: `p.tags has "eng"`.
- `x is int`, `x is null`, `x is Person` (kind check) test types.
- `matches` uses Go regular expressions (RE2 syntax): `p.email matches ".*@x\\.io$"`.
- **Inside documents:** `p.config->server->port`, `p.config->"key with space"`, `p.items->[0]`. Each format defines what the steps mean, and formats with a shape give typed results (§8.6).

### 8.2 Typing rules
- Arithmetic follows types.md §10.3. `int` with `float` is an error until one side is cast: `cast(p.age as float) * 1.5`.
- Times and durations: `time ± duration` gives a time, `time - time` and `duration ± duration` give a duration, and a duration can be multiplied or divided by an int (`now() - 24h`, `2 * 1h`).
- `int / int` gives an int, rounding toward zero; use decimals or floats for fractions.
- Each operator means one thing (decided): `+` always adds numbers, `++` always joins. `"a" + "b"` and `1 ++ 2` are type errors, and the message suggests the other operator. With `any` values, the same rule is checked at run time.
- Comparisons between different numeric types are exact and need no cast (types.md §11.1).
- `<`, `>` and friends between different type groups (for example text with int) are a type error. So are `=` and `!=`, which would otherwise always be false or true. IDs, refs and entities are one group, so `p.manager = @alice` and `p.manager = #01…` work. Comparing with `null` is always allowed. Where possible it's reported before the query runs, otherwise at run time on the first row.

### 8.3 Null rules
- `null = null` is true; `null != 1` is true.
- `<`, `>`, `<=`, `>=` with a null side are false.
- Arithmetic and functions with a null argument return null, except `coalesce`, `exists`, `typeof` and `is`.
- `where` treats null as false.
- **Absent vs null:** reading a field that doesn't exist gives null. `exists(p.age)` is false when the field is absent and true when it's present, even if it holds null.

### 8.4 Built-in functions (core set; full list in the reference appendix later)

| Group | Functions |
|---|---|
| General | `typeof(x)`, `cast(x as T)`, `coalesce(a, b, …)`, `exists(x)`, `id(x)`, `if(cond, a, b)` |
| Text | `len`, `lower`, `upper`, `trim`, `substr(t, start, n)`, `split(t, sep)`, `join(list, sep)`, `replace`, `search(field, "query")` (full-text), `score(field, "query")` (relevance, §8.7) |
| Numbers | `abs`, `round(x, digits)`, `floor`, `ceil`, `min`, `max`, `sqrt`, `pow` |
| Time | `now()`, `today()`, `year(t)`, `month(t)`, `day(t)`, `add_months(d, n)`, `truncate(t, 1h)` |
| Collections | `len`, `keys(m)`, `values(m)`, `first(l)`, `last(l)`, `slice(l, a, b)`, `sort(l)`, `contains` |
| Queues | `peek(q)`, `len(q)`, `items(q)` (all elements in pop order, without popping) |
| Graph | `degree(p, "knows", "out")` (direction `"out"`, `"in"` or `"both"`), `nodes(path)`, `rels(path)`, `len(path)` |
| Docs | `parse(doc)` (the parsed value tree), `valid(text, format)`, `inner_text(e)` (text inside an XML element) |
| Aggregates (after `group by`, or over the whole stream) | `count()`, `count(x)`, `sum`, `avg`, `min`, `max`, `collect(x)` (into a list), `collect_set(x)` |

### 8.5 Parameters
`$name` values are supplied separately by the client (Go API, CLI `\set` command). Use them instead of building query text from user input; that prevents injection.

### 8.6 Paths inside documents
`->` steps into a `doc` value. The steps work on the parsed form (types.md §6.2), which is cached, and each base format defines what a step means. A step that finds nothing gives `null`, the same as reading an absent field.

| Base format | `->name` or `->"name"` | `->[n]` | Other |
|---|---|---|---|
| json | object key | array position (from 0) | `->[expr]`: a text expression is a key, an int is a position |
| xml | first child element with that name | nth child node (elements and text) | `->@name` or `->@"name"`: attribute value (text) |
| csv / tsv | column by name (table formats with a header or declared columns, §5.3) | row, then column | |

- **XML** paths start at the root element, so `p.config->server->@port` reads `<config><server port="80">`. A path that ends on an element gives the element record (`record{name, attrs, children}`), which can be read further with `.` (`…->server.children`). `inner_text(e)` joins all the text inside an element. Namespaced names use the `{uri}local` form as a quoted step: `->"{urn:x}item"`.
- **CSV/TSV:** in a plain `doc<csv>`, `->[2]->[0]` is row 2, column 0, and a name step is an error. In a table format with a header, each row is a map from column name to text, so `->[0]->email` works. With declared columns each row is a record of typed values.
- **Result types:**
  - For a **base format** the result is `any`. Its type is checked at run time.
  - For a **derived format based on json**, and for a **table format**, the result has the type declared in the format's shape. For `doc<invoice>`, `->total` is `decimal(12,2)` and `->lines->[0]->qty` is `int`, and for a `date` field the step gives a date, since the format read the JSON string as one (types.md §6.2), so type errors are reported before the query runs, and a step the shape doesn't declare is an error. Derived formats on other bases give `any`, because their steps (child elements, rows) don't follow the shape's fields.
- Paths in `define index` (`config->server->port`) use the same rules.

### 8.7 Full-text search

`search(field, "query")` is true when the field's text matches the query. A `define text index` on the field makes it fast; without one the text is matched directly, with exactly the same rules.

- **Words** are runs of letters, digits and combining marks. They are compared with case ignored and, for Latin, Greek and Cyrillic letters, accents ignored, so `"Résumé"` matches `resume` (marks in other scripts are part of the word). Chinese, Japanese and Korean characters are each a word of their own. There is no stemming: `run` doesn't match `running` (use `run*`).
- **Queries:**

  | Query | Matches text that has |
  |---|---|
  | `ann smith` | both words, anywhere |
  | `"ann smith"` | the phrase: the words next to each other, in order |
  | `-smith` | not the word (a query needs at least one word to find) |
  | `smi*` | a word starting with `smi` |
  | `ann OR anna` | either; OR binds tighter than the implicit AND, so `smith ann OR anna` is smith and (ann or anna) |

  A query word that splits into several words (`e-mail`, `東京`) is a phrase. A malformed query is a `syntax` error: when the query is a constant, before the statement runs.
- `search()` of an absent or null field is null, like other functions.
- A text index covers one text field.
- **Ranking.** `score(v.field, "query")` (1.1) rates how well an entity's text matches a query, as a `float`, by BM25: each word, prefix or phrase of the query that isn't an exclusion adds `idf × tf × (k1 + 1) / (tf + k1 × (1 − b + b × len / avglen))`, with k1 = 1.2 and b = 0.75. Here tf is how often the item occurs in the text (a prefix once per matching word, a phrase once per place it starts), len the text's length in words, avglen the average length of the field's texts, and idf = ln(1 + (N − df + 0.5) / (df + 0.5)) for N texts of which df hold the item. So rare words weigh more than common ones, and a word counts more in a short text than in a long one.
  - The field must have a full-text index (the first one on the field is used); otherwise score() is an `unsupported` error. The first argument is a field of an entity variable.
  - `score()` doesn't filter: a text without the query's words scores 0, and exclusions add nothing. Combine it with `search()`: `find Doc d | where search(d.body, $q) | sort score(d.body, $q) desc | limit 20`. An absent or null text, or a null query, gives null.
  - N and avglen come from the kind's statistics (§7.5) when they have them, otherwise from counting the index. Kinds of up to 10,000 entities are sampled whole, so for them both are exact as of the last sample; for larger kinds they are estimates, and scores can shift slightly when statistics refresh. df is always exact. Within one statement every row is scored with the same figures. In an `as of` query, the past text is scored with today's figures: indexes have no history.
  - Text indexes defined before 1.1 don't store text lengths: `search()` uses them as before, and `score()` asks for `rebuild index name` once, which stores them.


### 8.8 Queries inside expressions

A query can be part of an expression and read the variables of the query around it:

```
find Person p | where not exists(p ~wrote~> Paper x where x.year > 2020) | show p.name;
find Person p | where exists(find Task t | where t.owner = p and t.late) | show p.name;
find Person p | where p.age > (find Person q | where q.city = p.city | show avg(q.age)) | show p.name;
find Person p | where p.city in (find Office o | show o.city) | show p.name;
find Person p | show p.name, (find p as a | follow a ~wrote~> x | show count()) as papers;
```

| Form | Gives |
|---|---|
| `exists(pattern)`, `exists(pattern where cond)` | whether the pattern (§7.2) matches at least once. Names already bound are fixed, others match anything. `exists(x)` with a plain expression is the function of §8.3 |
| `exists(find …)` | whether the query has a row |
| `(find …)` | the query's value: it must have one column. Without rows it is null, and more than one row is a `constraint` error (end it with `limit 1` or an aggregate, such as `collect(…)` for a list) |
| `x in (find …)`, `not in`, `(find …) has x`, `find K v in (find …)` | the query's column as a collection |

- **Where:** in any expression of a query or data statement. Not in `skip`, `limit`, `as of`, defaults, checks and settings, which take constants or read one entity.
- **What it can do:** read. It can't change data or bind handles. It needs the same permissions as any query, and counts against the statement's time and memory limits. Inside an `as of` query it reads the same past, unless it has an `as of` of its own.
- **Names** it binds must differ from those bound around it. `find p as x` starts from the outer variable p (no rows if p is null). After a `group by` or `show`, only the group names or columns can be read.
- **How often it runs:** one that reads nothing from outside runs once per statement, when its value is first needed. One that does runs each time its expression is evaluated, stopping at the first row for `exists`. So make it quick to answer: a pattern from a bound variable is, and so is a condition on an indexed field (`t.owner = p` with an index on `owner`). Without one, every run reads the whole kind. Conditions without a query are checked first. `explain` shows how often each query runs.
- A pattern in `exists` is matched from its first node, or from its last when only that one is bound. With neither bound, it starts at every entity of the first node's kind.

---

## 9. Transactions

```
begin;
  update @alice set balance -= 100.00d;
  update @bob   set balance += 100.00d;
commit;

begin read only;     // consistent snapshot for several reads
rollback;
```
- **Snapshot isolation:** every statement inside a transaction sees the database as it was at `begin`, plus the transaction's own changes.
- A statement outside `begin`/`commit` is its own transaction (auto-commit).
- If two transactions change the same data, the one that commits second fails with error `conflict`. It is safe to retry, and the Go client offers an automatic retry helper.
- **A data statement outside a transaction retries by itself:** when it conflicts, nothing of it was kept or reported, so the database runs it again, in line with others that want the same data. Many sessions can so pop one queue, add to one counter, or claim tasks with `find … | limit 1 | update …`. It fails with `conflict` only after 10 seconds of trying. (A run that takes over 100 ms isn't repeated in line at first, since the others would wait for it; after 3 such runs it is.) It may read a change another session has committed but whose write to disk is still under way; its own result or error is returned only once that write is done.
- Definition statements (`define`, `alter`, `drop`) can run inside transactions and roll back like data changes.

---

## 10. History and time travel

Only fields with history turned on (kind or field option `history`, §5.1) keep old values.

```
history @alice.salary;                                  // all stored versions with timestamps
find Person p as of t"2026-01-01T00:00:00Z" | show p.name, p.salary;
```
- In an `as of` query, fields without history return an error if read. That's better than silently returning today's value for a past date.
- Entities that didn't exist yet at that time aren't returned. Deleted entities whose kind has history are returned as they were.
- **Retention.** With `keep d`, a version stays until it has been replaced for longer than `d`. A field's current version stays however old it is. Writing a field prunes its own old versions. A background sweep, hourly by default, prunes the rest:
  - fields that are no longer written;
  - fields whose history was turned off, whose versions nothing can read;
  - deleted entities, once they've been deleted for longer than any of their kind's fields keeps history.

  The sweep never changes what `history` or an `as of` read within the retention returns. After each sweep, the blob store's collector frees the large values that only the removed versions referenced (types.md §13.1).
- **Purging one entity's history** (decided 2026-12-08). Retention suits keeping history; an erasure request needs a person's past gone now. `delete @p purge history;` deletes the entity and everything its history holds, and `purge history of x;` does the same for an entity deleted earlier, or for a current one. Both work as pipeline steps (`find Person p | where p.email = $e | delete p purge history`) and need admin on the database, whatever kinds the user may read. They remove the entity's stored versions and its life record in the statement's transaction, so no `history` or `as of` read finds it afterwards; for a current entity, history starts again with its current values, and reads as of an earlier time don't find it. A purge reports one entity affected, or none when there was no history to remove. The server logs each purge that commits: the user, database, entity ID and number of versions, never values.

  A purge doesn't reach backups and exports made before it. In the storage files, the removed versions stay until background compaction rewrites them, which for data that is rarely written can take long. **`compact database d;`** removes them now: it rewrites every blob segment that holds large values nothing references any more, and compacts every level of the key-value store, then returns the large values and segment files it removed and the storage size before and after (its tables, write-ahead log and blob segments). It reads and writes the whole database, so on a large one it takes a while (reads and writes go on meanwhile); run it once after a batch of purges, for example daily. Versions that a transaction open meanwhile can still read stay until the next compaction. It needs admin on the database and isn't allowed inside a transaction.

---

## 11. Users, roles and permissions

```
create user ramon password $pw;
alter user ramon password $new_pw;
alter user ramon add key "3f9a…c41e" as "laptop";   // 9auth fingerprint (protocol.md §3.4)
alter user ramon drop key "3f9a…c41e";
create role analyst;
grant read on database sales to analyst;
grant write on kind sales.Order to analyst;
grant define on database sales to analyst;
grant analyst to ramon;
revoke write on kind sales.Order from analyst;
drop role analyst;
show users;  show roles;  show grants for ramon;  show keys for ramon;
```

| Permission | Allows |
|---|---|
| `read` | queries, `describe`, `history` |
| `write` | create, update and delete entities; queue operations |
| `relate` | create and remove relations. Needs `relate` on the source's kind and `read` on the target's kind. Running rules needs both on the database (§5.5) |
| `define` | `define`, `alter` and `drop` for kinds, relations, formats, indexes and rules |
| `admin` | everything, including users, roles, grants and databases |

- Permissions are granted at **server**, **database** or **kind** level. A database-level grant covers all its kinds.
- Kindless entities fall under database-level permissions.
- Every user has an implicit role named after themselves.
- The first server start creates an `admin` user (details in the protocol and server specs).

---

## 12. Introspection

```
describe @alice;                    // all fields with types, docs, IDs; relations in and out; metadata
describe kind Person;               // schema, docs, indexes, entity count
describe relation knows;
describe database sales;            // name, owner, created, doc, labels, props
describe #01JD...;                  // whatever the ID belongs to
show kinds;  show relations;  show formats;  show indexes;
show rules;                         // each rule, what it infers, how many relations it had when it last ran, and when
describe rule coauthors;            // its query, the relation types it reads, its last run
show stats;                         // database size, counts per kind and relation type
show stats kind Person;             // the planner's statistics: per field, present, null, distinct, common values
analyze kind Person;                // sample Person's statistics now (the database also does it as data changes)
show sessions;                      // admin: who is connected and what's running
explain find Person p | where p.age > 30;            // how each variable is found, estimates, steps, warnings
explain analyze find Person p | where p.age > 30;    // runs it; shows actual counts and timings
show alters;                        // background alters of kinds (§5.1)
show slow queries;                  // admin: the latest statements over the slow-query threshold
```

**Slow-query log.** A statement that takes at least the server's threshold (`polydb serve --slow-query`, default 1 s; 0 turns it off) is logged: the server writes it to its log, and keeps the latest 256 for `show slow queries` (newest first). An entry holds when it finished, how long it took, the user and database, the statement's text (parameters by name, never their values; passwords hidden; cut at 4 KiB), the rows returned and affected, the error if it failed, and for a query, how its source ran: each variable's access path with the rows it bound, as in `explain analyze`. The plan is described only for statements that turn out slow, so the log costs fast statements nothing. A `pop … wait`, which waits by design, isn't logged. Statements can hold literal values, so only server admins see them.

---

## 13. Results

- Every statement returns a **result**: zero or more rows with named, typed columns, plus a summary (rows affected, time taken, warnings).
- Rows are **streamed**: the client receives them as they're produced and can cancel at any time.
- Column values are PolyDB values. When a whole entity, field or relation is returned, it's sent as a structured value containing its ID, kind or type, fields and metadata. The protocol spec defines the exact form.

---

## 14. Errors

Each error has a **code**, a **message** and, where it applies, the **position** in the statement (line and column).

| Code | When |
|---|---|
| `syntax` | the statement can't be parsed |
| `type` | wrong types, for example `int + float` or a value that doesn't fit the field |
| `constraint` | `unique`, `check`, required field, `restrict` ref or relation, relation maximum, `add` on a closed kind or of an existing field |
| `unknown_field` | `set`, `unset` or a `create` field list names a field that doesn't exist (with a suggestion) |
| `not_found` | unknown database, kind, field, handle or ID |
| `conflict` | transaction conflict; safe to retry |
| `permission` | not allowed for this user |
| `limit` | timeout, row limit, depth limit, size limit, or the per-statement limit on loading large values (types.md §13.1) exceeded |
| `internal` | a bug or storage failure |

Error messages suggest fixes where they can: "did you mean `find`?" for `FIND`, or "add `cast(x as float)`" for mixed arithmetic.

---

## 15. Grammar

### 15.1 Notation
EBNF (ISO 14977 style):
- `=` defines a rule, `;` ends it, and `|` separates alternatives.
- `[ … ]` is optional, `{ … }` repeats zero or more times, and `( … )` groups.
- `"…"` is a literal token, and `(* … *)` is a comment.

Rules apply after comments and whitespace have been removed (§1.1–1.2). Any quoted word that isn't in the reserved list (§1.5) is a contextual keyword: it acts as a keyword only where the grammar expects it, and is an ordinary identifier everywhere else.

### 15.2 Tokens

```ebnf
ident        = ident_start { ident_part }
             | "`" { ? any character except "`" ? } "`" ;     (* quoted identifier *)
ident_start  = ? Unicode letter ? | "_" ;
ident_part   = ident_start | ? Unicode decimal digit ? ;

handle       = "@" ident ;                         (* "@@" is reserved *)
param        = "$" ident ;
id_lit       = "#" 26 * crockford_char ;

digits       = digit { [ "_" ] digit } ;
int_lit      = digits | "0x" hex_digits | "0b" bin_digits ;
bigint_lit   = digits "n" ;
float_lit    = digits "." digits [ exponent ] | digits exponent | "nan" | "inf" ;
exponent     = ( "e" | "E" ) [ "+" | "-" ] digits ;
decimal_lit  = digits [ "." digits ] "d" ;
duration_lit = dur_part { dur_part } ;
dur_part     = digits [ "." digits ] ( "ns" | "us" | "µs" | "ms" | "s" | "m" | "h" ) ;

text_lit     = '"' { text_char | escape } '"'
             | "r`" { ? any character except "`" ? } "`" ;  (* raw text *)
escape       = "\n" | "\t" | "\r" | "\\" | '\"' | "\u{" hex_digits "}" ;
bytes_lit    = 'x"' { hex_digit } '"' | 'b64"' { base64_char } '"' ;
time_lit     = 't"' ? RFC 3339 timestamp ? '"' ;
date_lit     = 'd"' ? YYYY-MM-DD ? '"' ;
```

**Lexer rules:**
- The **longest match** wins. `5ns` is a duration and `5n` a bigint; `->`, `<~`, `~>`, `++`, `--`, `++=`, `--=`, `::` and `..` are single tokens.
- A number immediately followed by a unit or suffix letter is one token: `250ms`, `19.99d`. A float needs digits after the dot, so `1..3` lexes as `1` `..` `3`.
- Typed literal prefixes (`r`, `x`, `b64`, `t`, `d`) only apply when **immediately** followed by a quote or backtick. `d "x"` with a space is the identifier `d` followed by a text literal.
- Numeric literals have no sign. `-7`, `-inf` and `-5s` are unary minus applied to a literal.
- Raw text can't contain a backtick. Use a normal text literal for that.

### 15.3 Statements

```ebnf
script         = { statement ";" } ;
statement      = db_stmt | session_stmt | define_stmt | alter_stmt | drop_stmt
               | data_stmt | pipeline | txn_stmt | security_stmt | introspect_stmt ;

(* ----- Databases and session ----- *)
db_stmt        = "create" "database" ident
               | "drop" "database" ident
               | "compact" "database" ident
               | "use" ident ;
session_stmt   = "set" ident "=" expr ;

(* ----- Definitions ----- *)
define_stmt    = "define" ( kind_def | relation_def | format_def | index_def | rule_def ) ;

kind_def       = "kind" ident { kind_option } "{" { field_def [ "," ] } "}" ;
kind_option    = doc_string | "closed" | history_opt ;

relation_def   = "relation" ident "from" endpoint "to" endpoint { rel_option }
                 [ "{" { field_def [ "," ] } "}" ] ;
endpoint       = ident | "any" | "field" ;
rel_option     = doc_string
               | "max" ( "out" | "in" ) int_lit
               | "on" "delete" ( "cascade" | "restrict" ) ;

format_def     = "format" ident ":" ident { doc_string | "header" }
                 [ "{" { column_def [ "," ] } "}" ] ;
column_def     = ident ":" type { doc_string | "at" int_lit | "default" expr } ;
                 (* at and default: csv and tsv formats only *)

index_def      = [ "unique" | "text" ] "index" ident "on" ident
                 "(" index_key { "," index_key } ")" ;
index_key      = ident { "->" doc_step } ;

rule_def       = "rule" ident [ doc_string ] "as" pipeline "|" infer_step ;
infer_step     = "infer" node_ref edge node_ref ;       (* the edge as in relate *)

field_def      = ident ":" type { field_option } ;
field_option   = doc_string
               | "unique"
               | "default" expr
               | "check" expr
               | "on" "delete" ( "dangle" | "restrict" )
               | history_opt ;
history_opt    = "history" [ "keep" expr ] ;
doc_string     = [ "doc" ] text_lit ;

(* ----- Types (types.md §2) ----- *)
type           = base_type [ "?" ] ;
base_type      = "bool" | "int" | "bigint" | "float"
               | "decimal" [ "(" int_lit "," int_lit ")" ]
               | "text" | "bytes" | "time" | "date" | "duration" | "id"
               | "ref" [ "<" ident ">" ]
               | "image" | "any"
               | "doc" "<" ident ">"
               | "list" "<" type ">"
               | "array" "<" type "," int_lit ">"
               | "set" "<" type ">"
               | "map" "<" type "," type ">"
               | "pair" "<" type "," type ">"
               | "queue" "." ( "fifo" | "lifo" ) "<" type [ "," "max" int_lit ] ">"
               | "queue" "." "ring" "<" type "," int_lit ">"
               | "queue" "." "priority" "<" type [ "," ( "high" | "low" ) ]
                 [ "," "max" int_lit ] ">"
               | "record" "{" { field_def [ "," ] } "}"
               | "union" "<" type { "|" type } ">" ;

(* ----- Changing and dropping definitions ----- *)
alter_stmt     = "alter" ( alter_kind | alter_relation | alter_user | alter_database | rule_def ) ;
alter_kind     = "kind" ident ( "add" field_def
                              | "drop" ident
                              | "alter" field_def
                              | "rename" "to" ident
                              | "drop" "history"
                              | "set" ( "closed" | "extensible" | history_opt ) ) ;
alter_relation = "relation" ident ( "add" field_def
                                  | "drop" ident
                                  | "alter" field_def
                                  | "rename" "to" ident
                                  | "set" rel_option ) ;
alter_user     = "user" ident ( "password" expr
                              | "add" "key" text_lit [ "as" text_lit ]
                              | "drop" "key" text_lit ) ;
alter_database = "database" ident "set" db_assign { "," db_assign } ;
db_assign      = "doc" "=" expr
               | "::" ident [ "." ident ] assign_op expr ;   (* ::labels, ::props, ::props.key *)
drop_stmt      = "drop" ( "kind" | "relation" | "format" | "index" | "rule" | "user" | "role" ) ident ;

(* ----- Data ----- *)
data_stmt      = run_stmt | create_stmt | upsert_stmt | update_stmt | delete_stmt | relate_stmt
               | unrelate_stmt | push_stmt | pop_stmt | purge_stmt ;

create_stmt    = "create" [ ident ] [ handle ]
                 "{" [ init { "," init } ] "}" { add_clause } ;
init           = key ":" expr [ "doc" text_lit ] ;
key            = ident | text_lit ;
add_clause     = "add" add_field { "," add_field } ;
add_field      = ident [ ":" type ] "=" expr { add_option } ;
add_option     = "doc" text_lit
               | "check" expr
               | "on" "delete" ( "dangle" | "restrict" )
               | history_opt ;

upsert_stmt    = "upsert" ident [ handle ] "on" ident { "," ident }
                 "{" [ init { "," init } ] "}"
                 [ "keep" | "update" update_action { update_action } ] ;

update_stmt    = "update" target update_action { update_action } ;
target         = handle | id_lit | param | ident ;     (* ident: a pipeline variable *)
update_action  = "set" assignment { "," assignment }
               | "unset" ident { "," ident }
               | add_clause
               | "drop" ident { "," ident } ;
assignment     = lvalue assign_op expr ;
lvalue         = ( ident | "::" ident ) { "." ident | "[" expr "]" } ;
assign_op      = "=" | "+=" | "-=" | "*=" | "/=" | "++=" | "--=" ;

delete_stmt    = "delete" target [ "purge" "history" ] ;
purge_stmt     = "purge" "history" "of" target ;         (* needs admin on the database *)
run_stmt       = "run" ( "rule" ident | "rules" ) ;
relate_stmt    = "relate" node_ref edge node_ref [ "as" handle ] ;
unrelate_stmt  = "unrelate" ( node_ref edge node_ref | target ) ;
node_ref       = target [ "." ident ] ;                 (* entity, or one of its fields *)
push_stmt      = "push" field_ref expr [ "priority" expr ] ;
pop_stmt       = "pop" [ expr "from" ] field_ref [ "wait" expr ] [ "as" ident ] ;
field_ref      = target "." ident ;

(* ----- Queries ----- *)
pipeline       = "find" source [ "as" "of" expr ] { "|" step } ;
source         = kind_var { "," kind_var } [ "in" expr ]
               | ( handle | id_lit | param | ident ) "as" ident ;   (* ident: in a query inside an expression *)
kind_var       = [ ident ] ident ;                      (* [Kind] variable *)

step           = "where" expr
               | "follow" [ "shortest" ] [ "path" ident "=" ] pattern
               | "match"  [ "shortest" ] [ "path" ident "=" ] pattern
               | "let" ident "=" expr
               | "group" "by" expr "as" ident { "," expr "as" ident }
               | "having" expr
               | "sort" sort_key { "," sort_key }
               | "distinct" [ expr { "," expr } ]
               | "skip" expr
               | "limit" expr
               | "show" show_item { "," show_item }
               | "bind" ident "as" handle
               | "union" "(" pipeline ")"
               | create_stmt | upsert_stmt | update_stmt | delete_stmt | purge_stmt
               | relate_stmt | unrelate_stmt | push_stmt | pop_stmt ;
sort_key       = expr [ "asc" | "desc" ] ;
show_item      = expr [ "as" ident ] ;

(* ----- Graph patterns ----- *)
pattern        = pnode { edge pnode } ;
pnode          = [ ident ] ident [ "." ident ]          (* [Kind] var, or var.field *)
               | handle [ "." ident ]
               | id_lit ;
edge           = "~"  rel_spec "~>"                     (* outgoing *)
               | "<~" rel_spec "~"                      (* incoming *)
               | "~"  rel_spec "~" ;                    (* either direction *)
rel_spec       = ( ident { "|" ident } | "*" ) [ ident ] [ brace_lit ] [ depth ] ;
depth          = "*" [ int_lit [ ".." int_lit ] ] ;

(* ----- Transactions ----- *)
txn_stmt       = "begin" [ "read" "only" ] | "commit" | "rollback" ;

(* ----- Security ----- *)
security_stmt  = "create" "user" ident "password" expr
               | "create" "role" ident
               | "grant"  ( perm { "," perm } "on" scope "to" ident | ident "to" ident )
               | "revoke" ( perm { "," perm } "on" scope "from" ident | ident "from" ident ) ;
perm           = "read" | "write" | "relate" | "define" | "admin" ;
scope          = "server" | "database" ident | "kind" [ ident "." ] ident ;

(* ----- Introspection ----- *)
introspect_stmt = "describe" ( target | ( "kind" | "relation" | "format" | "index" | "rule" | "database" ) ident )
                | "show" show_what
                | "explain" [ "analyze" ] statement
                | "history" field_ref
                | "analyze" "kind" ident ;
show_what      = "databases" | "kinds" | "relations" | "formats" | "indexes" | "rules"
               | "users" | "roles" | "sessions"
               | "grants" [ "for" ident ]
               | "keys" [ "for" ident ]
               | "stats" [ "kind" ident ] ;
```

### 15.4 Expressions

Precedence is lowest first, matching §8.1.

```ebnf
expr           = pair_expr ;
pair_expr      = or_expr [ "=>" or_expr ] ;
or_expr        = and_expr { "or" and_expr } ;
and_expr       = not_expr { "and" not_expr } ;
not_expr       = "not" not_expr | cmp_expr ;
cmp_expr       = add_expr [ cmp_tail ] ;               (* comparisons don't chain *)
cmp_tail       = ( "=" | "!=" | "<" | "<=" | ">" | ">=" ) add_expr
               | [ "not" ] "in" add_expr
               | "has" add_expr
               | "is" [ "not" ] ( "null" | type | ident )
               | [ "not" ] "between" add_expr "and" add_expr
               | "matches" add_expr
               | "starts" "with" add_expr
               | "ends" "with" add_expr
               | "contains" add_expr ;
add_expr       = mul_expr { ( "+" | "-" | "++" | "--" ) mul_expr } ;
mul_expr       = unary { ( "*" | "/" | "%" ) unary } ;
unary          = "-" unary | postfix ;
postfix        = primary { "." ( ident | "format" ) | "::" meta_name | "[" expr "]" | "->" doc_step } ;
meta_name      = ident | ? any keyword ? ;      (* ::kind, ::doc, ::from, ::to *)
doc_step       = ident | text_lit | "[" expr "]"
               | "@" ( ident | text_lit ) ;     (* xml attribute *)

primary        = literal
               | ident | handle | param | id_lit
               | "::" ident                            (* metadata of the update target *)
               | "database" "::" meta_name             (* metadata of the database in use *)
               | ident "(" [ expr { "," expr } ] ")"   (* function or aggregate call *)
               | "if" "(" expr "," expr "," expr ")"
               | "cast" "(" expr "as" type ")"
               | "exists" "(" expr ")"
               | "exists" "(" ( pipeline | pattern [ "where" expr ] ) ")"
               | "(" pipeline ")"
               | "(" expr ")"
               | list_lit | brace_lit ;

literal        = "true" | "false" | "null"
               | int_lit | bigint_lit | float_lit | decimal_lit | duration_lit
               | text_lit | bytes_lit | time_lit | date_lit ;
list_lit       = "[" [ expr { "," expr } ] "]" ;
brace_lit      = "{" [ brace_items ] "}" ;
brace_items    = expr { "," expr }                     (* set *)
               | entry { "," entry } ;                 (* map or record *)
entry          = ( ident | expr ) ":" expr ;            (* bare ident = text key *)
```

### 15.5 Rules the grammar doesn't express
These are checked after parsing:
- **Kind and field options** may each appear once. `unique` and `default` aren't allowed on `record` fields or in `add` clauses.
- **`create`:** with a kind, `{ … }` may only name declared fields. Without a kind, `add` clauses give typed fields.
- **`relate`** edges must name exactly one relation type and can't have a variable or depth (`~knows{since: 2019}~>` is fine, `~knows*2~>` isn't).
- **Patterns in `follow`** must start at an already-bound variable or handle. Patterns in `match` must share at least one bound variable with the rows so far (otherwise `explain` warns of a cross product).
- **Steps after `group by`** may only use the group names and aggregates.
- **`infer`** is the last step of a rule's query, and allowed nowhere else. A rule's query has no data steps, `bind`, handles or `~*~` (§5.5).
- **A data step** (`create`, `upsert`, `update`, `delete`, `relate`, `unrelate`, `push`, `pop`) ends the pipeline, except `pop … as`, which may be followed by `show`.
- **`target` as a bare `ident`** is only valid inside a pipeline, where it names a variable.
- **`grant` and `revoke`:** if a list is followed by `on`, it's a list of permissions; otherwise it's a role.
- **`->@name`:** after `->`, `@name` is an XML attribute step, not a session handle. Steps must be valid for the document's format (§8.6); for derived formats this is checked before the query runs.
- **`pop`:** `pop 10 from q` versus `pop q`: when `from` follows the first expression, that expression is the count.

---

## 16. Open questions

None.

### Decided (2026-11-22)
1. No persistent entity names in v1. Use `unique` fields; the CLI gets a startup script (`~/.polydbrc`) for binding usual handles. `@@` is reserved.
2. No kind inheritance in v1. `extends` and `trait` are reserved; traits are the preferred direction if field reuse is needed later.
3. Relation types support `max out N` and `max in N`. No minimums in v1.
4. Kinds are **extensible** by default: declared fields are enforced, and single entities may `add` their own extra fields. `closed` kinds forbid that. `set` never creates fields anywhere; new fields are always created with `add`. (Revised the same day: this replaces "closed by default", keeping typo protection while allowing per-entity fields as the requirements describe.)
5. Relation deletion is set per relation type: `on delete cascade` (default) or `restrict`.
6. `+` is numeric only; `++` joins and `--` removes. In `update`, `+=` is numeric, and `++=` / `--=` work on text and collections.
7. Doc paths: each base format defines its own `->` steps (XML gets element-name and `@attr` steps), and derived formats give typed results from their shape (§8.6).
8. Implementation clarifications (Phase 1, 2026-11-22):
   - `unset` keeps the field and its ID, so relations attached to the field survive. Only `drop` (or `alter kind … drop`) removes a field.
   - When `alter kind … add` declares a field that some entities already added themselves, the types must match apart from `?`. Those values are then checked against the declared type.
   - A definition change conflicts with any transaction writing data at the same time, so data can't be written under a definition that changed underneath it. Definitions change rarely, so these extra conflicts are rare too.
   - Constraint checks (`unique`, relation maximums, `restrict`) are protected against concurrent transactions: the transaction that commits second gets `conflict`.
9. Checker clarifications (Phase 2, 2026-11-22). The checker runs before a statement does and reports errors with positions:
   - Reading a field a kind doesn't declare is an `unknown_field` error (with a suggestion) for `closed` kinds. For extensible kinds and kindless entities it has type `any`, because the entity may have added it; it reads as null if absent.
   - `.field` on a `ref<K>` follows the ref and reads the field of the entity it points to.
   - **Show columns** are named by `as`, or else by the expression's text (`p.name`). Two columns with the same name are an error. After `show`, later steps see only the columns, by name or by the same expression (`show p.name | sort p.name`).
   - `union` lines up columns by position; both sides need the same number.
   - Aggregates in `show` or `let` without a `group by` before them aggregate the whole stream into one row (`find Person p | show count()`). Row values can't be mixed in without a `group by`.
   - `avg` of exact numbers (`int`, `bigint`, `decimal`) gives a `decimal`.
   - Text literals written to a field are converted (types.md §10.1) inside list, set, map and record literals too, and an `#id` literal written to a `ref` field becomes a ref.
   - `push` to a priority queue needs `priority`; other queues don't take one. `pop … as` only works as a pipeline step.
   - In `relate` and `unrelate`, the edge needs a direction. `unrelate a ~t~> b` can't filter on properties.
   - In `follow`, every node after the start must be a new variable; connecting bound variables needs `match`. A multi-hop edge can't bind a relation variable; use `follow path`.
   - `find Person` with no variable, or a pattern node named after a kind (`~works_at~> Company`), is an error that suggests adding a variable.
   - In `update`, a bare name that is both a pipeline variable and a field of the target is an error; write `p.name` for the field.
   - `limit`, `skip`, `default`, `history keep` and `set` values must be constants: no variables or fields, though parameters are fine.
   - A field's `check` runs only while that field holds a value: `age : int? check age >= 0` accepts an entity without an age. Checks may read the entity's other fields by name, and a check that evaluates to null passes.
10. Evaluation clarifications (Phase 2, 2026-11-22):
   - `int` overflow is a `limit` error (use `bigint` or `decimal`). Division by zero is a `type` error, except for floats, which give `inf` or `nan`.
   - Decimal division is exact when the result terminates. Otherwise it keeps 16 digits after the point (or more, if an operand has more), rounded half to even. Trailing zeros beyond the operands' own digits are dropped, so `10.00d / 4` is `2.50d` and `1d / 3` is `0.3333333333333333d`.
   - `round(x, n)` rounds half away from zero for every number type, and a negative `n` rounds left of the point (`round(1250, -2)` is `1300`). `cast` to an integer type rounds the same way. Fitting a value to `decimal(P,S)` uses the type's half-to-even rounding (types.md §4.5).
   - `and`, `or` and `not` use three-valued logic: `false and null` is false, `true or null` is true, `not null` is null, and otherwise a null operand gives null. `where` then treats null as false.
   - `matches` finds the pattern anywhere in the text; anchor it with `^` and `$` to match the whole text.
   - `x is T` tests the value's own type without conversions: `1 is int` is true and `1 is decimal` is false. `x is ref<K>` also checks the kind of the entity the ref points to.
   - A list position outside the list, a negative position, or a missing map key gives null. `substr` and `slice` clamp out-of-range positions.
   - `add_months` keeps the day of the month but clamps it to the last day of a shorter month: `add_months(d"2026-01-31", 1)` is `d"2026-02-28"`.
   - Aggregates skip nulls. Over no values, `count` gives 0, `collect` an empty list, `collect_set` an empty set, and the others null.
   - `now()` and `today()` are fixed for the whole statement, in UTC.
   - `typeof(x)` gives the type family (`"int"`, `"list"`), or `"doc<F>"` for documents.
   - A path value is a list alternating node refs and relation IDs. `len(path)` counts relations, `nodes(path)` and `rels(path)` pick them out.
11. Table formats (2026-11-22): csv and tsv derived formats take a `header` option and declare their columns, with `at n` for a position and `default` for empty or missing cells. Undeclared columns are ignored (§5.3).
13. Permissions (Phase 3, 2026-11-22):
   - **Entities of kinds you can't read are invisible:** scans and patterns skip them, reads through refs give null, and `degree` doesn't count relations to them. `find Kind x` without read on that kind, or naming such an entity by handle or ID, is a `permission` error.
   - Kindless entities are covered by database-level and server-level grants only.
   - `use` needs some permission on the database, and `show databases` lists only those. `create database`, `drop database` and `restore database` need admin on the server; `backup database` and `compact database` need admin on that database.
   - `relate` and `unrelate` need `relate` on the source's kind and `read` on the target's. Writing to an entity needs `write` on its kind, and `define` at kind level covers `alter kind`, `drop kind` and indexes on that kind.
   - Users, roles, grants and keys change at once, outside transactions: running one of those statements inside a transaction is an error. Admins of a database can grant permissions on it; roles and server grants need a server admin.
   - Grants on a kind follow it when it is renamed. `show grants for x` lists x's grants and those of its roles; users who aren't admins see only their own.
   - The built-in user `admin` has admin on the server and can't be dropped or lose that grant.
12. Sessions (Phase 2, 2026-11-22):
   - **Any error inside a transaction aborts it.** Later statements fail with `txn_aborted` until `rollback`, and `commit` rolls back and reports `txn_aborted` too (protocol.md §6.3). This stops the rest of a script from running as if the failed statement had worked.
   - Handles bound inside a transaction that rolls back are removed. `use` of another database clears the session's handles, since they name entities of one database.
   - `create database`, `drop database`, `backup database`, `restore database`, `compact database`, `export`, `import` and `use` aren't allowed inside a transaction.
   - `now()` and `today()` are the transaction's start time, so every statement in a transaction sees the same time.
   - `set timeout` stops a statement that runs longer, with a `limit` error; cancelling from the client does the same. `max_rows` is 0 (no limit) by default; `max_depth` (default 10) caps open-ended multi-hop patterns. `max_memory` caps the bytes a statement may hold (see Limits below).
   - `explain` on a data statement runs it in a scratch transaction that is rolled back and reports what would change or what blocks it; the scratch transaction sees committed data only. `explain analyze` on one runs it and reports the rows it changed and the time.
   - `explain` on a query (Phase 5) shows the plan as a table with the columns `step`, `detail` and `estimate`:
     - a `find` row per variable, in the order they're bound. It says how the variable is found (`scan kind Person`, `lookup for p = @ann`, `index person_age for p.age > 30` with every condition the range uses, followed by `, exact` when it holds them exactly (§7.5), `text index …`, or `…, for each p` when it uses an earlier variable) and the estimated entities (`n per row` for those).
     - a `top` row when `sort … limit` reads an index in order and stops early, or ranks a text index's matches by score and keeps the best;
     - then the steps, where steps the source applies marked `(checked at the source)`, and steps that ran a row at a time with the source, up to a limit, marked `(streamed with the source)`;
     - then warnings: a scan of every entity, variables no condition links (a cross product), `search()` without a text index, and an index that is still building and so isn't used.
   - `explain analyze` on a query runs it and adds `rows` and `time` columns: the rows each variable bound and each step produced, and each step's time. A streamed step has no time of its own: the source's includes it.
   - Introspection results are tables with a `section` column where they mix kinds of rows: `describe kind` lists the kind, its fields and its indexes; `describe @x` lists metadata, fields and relations in and out.
14. Query planning (Phase 5, 2026-11-23): plans never change results or row order (§7.5). An index answers a condition only when every entity the condition passes is sure to be in it. Rows that an index or an earlier condition rules out skip the other conditions, so errors those would raise on them don't happen. Estimates come from counting probes and, since Phase 6, sampled statistics.
15. Statistics (Phase 6, 2026-11-24): `analyze` is a contextual word, so existing names stay valid. `analyze kind K` needs read permission on K, samples committed data in its own transaction (so it works inside a transaction too), and returns the same table as `show stats kind K`. That table is exact for kinds no larger than the sample; a kind not yet sampled is sampled for the display without storing the result.
16. Database metadata (Phase 7, 2026-11-25): stored in the database's own store under one meta key, so backups carry it. `alter database` writes it in its own transaction and needs `admin` on the database; `doc` is a keyword, so the statement reads `doc = …` itself. `database::x` in a default or check is an error at run time, like other reads beyond the entity's own fields. An `as of` query reads the current metadata: it has no history.
