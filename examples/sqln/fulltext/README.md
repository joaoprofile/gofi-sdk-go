# sqln — full-text search job

A **job** (no HTTP server): it opens PostgreSQL through `gofi`, applies the
migrations (the catalog, then its full-text index), runs a few full-text
searches, prints the results and exits.

```
fulltext/
├── .env                      # DATABASE_* (read automatically outside prod/stage)
├── .migrations/
│   ├── 000001_create_catalog.*   # schema + seed data
│   └── 000002_products_search.*  # rendered from searchIndex: do not edit
├── compose.yaml              # PostgreSQL on localhost:5433
├── main.go                   # gofi.New().With(database.New()) → searches → Shutdown
└── product/
    ├── search.go             # the fts.Index and the ranked, paged search
    └── migration_test.go     # fails when the index changed and its migration did not
```

## Run

```sh
cd examples/sqln/fulltext
docker compose up -d     # PostgreSQL on localhost:5433
go run .
docker compose down      # when you are done
```

Output:

```
== Words, without accents: "cafe eletrica" ==
  1  Cafeteira Elétrica           0.1905
  8  Chaleira Elétrica            0.0816
-- 2 found

== Ranked: "cafe" (in the name ranks above the description) ==
  2  Café em Grãos Especial       1.4000
  3  Moedor de Café Manual        1.4000
  1  Cafeteira Elétrica           0.4000
...
== Phrase and exclusion: `"cafe coado" -moedor` ==
  8  Chaleira Elétrica            0.4000
-- 1 found
...
== Search as you type: "note ultra" ==
  5  Notebook Ultrafino           1.0000
-- 1 found
```

## How the index is enforced

There is no full-text API taking a column name: a search exists only on an
`fts.Index`, and the index reaches the database through a migration rendered
from that same definition.

| When | What fails | How |
|------|------------|-----|
| `go test` | The index changed, its migration did not | `migration_test.go` compares `.migrations/000002_*` with `fts.Migration`; `go generate ./...` rewrites them |
| Service startup | The migration was not applied, or was applied from another definition | `fts.MustIndex` registers the index; `database.New()` reads its comment (`gofi-fts:v1:<hash of the DDL>`) from the catalog right after the migrations: `fts.ErrIndexMissing` / `fts.ErrIndexOutdated` stop the service |
| Every search | Same, for indexes built at run time (`fts.NewIndex`) | The connection checks each index once before its first search; the search never runs without it |

Declare the index at package level, in the package that searches it (here
the repository): any package linked into the binary registers its indexes,
nothing to list in `main`. With several databases,
`database.New(database.WithFullText(idx...))` checks only the given ones.

`DATABASE_FULLTEXT_POLICY` selects `verify` (default), `ensure` (creates a
missing index — refused in `stage`/`prod`) or `trust` (no check, for mocked
databases).

## What it shows

| Search | sqln API |
|--------|----------|
| Index definition (weights, language, accent folding), checked at startup | `fts.MustIndex`, `fts.Spec` |
| Migration from the definition | `fts.WriteMigration` / `fts.Migration` |
| Match, rank, page by relevance | `criteria.Match`, `Query.SelectRelevance`, `pagination.NewSort("relevance", DESC)` |
| `cafe eletrica`, `"phrase"`, `"two words"~3`, `-word`, `a OR b` | `fts.Websearch` (default) |
| Search as you type | `.Mode(fts.Prefix)` |
| One search box: operators when typed, else every word a prefix | `.Mode(fts.Auto)` |
| Prefixes on the words as written, not on their stems (PostgreSQL): `camis` finds "Camisetas", not "Cama"; with `Auto`, a word of `fts.WholeWordLength` (6) characters or more also matches by its stem (`bolsas` finds "Bolsa") | `fts.Spec{PrefixLexemes: true}` |
| Dynamic filter (`SEARCH`): relevance order, code by equality | `filter.Field{Search, SearchExact}`, `QueryParam.Order`, sort field `relevance` |
| Multi-tenant table: the index holds the tenant before the document (PostgreSQL) | `fts.Spec{Scope: []string{"tenant_id"}}` |
| Only stopwords or punctuation | `fts.ErrEmptySearch` → empty page |

### Did you mean

