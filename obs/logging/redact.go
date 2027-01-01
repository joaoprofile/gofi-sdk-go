package logging

import (
	"context"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"unicode"
)

// RedactedValue replaces the value of a sensitive attribute.
const RedactedValue = "[REDACTED]"

// defaultRedactKeys are always masked. Case and separators do not count, and a
// key matches when it ends with an entry: db_password, X-Api-Key, privateKey.
// The plural of an entry (tokens, passwords) matches too, except for numbers:
// max_tokens=4096 is a count.
//
// Only the key decides. Entries of string maps and http.Header are matched by
// their own key; other types (structs, raw JSON, errors, the message) are
// logged as they are: give types that hold secrets a LogValue method.
var defaultRedactKeys = []string{
	"password", "passwd", "pwd", "senha", "secret", "token", "access_token", "refresh_token",
	"authorization", "cookie", "set-cookie", "jwt", "api_key", "apikey", "private_key",
	"secret_key", "secret_access_key", "passphrase", "client_secret", "credential", "credentials",
	"dsn", "connection_string",
}

// DefaultRedactKeys returns the attribute keys masked by every logger.
func DefaultRedactKeys() []string { return slices.Clone(defaultRedactKeys) }

// redactor matches attribute keys against the sensitive list.
type redactor struct{ keys []string }

func newRedactor(extra []string) *redactor {
	r := &redactor{}
	for _, k := range slices.Concat(defaultRedactKeys, extra) {
		if k = normalizeKey(k); k != "" && !slices.Contains(r.keys, k) {
			r.keys = append(r.keys, k)
		}
	}
	return r
}

// normalizeKey lowercases k and drops its separators, so that snake, kebab
// and camel case spell the same key.
func normalizeKey(k string) string {
	return strings.Map(func(c rune) rune {
		switch c {
		case '_', '-', '.', ' ':
			return -1
		}
		return unicode.ToLower(c)
	}, k)
}

// sensitivity is what a key says about its value.
type sensitivity uint8

const (
	harmless  sensitivity = iota
	countable             // the plural of a sensitive key: a number is a count
	secret
)

func (r *redactor) sensitivity(key string) sensitivity {
	k := normalizeKey(key)
	endsWith := func(s string) bool { return strings.HasSuffix(k, s) }
	if slices.ContainsFunc(r.keys, endsWith) {
		return secret
	}
	if singular, ok := strings.CutSuffix(k, "s"); ok {
		if k = singular; slices.ContainsFunc(r.keys, endsWith) {
			return countable
		}
	}
	return harmless
}

// hides reports whether v must be masked under a key of sensitivity s.
func (s sensitivity) hides(v slog.Value) bool {
	switch v.Kind() {
	case slog.KindInt64, slog.KindUint64, slog.KindFloat64, slog.KindBool, slog.KindDuration:
		return s == secret
	}
	return s != harmless
}

// replaceAttr is a slog.HandlerOptions.ReplaceAttr: it masks an attribute whose
// key, or the key of an enclosing group, is sensitive.
func (r *redactor) replaceAttr(groups []string, a slog.Attr) slog.Attr {
	if a.Value.Kind() == slog.KindGroup {
		return a // built-in handlers call ReplaceAttr on each member instead
	}
	s := r.sensitivity(a.Key)
	for _, g := range groups {
		s = max(s, r.sensitivity(g))
	}
	return r.value(a, s)
}

// redact resolves a and masks it, recursing into groups; used where
// ReplaceAttr is not available (attached handlers). group is the sensitivity
// of the enclosing groups.
func (r *redactor) redact(a slog.Attr, group sensitivity) slog.Attr {
	a.Value = a.Value.Resolve()
	s := max(group, r.sensitivity(a.Key))
	if a.Value.Kind() != slog.KindGroup {
		return r.value(a, s)
	}
	members := a.Value.Group()
	out := make([]slog.Attr, len(members))
	for i, m := range members {
		out[i] = r.redact(m, s)
	}
	return slog.Attr{Key: a.Key, Value: slog.GroupValue(out...)}
}

