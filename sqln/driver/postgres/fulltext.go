package postgres

import (
	"slices"
	"strconv"
	"strings"

	"github.com/joaoprofile/gofi-sdk-go/sqln/driver"
)

var (
	_ driver.FullTextDialect      = PostgresDialect{}
	_ driver.ScopedSuggestDialect = PostgresDialect{}
)

// textConfig is the text search configuration of idx: the language, or a
// copy of it whose words pass through unaccent first.
func textConfig(idx *driver.TextIndex) string {
	if idx.Unaccent {
		return "gofi_" + idx.Language + "_unaccent"
	}
	return idx.Language
}

// regconfig is the configuration as a constant: an index expression only
// matches a query whose configuration is the same literal, never a parameter.
func regconfig(idx *driver.TextIndex) string {
	return "'" + textConfig(idx) + "'::regconfig"
}

// prefixConfig reads the unstemmed words of a PrefixLexemes index: the
// language's stopwords, no stemmer, accents folded with Unaccent.
func prefixConfig(idx *driver.TextIndex) string {
	if idx.Unaccent {
		return "gofi_" + idx.Language + "_prefix_unaccent"
	}
	return "gofi_" + idx.Language + "_prefix"
}

func prefixDictionary(idx *driver.TextIndex) string {
	return "gofi_" + idx.Language + "_prefix_dict"
}

// stopwordFiles are the languages PostgreSQL ships a <language>.stop for.
var stopwordFiles = map[string]bool{
	"danish": true, "dutch": true, "english": true, "finnish": true, "french": true,
	"german": true, "hungarian": true, "italian": true, "nepali": true, "norwegian": true,
	"portuguese": true, "russian": true, "spanish": true, "swedish": true, "turkish": true,
}

// wordTokens are the default parser's word tokens; the others (numbers,
// URLs, e-mails…) are never stemmed.
const wordTokens = "asciiword, word, numword, asciihword, hword, numhword, hword_asciipart, hword_part, hword_numpart"

func qualify(qualifier, column string) string {
	if qualifier == "" {
		return column
	}
	return qualifier + "." + column
}

// vectorExpr is the document of idx; the index and every query render it
// from the same definition, so the planner matches them. With
// PrefixLexemes the unstemmed words of every column follow the stems.
func vectorExpr(idx *driver.TextIndex, qualifier string) string {
	parts := columnVectors(idx, qualifier, regconfig(idx))
	pieces := regconfig(idx)
	if idx.PrefixLexemes {
		pieces = "'" + prefixConfig(idx) + "'::regconfig"
		parts = append(parts, columnVectors(idx, qualifier, pieces)...)
	}
	parts = append(parts, codePieceVectors(idx, qualifier, pieces)...)
	return strings.Join(parts, " || ")
}

// codePieceVectors holds the pieces of each Code column, read unstemmed
// when the index has prefix lexemes: punctuation turns into spaces and
// letters part from digits, so the parser reads VE901-9126 as ve, 901 and
// 9126 instead of ve901 and -9126. regexp_replace is immutable, as a
// generated column requires.
func codePieceVectors(idx *driver.TextIndex, qualifier, config string) []string {
	var out []string
	for _, c := range idx.Columns {
		if !c.Code {
			continue
		}
		pieces := "regexp_replace(regexp_replace(regexp_replace(coalesce(" + qualify(qualifier, c.Name) + ", ''), " +
			`'[^[:alnum:]]+', ' ', 'g'), '([[:alpha:]])([[:digit:]])', '\1 \2', 'g'), '([[:digit:]])([[:alpha:]])', '\1 \2', 'g')`
		v := "to_tsvector(" + config + ", " + pieces + ")"
		if c.Weight != 0 {
			v = "setweight(" + v + ", '" + string(c.Weight) + "')"
		}
		out = append(out, v)
	}
	return out
}

func columnVectors(idx *driver.TextIndex, qualifier, config string) []string {
	out := make([]string, len(idx.Columns))
	for i, c := range idx.Columns {
		v := "to_tsvector(" + config + ", coalesce(" + qualify(qualifier, c.Name) + ", ''))"
		if c.Weight != 0 {
			v = "setweight(" + v + ", '" + string(c.Weight) + "')"
		}
		out[i] = v
	}
	return out
}

