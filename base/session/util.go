package session

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"sync/atomic"
	"time"
)

var sessionCounter atomic.Uint64

func GenerateSessionID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)

	counter := sessionCounter.Add(1)

	return fmt.Sprintf(
		"session_%s_%x_%x",
		hex.EncodeToString(b),
		time.Now().UnixNano(),
		counter,
	)
}

// NewKey builds a short key from prefix and parts. Parts are joined with "|"
// before hashing, so NewKey(p, "a|b") equals NewKey(p, "a", "b"): do not pass
// user input that may contain "|".
func NewKey(prefix string, parts ...any) string {
	var b strings.Builder
	b.WriteString(prefix)
	for _, part := range parts {
		b.WriteRune('|')
		b.WriteString(fmt.Sprintf("%v", part))
	}
	hash := sha256.Sum256([]byte(b.String()))
	return fmt.Sprintf("%s:%s", prefix, hex.EncodeToString(hash[:])[:16])
}
