package logging

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type secretCfg struct{ User, Password string }

func (c secretCfg) LogValue() slog.Value {
	return slog.GroupValue(slog.String("user", c.User), slog.String("password", c.Password))
}

// logSecrets writes one record per leak path through l.
func logSecrets(l *slog.Logger) {
	l.Info("attrs",
		"password", "sec-1", "DB_PASSWORD", "sec-2", "X-Api-Key", "sec-3",
		"Authorization", "Bearer sec-4", "set-cookie", "sec-5", "clientSecret", "sec-6",
		"custom_pin", "sec-7", "user", "alice", "empty_token", "")
	l.Info("nested", slog.Group("req", slog.Group("headers", "cookie", "sec-8")),
		slog.Group("credentials", "user", "sec-9"), "cfg", secretCfg{User: "bob", Password: "sec-10"})
	l.With("refresh_token", "sec-11").WithGroup("oauth").Info("with", "access_token", "sec-12")
	l.WithGroup("secret").Info("group", "anything", "sec-13")
}

func assertRedacted(t *testing.T, out string) {
	t.Helper()
	assert.NotContains(t, out, "sec-", "a secret reached the output")
	assert.Contains(t, out, RedactedValue)
	assert.Contains(t, out, "alice", "non-sensitive values must stay")
	assert.Contains(t, out, "bob")
}

func TestConsole_RedactsSensitiveKeys(t *testing.T) {
	for _, env := range []string{EnvDevelopment, EnvProduction} {
		t.Run(env, func(t *testing.T) {
			resetSingleton(t)
			out := captureStdout(t, func() {
				require.NoError(t, InitGlobal(context.Background(), Config{
					ServiceName: "svc", Environment: env, RedactKeys: []string{"Custom_PIN"},
				}))
				logSecrets(Instance().Logger)
				logSecrets(slog.Default())
			})
			assertRedacted(t, out)
		})
	}
}

func TestAttach_RedactsRecordsForExporters(t *testing.T) {
	resetSingleton(t)
	var exported bytes.Buffer
	captureStdout(t, func() {
		require.NoError(t, InitGlobal(context.Background(), Config{
			ServiceName: "svc", Environment: EnvProduction, RedactKeys: []string{"custom_pin"},
		}))
		// A plain handler without ReplaceAttr stands in for the OTLP bridge.
		require.NoError(t, Attach(slog.NewJSONHandler(&exported, nil), nil))
		logSecrets(Instance().Logger)
	})
	assertRedacted(t, exported.String())
	assert.Equal(t, 4, strings.Count(exported.String(), "\n"))
}

func TestNewRedactHandlerAndRedactAttr(t *testing.T) {
	var a, b bytes.Buffer
	logSecrets(slog.New(NewRedactHandler(slog.NewJSONHandler(&a, nil), "custom_pin")))
	logSecrets(slog.New(slog.NewTextHandler(&b, &slog.HandlerOptions{ReplaceAttr: RedactAttr("custom_pin")})))
	assertRedacted(t, a.String())
	assertRedacted(t, b.String())
}

func TestRedactor_Matching(t *testing.T) {
	r := newRedactor([]string{" Tax-ID "})
	for _, k := range []string{"password", "PASSWORD", "db_password", "dbPassword", "x-api-key", "Set-Cookie", "private_key", "tax_id", "credentials"} {
		assert.True(t, r.sensitivity(k) == secret, k)
	}
	for _, k := range []string{"privateKey", "PrivateKey", "private.key", "apiKey", "pwd", "user_pwd", "jwt", "dsn", "database-dsn", "senha", "secretKey", "AWS_SECRET_ACCESS_KEY", "connectionString", "taxId"} {
		assert.True(t, r.sensitivity(k) == secret, k)
	}
	for _, k := range []string{"user", "msg", "level", "token_ttl", "token_count", "service", "passwords_checked", "key", "cwd", "public_key"} {
		assert.False(t, r.sensitivity(k) == secret, k)
	}
	assert.NotEmpty(t, DefaultRedactKeys())
}

// redactedOutputs logs args through both redaction paths: ReplaceAttr and the
// wrapper of attached handlers.
func redactedOutputs(args ...any) map[string]string {
	var replaced, wrapped bytes.Buffer
	slog.New(slog.NewJSONHandler(&replaced, &slog.HandlerOptions{ReplaceAttr: RedactAttr()})).Info("m", args...)
	slog.New(NewRedactHandler(slog.NewJSONHandler(&wrapped, nil))).Info("m", args...)
	return map[string]string{"RedactAttr": replaced.String(), "NewRedactHandler": wrapped.String()}
}

// Headers and string maps are logged as one value: their sensitive entries are
// masked by their own key.
func TestRedact_HeadersAndStringMaps(t *testing.T) {
	header := http.Header{"Authorization": {"Bearer sec-1"}, "Cookie": {"a=sec-2", "b=sec-3"}, "X-Api-Key": {"sec-4"}, "Accept": {"text/html"}}
	labels := map[string]string{"dbPassword": "sec-5", "region": "south"}
	query := url.Values{"access_token": {"sec-6"}, "page": {"7"}}
	for path, out := range redactedOutputs("headers", header, slog.Group("g", "labels", labels), "query", query) {
		assert.NotContains(t, out, "sec-", path)
		for _, kept := range []string{"text/html", "south", `"page":["7"]`, `"Authorization":["[REDACTED]"]`, `"dbPassword":"[REDACTED]"`} {
			assert.Contains(t, out, kept, path)
		}
	}
	assert.Equal(t, "Bearer sec-1", header.Get("Authorization"), "the caller's map is not changed")
	assert.Equal(t, "sec-5", labels["dbPassword"])
}

// Plurals hold secrets as text, but counts as numbers.
func TestRedact_PluralKeysKeepCounts(t *testing.T) {
	for path, out := range redactedOutputs(
		"tokens", []string{"sec-1"}, "passwords", "sec-2", "cookies", "sec-3", slog.Group("secrets", "db", "sec-4"),
		"max_tokens", 4096, "prompt_tokens", 17.5, slog.Group("tokens", "completion", 21), slog.Group("password", "length", 99)) {
		assert.NotContains(t, out, "sec-", path)
		assert.Contains(t, out, `"max_tokens":4096`, path)
		assert.Contains(t, out, `"prompt_tokens":17.5`, path)
		assert.Contains(t, out, `"completion":21`, path)
		assert.Contains(t, out, `"password":{"length":"[REDACTED]"}`, path)
	}
}