With `Suggest: true` the migration adds a lexicon table (`<name>_lex`).
`fts.RefreshLexicon` fills it from the indexed columns: run it from a job,
after bulk loads or periodically. When a search finds nothing:

```go
if page.TotalElements == 0 {
    if fixed, ok, err := sqln.SuggestSearch(ctx, s); err == nil && ok {
        // "Showing results for <fixed.Term()>": run fixed instead
    }
}
```

### Multi-tenant tables

A GIN index on the document alone serves every tenant: a common word or a
short prefix matches rows of all of them, and the tenant filter only drops
them afterwards. `Scope` puts plain columns before the document in the
index, through the `btree_gin` extension (created by the migration, kept on
down):

```go
var productSearch = fts.MustIndex("products", fts.Spec{
    Name:    "ftx_products_search",
    Columns: []fts.Column{{Name: "name", Weight: fts.A}},
    Scope:   []string{"tenant_id"},
})
// CREATE EXTENSION IF NOT EXISTS btree_gin;
// CREATE INDEX ftx_products_search ON products USING GIN (tenant_id, ftx_products_search_tsv);
```

The search then reads only the entries of the tenant, provided the query
filters every scope column by equality next to the match:

```go
criteria.From("products", "p").Select("p.id").
    Where(criteria.Eq("p.tenant_id", tenantID), criteria.Match(s))
```

With `Suggest` each scope has a lexicon of its own, so a word of one tenant
is never suggested to another. `Suggest` needs the values of the scope
columns and fails with `fts.ErrScopeRequired` without them:

```go
fixed, ok, err := sqln.SuggestSearch(ctx, s.Scope(tenantID))
```

The scope is part of the index comment: an index built without it is
reported outdated and needs its migration. MySQL cannot: a `FULLTEXT` index
holds only the searched columns, so rendering its migration fails
(`mysql.ErrScopedIndex`).

### Highlighting matches

```go
type Hit struct {
    ID      int64         `db:"id"`
    Snippet fts.Highlight `db:"snippet"`
}

q.SelectHighlight(s, "description", "snippet")   // a column of the index
hit.Snippet.Excerpt(30).HTML()                     // "… a <mark>café</mark> &lt;b&gt;…"
```

The database marks the matched words with private-use characters and the text
comes back unescaped: `HTML()` escapes it and adds only `<mark>`, and
`Fragments()` gives the runs for other renderers. Never write the raw value to
a page. Both databases evaluate the highlight after `ORDER BY … LIMIT`, so only
the rows of the page pay for it.

## PostgreSQL and MySQL

The same `fts.Spec` and the same queries run on both; `DATABASE_DRIVER=mysql`
only changes what is rendered.

| | PostgreSQL | MySQL |
|---|---|---|
| Match | `vector @@ to_tsquery(...)`, GIN index | `MATCH(...) AGAINST (? IN BOOLEAN MODE)`, `FULLTEXT` index |
| Weights A–D | `setweight` labels, `ts_rank_cd` | one `FULLTEXT` index per weight group, relevance summed with the same factors (1.0, 0.4, 0.2, 0.1) |
| Accents | `unaccent` text search configuration | accent-insensitive collation, required by the check |
| Stopwords | the language's list | the same list (PostgreSQL's), plus InnoDB's own |
| Synonyms (`Spec.Synonyms`) | `( 'notebook' \| 'laptop' )` | `+(notebook laptop)` |
| Proximity `"cafe coado"~3` | `<1>`…`<3>`, both orders | `"cafe coado"@4` |
| Highlight (`SelectHighlight`) | `ts_headline`, marks stems | `REGEXP_REPLACE`, marks words and accented forms |
| Did you mean (`Spec.Suggest`) | lexicon + `pg_trgm` | lexicon + `ngram` FULLTEXT; same choice (pg_trgm similarity, in Go) |
| Stemming | yes | no: `cafés` does not find `café` |
| Build without blocking writes | `Concurrently: true` (with `ExpressionIndex`) | not possible: the migration refuses it |
| Tenant in the index (`Spec.Scope`) | `GIN (tenant_id, document)`, `btree_gin` | not possible: the migration refuses it |

Words below `innodb_ft_min_token_size` are dropped from MySQL searches, and
`DATABASE_MIGRATION=true` works the same: sqln enables `multiStatements` on the
migration pool only, never on the query pools. Relevance values are not
comparable between the databases; the order they produce is.
