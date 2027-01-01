package fts

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/joaoprofile/gofi-sdk-go/sqln/driver"
)

// Mode selects how a search string is read.
type Mode uint8

const (
	// Websearch (default): words must all match; "quoted text" is a phrase,
	// "two words"~N finds them at most N positions apart in either order
	// (N up to MaxNear), -word or -"phrase" excludes, and OR separates
	// alternatives. Words of a Spec.Synonyms group match each other.
	Websearch Mode = iota
	// AllTerms: every word must match; no operators.
	AllTerms
	// AnyTerm: at least one word must match; no operators.
	AnyTerm
	// Prefix: every word must match as a word prefix, for search-as-you-type.
	Prefix
	// Phrase: the words must appear together, in order.
	Phrase
	// Auto reads the text as Websearch when it uses an operator: a "quote",
	// a word starting with '-' or the upper-case word OR. Otherwise every
	// word must match as a prefix (Prefix), words of one character dropped,
	// since a one-letter prefix matches most of the index; nothing left is
	// ErrEmptySearch. On an index with Spec.PrefixLexemes the prefixes match
	// the words as written, and a word of WholeWordLength characters or more
	// also matches whole, by its stem: "camis" finds "camisetas" but not
	// "cama" (stem 'cam'), and "camisetas" finds "camiseta".
	Auto
)

// WholeWordLength is the length, in characters, from which Auto also
// matches a word whole, by its stem, on an index with Spec.PrefixLexemes: a
// shorter word is more often a fragment, and stemming one cuts it to the
// stem of other words.
const WholeWordLength = 6

// Bounds of a search string.
const (
	MaxTermLength = 256 // characters
	MaxTerms      = 16  // words and phrases
	MaxNear       = 10  // positions of a "two words"~N proximity search
)

// Search is a search string on an Index. Build it with Index.Search and pass
// it to criteria.Match, criteria.ByRelevance or Query.SelectRelevance.
type Search struct {
	index     *Index
	term      string
	mode      Mode
	qualifier string
	scope     string // the lexicon key of Scope, "" when unset
	scopeErr  error
}

// Search returns a Websearch over the index for term, which may come from a
// request: it is always bound as a parameter and reduced to plain words.
func (i *Index) Search(term string) Search {
	return Search{index: i, term: term}
}

// Mode returns s read in mode m.
func (s Search) Mode(m Mode) Search {
	s.mode = m
	return s
}

// On qualifies the indexed columns with an alias. criteria resolves it from
// the query's FROM and JOIN tables; set it when the table is joined twice or
// when building a bare clause (criteria.BuildClause). Trusted input only.
func (s Search) On(qualifier string) Search {
	s.qualifier = qualifier
	return s
}

// Scope sets the values of the Spec.Scope columns, in that order, that
// Suggest reads the lexicon of: integers, strings, booleans or types that
// store as one (uuid.UUID). It does not filter the search itself: keep the
// equality on the scope columns in the query.
func (s Search) Scope(values ...any) Search {
	s.scope, s.scopeErr = scopeKey(values)
	return s
}

// Index returns the searched index.
func (s Search) Index() *Index { return s.index }

// Qualifier returns the alias set by On.
func (s Search) Qualifier() string { return s.qualifier }

// Query parses the search string. It fails with ErrInvalidSearch above the
// bounds and with ErrEmptySearch when no word remains.
func (s Search) Query() (driver.TextQuery, error) {
	if s.index == nil {
		return nil, fmt.Errorf("%w: search without an index", ErrInvalidIndex)
	}
	if n := utf8.RuneCountInString(s.term); n > MaxTermLength {
		return nil, fmt.Errorf("%w: %d characters exceed %d", ErrInvalidSearch, n, MaxTermLength)
	}
	q := parse(s.term, s.mode, s.index.def.PrefixLexemes)
	n := 0
	for _, g := range q {
		n += len(g)
	}
	if n > MaxTerms {
		return nil, fmt.Errorf("%w: %d terms exceed %d", ErrInvalidSearch, n, MaxTerms)
	}
	if len(q) == 0 {
		return nil, ErrEmptySearch
	}
	s.index.expand(q)
	return q, nil
}

// Value renders the search string bound to the match and rank expressions
// of d. On an index with Spec.PrefixLexemes, PostgreSQL binds the prefixes
// apart from the whole words, so the bound strings differ from it.
func (s Search) Value(d driver.FilterDialect) (string, error) {
	fd, ok := d.(driver.FullTextDialect)
	if !ok {
		return "", fmt.Errorf("%w: %T", ErrUnsupported, d)
	}
	q, err := s.Query()
	if err != nil {
		return "", err
	}
	v, ok := fd.TextSearchValue(&s.index.def, q)
	if !ok {
		return "", ErrEmptySearch
	}
	return v, nil
}