// document is what the index covers: the stored column or the expression.
func document(idx *driver.TextIndex, qualifier string) string {
	if idx.Strategy == driver.StoredVector {
		return qualify(qualifier, idx.VectorColumn)
	}
	return "(" + vectorExpr(idx, qualifier) + ")"
}

func tsquery(idx *driver.TextIndex, param string) string {
	return "to_tsquery(" + regconfig(idx) + ", " + param + ")"
}

// tsqueryExpr renders the tsquery of q, binding its search strings. On a
// PrefixLexemes index, a group's whole words read the stems, its prefixes
// the unstemmed words through the prefix configuration, and a Whole prefix
// either: (to_tsquery(cfg, $1) && (to_tsquery(cfg, $2) || to_tsquery(prefix
// cfg, $3)) && to_tsquery(prefix cfg, $4)), parts without terms omitted. A
// query without prefixes renders as on any other index.
func (d PostgresDialect) tsqueryExpr(idx *driver.TextIndex, q driver.TextQuery, bind func(any) string) (string, bool) {
	if !idx.PrefixLexemes || !hasPrefix(q) {
		v, ok := d.TextSearchValue(idx, q)
		if !ok {
			return "", false
		}
		return tsquery(idx, bind(v)), true
	}
	prefixQuery := func(v string) string {
		return "to_tsquery('" + prefixConfig(idx) + "'::regconfig, " + bind(v) + ")"
	}
	groups := make([]string, 0, len(q))
	for _, g := range q {
		var whole, prefix, either driver.TextGroup
		for _, t := range g {
			switch {
			case !t.Prefix || len(t.Words) != 1:
				whole = append(whole, t)
			case t.Whole:
				either = append(either, t)
			default:
				prefix = append(prefix, t)
			}
		}
		var parts []string
		if v, ok := tsGroup(whole); ok {
			parts = append(parts, tsquery(idx, bind(v)))
		}
		for _, t := range either {
			stem, pre := t, t
			stem.Prefix, pre.Synonyms = false, nil
			parts = append(parts, "("+tsquery(idx, bind(tsTerm(stem)))+" || "+prefixQuery(tsTerm(pre))+")")
		}
		if v, ok := tsGroup(prefix); ok {
			parts = append(parts, prefixQuery(v))
		}
		switch len(parts) {
		case 0:
		case 1:
			groups = append(groups, parts[0])
		default:
			groups = append(groups, "("+strings.Join(parts, " && ")+")")
		}
	}
	switch len(groups) {
	case 0:
		return "", false
	case 1:
		return groups[0], true
	}
	return "(" + strings.Join(groups, " || ") + ")", true
}

func hasPrefix(q driver.TextQuery) bool {
	for _, g := range q {
		for _, t := range g {
			if t.Prefix && len(t.Words) == 1 {
				return true
			}
		}
	}
	return false
}

// TextSearchValue renders q in to_tsquery syntax. Words hold only letters,
// digits and marks, so quoting them as 'word' is enough; stopwords are left
// to to_tsquery, which drops them.
func (PostgresDialect) TextSearchValue(_ *driver.TextIndex, q driver.TextQuery) (string, bool) {
	groups := make([]string, 0, len(q))
	for _, g := range q {
		if v, ok := tsGroup(g); ok {
			groups = append(groups, v)
		}
	}
	switch len(groups) {
	case 0:
		return "", false
	case 1:
		return groups[0], true
	}
	return "( " + strings.Join(groups, " ) | ( ") + " )", true
}

// tsGroup renders the conjunction of the terms of g.
func tsGroup(g driver.TextGroup) (string, bool) {
	terms := make([]string, 0, len(g))
	for _, t := range g {
		if len(t.Words) > 0 {
			terms = append(terms, tsTerm(t))
		}
	}
	return strings.Join(terms, " & "), len(terms) > 0
}