// value masks the value of a, which is not a group, or the sensitive entries
// it holds.
func (r *redactor) value(a slog.Attr, s sensitivity) slog.Attr {
	if s.hides(a.Value) {
		return mask(a)
	}
	if a.Value.Kind() == slog.KindAny {
		if m, ok := r.redactMap(a.Value.Any()); ok {
			a.Value = slog.AnyValue(m)
		}
	}
	return a
}

// redactMap returns a copy of v, a map from strings to strings or to lists of
// strings (http.Header, url.Values), with the values of sensitive keys masked;
// ok is false when v is something else or holds none.
func (r *redactor) redactMap(v any) (masked any, ok bool) {
	m := reflect.ValueOf(v)
	if m.Kind() != reflect.Map || m.Type().Key().Kind() != reflect.String {
		return nil, false
	}
	elem := m.Type().Elem()
	hidden := reflect.New(elem).Elem()
	switch {
	case elem.Kind() == reflect.String:
		hidden.SetString(RedactedValue)
	case elem.Kind() == reflect.Slice && elem.Elem().Kind() == reflect.String:
		hidden.Set(reflect.MakeSlice(elem, 1, 1))
		hidden.Index(0).SetString(RedactedValue)
	default:
		return nil, false
	}
	var out reflect.Value
	for _, k := range m.MapKeys() {
		if r.sensitivity(k.String()) == harmless || m.MapIndex(k).Len() == 0 {
			continue
		}
		if !out.IsValid() {
			out = reflect.MakeMapWithSize(m.Type(), m.Len())
			for it := m.MapRange(); it.Next(); {
				out.SetMapIndex(it.Key(), it.Value())
			}
		}
		out.SetMapIndex(k, hidden)
	}
	if !out.IsValid() {
		return nil, false
	}
	return out.Interface(), true
}

func mask(a slog.Attr) slog.Attr {
	if a.Value.Kind() == slog.KindString && a.Value.String() == "" {
		return a
	}
	return slog.String(a.Key, RedactedValue)
}

// RedactAttr returns a slog.HandlerOptions.ReplaceAttr that masks the values
// of sensitive keys (DefaultRedactKeys plus extra), for handlers built outside
// this package.
func RedactAttr(extra ...string) func(groups []string, a slog.Attr) slog.Attr {
	return newRedactor(extra).replaceAttr
}

// NewRedactHandler wraps h so records reach it with the values of sensitive
// keys (DefaultRedactKeys plus extra) masked; use it for handlers that take no
// ReplaceAttr, such as exporters. Attach already applies it.
func NewRedactHandler(h slog.Handler, extra ...string) slog.Handler {
	return &redactHandler{Handler: h, r: newRedactor(extra)}
}

// redactHandler masks sensitive attributes before they reach Handler.
type redactHandler struct {
	slog.Handler
	r     *redactor
	group sensitivity // the highest of the WithGroup names
}

func (h *redactHandler) Handle(ctx context.Context, rec slog.Record) error {
	out := slog.NewRecord(rec.Time, rec.Level, rec.Message, rec.PC)
	rec.Attrs(func(a slog.Attr) bool {
		out.AddAttrs(h.r.redact(a, h.group))
		return true
	})
	return h.Handler.Handle(ctx, out)
}

func (h *redactHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	masked := make([]slog.Attr, len(attrs))
	for i, a := range attrs {
		masked[i] = h.r.redact(a, h.group)
	}
	return &redactHandler{Handler: h.Handler.WithAttrs(masked), r: h.r, group: h.group}
}

func (h *redactHandler) WithGroup(name string) slog.Handler {
	return &redactHandler{Handler: h.Handler.WithGroup(name), r: h.r, group: max(h.group, h.r.sensitivity(name))}
}