// parse reads term in mode; typed is Auto on an index with prefix lexemes.
func parse(term string, mode Mode, typed bool) driver.TextQuery {
	switch mode {
	case AllTerms, Prefix:
		return allTerms(term, mode == Prefix, 1)
	case Auto:
		switch {
		case usesOperators(term):
			return parseWebsearch(term)
		case typed:
			return typedTerms(term)
		}
		return allTerms(term, true, 2)
	case AnyTerm:
		var q driver.TextQuery
		for _, w := range splitWords(term) {
			q = append(q, driver.TextGroup{{Words: []string{w}}})
		}
		return q
	case Phrase:
		words := splitWords(term)
		if len(words) == 0 {
			return nil
		}
		return driver.TextQuery{{{Words: words}}}
	default:
		return parseWebsearch(term)
	}
}

// allTerms requires every word of at least minLen characters, as a prefix
// when prefix is set.
func allTerms(term string, prefix bool, minLen int) driver.TextQuery {
	var g driver.TextGroup
	for _, w := range splitWords(term) {
		if utf8.RuneCountInString(w) >= minLen {
			g = append(g, driver.TextTerm{Words: []string{w}, Prefix: prefix})
		}
	}
	return keepPositive(driver.TextQuery{g})
}

// typedTerms is Auto's prefix reading on an index with prefix lexemes:
// words of WholeWordLength or more also match whole (see Auto).
func typedTerms(term string) driver.TextQuery {
	q := allTerms(term, true, 2)
	for _, g := range q {
		for i, t := range g {
			g[i].Whole = utf8.RuneCountInString(t.Words[0]) >= WholeWordLength
		}
	}
	return q
}

// usesOperators reports whether term holds the Websearch syntax Auto
// recognizes: a quote, a word negated with '-' (as parseWebsearch reads it)
// or the upper-case word OR.
func usesOperators(term string) bool {
	if strings.ContainsRune(term, '"') {
		return true
	}
	rs := []rune(term)
	for i, r := range rs {
		if r == '-' && (i == 0 || unicode.IsSpace(rs[i-1])) && i+1 < len(rs) && isWordRune(rs[i+1]) {
			return true
		}
	}
	return slices.Contains(strings.FieldsFunc(term, func(r rune) bool { return !isWordRune(r) }), "OR")
}

// parseWebsearch reads words, "phrases", "two words"~N, -exclusions and OR.
// A '-' only negates at the start of a token: in "e-mail" it separates two
// words.
func parseWebsearch(term string) driver.TextQuery {
	var q driver.TextQuery
	var g driver.TextGroup
	rs := []rune(term)
	for i := 0; i < len(rs); {
		r := rs[i]
		negate := false
		if r == '-' && (i == 0 || unicode.IsSpace(rs[i-1])) && i+1 < len(rs) && (rs[i+1] == '"' || isWordRune(rs[i+1])) {
			negate = true
			i++
			r = rs[i]
		}
		switch {
		case r == '"':
			end := i + 1
			for end < len(rs) && rs[end] != '"' {
				end++
			}
			words := splitWords(string(rs[i+1 : end]))
			i = end + 1
			near := 0
			if i < len(rs) && rs[i] == '~' {
				j := i + 1
				for j < len(rs) && rs[j] >= '0' && rs[j] <= '9' && j-i <= 3 {
					near = near*10 + int(rs[j]-'0')
					j++
				}
				i = j
			}
			if len(words) > 0 {
				t := driver.TextTerm{Words: words, Negate: negate}
				if len(words) == 2 && near > 0 {
					t.Near = min(near, MaxNear)
				}
				g = append(g, t)
			}
		case isWordRune(r):
			end := i
			for end < len(rs) && isWordRune(rs[end]) {
				end++
			}
			w := strings.ToLower(string(rs[i:end]))
			if w == "or" && !negate {
				if len(g) > 0 {
					q = append(q, g)
					g = nil
				}
			} else {
				g = append(g, driver.TextTerm{Words: []string{w}, Negate: negate})
			}
			i = end
		default:
			i++
		}
	}
	if len(g) > 0 {
		q = append(q, g)
	}
	return keepPositive(q)
}

// keepPositive drops groups without a positive term: an exclusion alone
// would match almost every row and cannot use the index.
func keepPositive(q driver.TextQuery) driver.TextQuery {
	out := q[:0]
	for _, g := range q {
		for _, t := range g {
			if !t.Negate {
				out = append(out, g)
				break
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r)
}

// splitWords returns the lower-cased runs of letters, digits and marks.
func splitWords(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !isWordRune(r) })
}