// tsTerm renders a word, a word:* prefix, a 'phrase' <-> 'of words', a
// proximity (either order, 1 to Near positions apart) or the alternatives of
// a word and its synonyms.
func tsTerm(t driver.TextTerm) string {
	var s string
	grouped := false
	switch {
	case t.Near > 0 && len(t.Words) == 2:
		a, b := "'"+t.Words[0]+"'", "'"+t.Words[1]+"'"
		alts := make([]string, 0, 2*t.Near)
		for k := 1; k <= t.Near; k++ {
			d := " <" + strconv.Itoa(k) + "> "
			alts = append(alts, a+d+b, b+d+a)
		}
		s, grouped = "( "+strings.Join(alts, " | ")+" )", true
	case len(t.Synonyms) > 0 && len(t.Words) == 1:
		alts := []string{tsPhrase(t.Words)}
		for _, syn := range t.Synonyms {
			alts = append(alts, tsPhrase(syn))
		}
		s, grouped = "( "+strings.Join(alts, " | ")+" )", true
	default:
		s = tsPhrase(t.Words)
		if t.Prefix && len(t.Words) == 1 {
			s += ":*"
		}
	}
	if !t.Negate {
		return s
	}
	if len(t.Words) > 1 && !grouped {
		return "!(" + s + ")"
	}
	return "!" + s
}

func tsPhrase(words []string) string {
	quoted := make([]string, len(words))
	for i, w := range words {
		quoted[i] = "'" + w + "'"
	}
	return strings.Join(quoted, " <-> ")
}

func (d PostgresDialect) TextMatch(idx *driver.TextIndex, qualifier string, q driver.TextQuery, bind func(any) string) (string, bool) {
	tq, ok := d.tsqueryExpr(idx, q, bind)
	if !ok {
		return "", false
	}
	return document(idx, qualifier) + " @@ " + tq, true
}

// TextRank uses cover density, which rewards matched words close together;
// the column weights apply through the setweight labels of the document.
func (d PostgresDialect) TextRank(idx *driver.TextIndex, qualifier string, q driver.TextQuery, bind func(any) string) (string, bool) {
	tq, ok := d.tsqueryExpr(idx, q, bind)
	if !ok {
		return "", false
	}
	return "ts_rank_cd(" + document(idx, qualifier) + ", " + tq + ")", true
}

// headlineOptions mark every matched word of the whole text with the
// private-use markers; the caller cuts excerpts.
const headlineOptions = `'StartSel="` + driver.HighlightStart + `", StopSel="` + driver.HighlightEnd + `", HighlightAll=true'`

// TextHighlight uses ts_headline with the index configuration, so it marks
// what the search matches: stems ("cafés" for "cafe") and folded accents.
// PostgreSQL evaluates it after ORDER BY … LIMIT: only the page pays for it.
// The text is read with the stems only: on a PrefixLexemes index, a prefix
// longer than the stem of the word it starts is not marked.
func (d PostgresDialect) TextHighlight(idx *driver.TextIndex, qualifier, column string, q driver.TextQuery, bind func(any) string) (string, bool) {
	tq, ok := d.tsqueryExpr(idx, q, bind)
	if !ok {
		return "", false
	}
	return "ts_headline(" + regconfig(idx) + ", coalesce(" + qualify(qualifier, column) + ", ''), " +
		tq + ", " + headlineOptions + ")", true
}

// indexName qualifies the index with the table's schema, where PostgreSQL creates it.
func indexName(idx *driver.TextIndex) string {
	if i := strings.LastIndexByte(idx.Table, '.'); i >= 0 {
		return idx.Table[:i+1] + idx.Name
	}
	return idx.Name
}

// indexColumns are the key columns of the GIN index: the Scope columns,
// through btree_gin, then the document.
func indexColumns(idx *driver.TextIndex) string {
	return strings.Join(append(slices.Clone(idx.Scope), document(idx, "")), ", ")
}

