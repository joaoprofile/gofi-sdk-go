package cache

import "errors"

// ErrInvalidURI is returned by every command when Config.URI is a URL or holds
// credentials; the message does not repeat it.
var ErrInvalidURI = errors.New("cache: URI must be host:port, without scheme or credentials")

// Config holds the Redis connection settings and key namespace for the cache.
// gofi's cache and database components populate it from CACHE_* and APP_NAME; tests call
// Configure directly. Set it before the first cache access.
type Config struct {
	URI      string // host:port, or the path of a unix socket
	Password string
	TLS      bool // enables TLS 1.2+ to the Redis server
	// Prefix namespaces every key as "<Prefix>::<name>".
	Prefix string
}

// cfg is the package-level cache configuration consumed by NewCacheRedis and
// key prefixing. It is intentionally not read from the environment so the sqln
// module stays decoupled from base/environment.
var cfg Config

// Configure sets the package-level cache configuration. Call it before the
// first cache access (NewCacheRedis / InstanceRedis / any Cache operation).
func Configure(c Config) {
	cfg = c
}
