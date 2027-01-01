package cache

import (
	"context"
	"errors"
	"testing"

	"github.com/redis/go-redis/v9"
)

func TestRedisOptions_TLS(t *testing.T) {
	if redisOptions(Config{URI: "cache:6380", TLS: true}).TLSConfig == nil {
		t.Fatal("TLSConfig must be set when TLS is enabled")
	}
	if redisOptions(Config{URI: "cache:6379"}).TLSConfig != nil {
		t.Fatal("TLS must stay off by default")
	}
}

// go-redis repeats the address in its errors and its log: one that is a URL or
// holds credentials, which never connected, is not handed to it.
func TestRedisOptions_RefusesURLs(t *testing.T) {
	for _, uri := range []string{"redis://u:s3cret@cache:6379", "u:s3cret@cache:6379", "redis://cache:6379"} {
		opts := redisOptions(Config{URI: uri})
		if opts.Addrs[0] != "" {
			t.Errorf("address handed to go-redis: %q", opts.Addrs[0])
		}
		client := redis.NewUniversalClient(opts)
		if err := client.Ping(context.Background()).Err(); !errors.Is(err, ErrInvalidURI) {
			t.Errorf("%s: err = %v, want ErrInvalidURI", uri, err)
		}
		_ = client.Close()
	}
	for _, uri := range []string{"cache:6379", "[::1]:6379", "/run/redis@1.sock"} {
		if opts := redisOptions(Config{URI: uri}); opts.Addrs[0] != uri || opts.Dialer != nil {
			t.Errorf("%s: not kept", uri)
		}
	}
}