// TextIndexDDL creates, for Unaccent, the extension and a configuration
// copied from the language whose words pass through unaccent before the
// stemmer; for PrefixLexemes, the configuration of the unstemmed words; for
// Scope, the btree_gin extension. The extensions and configurations are
// shared and kept on down. A Concurrently index is built in an isolated
// step: CREATE INDEX CONCURRENTLY cannot run inside a transaction block, so
// its comment follows in a step of its own.
func (PostgresDialect) TextIndexDDL(idx *driver.TextIndex, comment string) ([]driver.TextStep, error) {
	var steps []driver.TextStep
	if idx.Unaccent {
		cfg := textConfig(idx)
		stem := idx.Language + "_stem"
		if idx.Language == "simple" {
			stem = "simple"
		}
		steps = append(steps, driver.TextStep{Up: []string{
			"CREATE EXTENSION IF NOT EXISTS unaccent",
			"DO $$\nBEGIN\n" +
				"  IF NOT EXISTS (SELECT 1 FROM pg_ts_config WHERE cfgname = '" + cfg + "') THEN\n" +
				"    CREATE TEXT SEARCH CONFIGURATION " + cfg + " (COPY = " + idx.Language + ");\n" +
				"    ALTER TEXT SEARCH CONFIGURATION " + cfg + " ALTER MAPPING FOR hword, hword_part, word WITH unaccent, " + stem + ";\n" +
				"  END IF;\n" +
				"END $$",
		}})
	}
	if idx.PrefixLexemes {
		steps = append(steps, driver.TextStep{Up: []string{prefixConfigDDL(idx)}})
	}
	if len(idx.Scope) > 0 {
		steps = append(steps, driver.TextStep{Up: []string{"CREATE EXTENSION IF NOT EXISTS btree_gin"}})
	}
	var commentStmt []string
	if comment != "" {
		commentStmt = []string{"COMMENT ON INDEX " + indexName(idx) + " IS '" + strings.ReplaceAll(comment, "'", "''") + "'"}
	}
	switch {
	case idx.Strategy == driver.StoredVector:
		steps = append(steps, driver.TextStep{
			Up: append([]string{
				"ALTER TABLE " + idx.Table + " ADD COLUMN " + idx.VectorColumn + " tsvector GENERATED ALWAYS AS (" + vectorExpr(idx, "") + ") STORED",
				"CREATE INDEX " + idx.Name + " ON " + idx.Table + " USING GIN (" + indexColumns(idx) + ")",
			}, commentStmt...),
			Down: []string{
				"DROP INDEX IF EXISTS " + indexName(idx),
				"ALTER TABLE " + idx.Table + " DROP COLUMN IF EXISTS " + idx.VectorColumn,
			},
		})
	case idx.Concurrently:
		steps = append(steps, driver.TextStep{
			Up:       []string{"CREATE INDEX CONCURRENTLY " + idx.Name + " ON " + idx.Table + " USING GIN (" + indexColumns(idx) + ")"},
			Down:     []string{"DROP INDEX CONCURRENTLY IF EXISTS " + indexName(idx)},
			Isolated: true,
		})
		if commentStmt != nil {
			steps = append(steps, driver.TextStep{Up: commentStmt})
		}
	default:
		steps = append(steps, driver.TextStep{
			Up:   append([]string{"CREATE INDEX " + idx.Name + " ON " + idx.Table + " USING GIN (" + indexColumns(idx) + ")"}, commentStmt...),
			Down: []string{"DROP INDEX IF EXISTS " + indexName(idx)},
		})
	}
	if idx.Suggest {
		lex := idx.LexiconTable()
		columns, key := "term text PRIMARY KEY, word text NOT NULL, ndoc integer NOT NULL", "term gin_trgm_ops"
		if len(idx.Scope) > 0 { // one lexicon per scope: the words of a tenant are its own
			columns = "scope text NOT NULL, term text NOT NULL, word text NOT NULL, ndoc integer NOT NULL, PRIMARY KEY (scope, term)"
			key = "scope, " + key
		}
		steps = append(steps, driver.TextStep{
			Up: []string{
				"CREATE EXTENSION IF NOT EXISTS pg_trgm",
				"CREATE TABLE " + lex + " (" + columns + ")",
				"CREATE INDEX " + idx.Name + "_lexg ON " + lex + " USING GIN (" + key + ")",
			},
			Down: []string{"DROP TABLE IF EXISTS " + lex},
		})
	}
	return steps, nil
}

// prefixConfigDDL creates the configuration of the unstemmed words: a
// simple dictionary with the language's stopwords, behind unaccent for
// Unaccent, for every word token.
func prefixConfigDDL(idx *driver.TextIndex) string {
	dict, cfg := prefixDictionary(idx), prefixConfig(idx)
	options := "TEMPLATE = simple"
	if stopwordFiles[idx.Language] {
		options += ", STOPWORDS = " + idx.Language
	}
	dicts := dict
	if idx.Unaccent {
		dicts = "unaccent, " + dict
	}
	return "DO $$\nBEGIN\n" +
		"  IF NOT EXISTS (SELECT 1 FROM pg_ts_dict WHERE dictname = '" + dict + "') THEN\n" +
		"    CREATE TEXT SEARCH DICTIONARY " + dict + " (" + options + ");\n" +
		"  END IF;\n" +
		"  IF NOT EXISTS (SELECT 1 FROM pg_ts_config WHERE cfgname = '" + cfg + "') THEN\n" +
		"    CREATE TEXT SEARCH CONFIGURATION " + cfg + " (COPY = " + idx.Language + ");\n" +
		"    ALTER TEXT SEARCH CONFIGURATION " + cfg + " ALTER MAPPING FOR " + wordTokens + " WITH " + dicts + ";\n" +
		"  END IF;\n" +
		"END $$"
}

// prefixSample is read by the prefix configuration in TextChecks: its words
// must come back unstemmed, accents folded with Unaccent.
const prefixSample = "Camisetas Tênis"

// TextCandidates uses pg_trgm's % operator, served by the GIN trigram index
// (pg_trgm.similarity_threshold, 0.3 by default). On a scoped index it finds
// nothing: no entry has an empty scope.
func (d PostgresDialect) TextCandidates(idx *driver.TextIndex, key string, bind func(any) string) string {
	return d.ScopedTextCandidates(idx, "", key, bind)
}

// ScopedTextCandidates filters by scope inside the same index, which holds
// both columns through btree_gin.
func (PostgresDialect) ScopedTextCandidates(idx *driver.TextIndex, scope, key string, bind func(any) string) string {
	var filter string
	if len(idx.Scope) > 0 {
		filter = "scope = " + bind(scope) + " AND "
	}
	p := bind(key)
	return "SELECT word, term, ndoc FROM " + idx.LexiconTable() + " WHERE " + filter + "term % " + p +
		" ORDER BY similarity(term, " + p + ") DESC, ndoc DESC LIMIT 50"
}

// TextIndexLookup finds a valid GIN index of that name on the table,
// resolved through the search_path like the queries are. A CONCURRENTLY
// build that failed leaves an invalid index, which reads as missing.
func (PostgresDialect) TextIndexLookup(idx *driver.TextIndex) (string, []any) {
	return `SELECT COALESCE(obj_description(i.indexrelid, 'pg_class'), '')
FROM pg_index i
JOIN pg_class ic ON ic.oid = i.indexrelid
JOIN pg_am am ON am.oid = ic.relam
WHERE i.indrelid = to_regclass($1) AND ic.relname = $2 AND am.amname = 'gin' AND i.indisvalid`, []any{idx.Table, idx.Name}
}

// TextChecks requires the lexicon of Suggest, scoped like the index, and that the prefix
// configuration of PrefixLexemes reads words unstemmed: it is created only
// when missing, so one made otherwise under its name would be kept. The
// configurations and the extensions are dependencies of the index or
// lexicon, which cannot exist without them.
func (PostgresDialect) TextChecks(idx *driver.TextIndex) []driver.TextCheck {
	var checks []driver.TextCheck
	if idx.PrefixLexemes {
		want := "'camisetas':1 'tenis':2"
		if !idx.Unaccent {
			want = "'camisetas':1 'tênis':2"
		}
		checks = append(checks, driver.TextCheck{
			Query: "SELECT COALESCE((SELECT to_tsvector(c.oid::regconfig, $2)::text FROM pg_ts_config c WHERE c.cfgname = $1), 'missing')",
			Args:  []any{prefixConfig(idx), prefixSample},
			Want:  want,
			What:  "text search configuration " + prefixConfig(idx),
			Index: true,
		})
	}
	if idx.Suggest {
		query := "SELECT CASE WHEN to_regclass($1) IS NULL THEN 'missing' ELSE 'present' END"
		if len(idx.Scope) > 0 {
			query = "SELECT CASE WHEN to_regclass($1) IS NULL THEN 'missing' WHEN EXISTS (SELECT 1 FROM pg_attribute" +
				" WHERE attrelid = to_regclass($1) AND attname = 'scope' AND NOT attisdropped) THEN 'present' ELSE 'not scoped' END"
		}
		checks = append(checks, driver.TextCheck{
			Query: query,
			Args:  []any{idx.LexiconTable()},
			Want:  "present",
			What:  "lexicon " + idx.LexiconTable(),
			Index: true,
		})
	}
	return checks
}
