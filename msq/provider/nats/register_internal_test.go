package nats

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/joaoprofile/gofi-sdk-go/msq"
)

func TestConfigFrom(t *testing.T) {
	cfg, err := configFrom(msq.ProviderConfig{ClientName: "billing", Addr: "nats:4222", User: "u", Password: "p", UseTLS: true})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.URL != "tls://nats:4222" || cfg.Name != "billing" || cfg.User != "u" || cfg.Password != "p" || cfg.TLS == nil {
		t.Errorf("not mapped: %+v", cfg)
	}
}

func TestConfigFromTLSBlock(t *testing.T) {
	cfg, err := configFrom(msq.ProviderConfig{Addr: "nats:4222", TLS: msq.TLSConfig{ServerName: "nats.internal"}})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.URL != "tls://nats:4222" || cfg.TLS.ServerName != "nats.internal" {
		t.Errorf("TLS block not mapped: %v %+v", cfg.URL, cfg.TLS)
	}
	cfg, _ = configFrom(msq.ProviderConfig{Addr: "nats:4222"})
	if cfg.URL != "nats://nats:4222" || cfg.TLS != nil {
		t.Errorf("plaintext must stay plaintext: %+v", cfg)
	}
	if _, err := configFrom(msq.ProviderConfig{TLS: msq.TLSConfig{KeyFile: "k.pem"}}); err == nil {
		t.Error("an invalid TLS block must fail")
	}
}

func TestConfigRedactsSecrets(t *testing.T) {
	cfg := Config{URL: "nats://n:4222", Token: "s3cret-token", User: "u", Password: "s3cret-pw"}
	js, _ := json.Marshal(cfg)
	for _, out := range []string{fmt.Sprintf("%v", cfg), fmt.Sprintf("%+v", cfg), fmt.Sprintf("%#v", cfg), string(js), cfg.LogValue().String()} {
		if strings.Contains(out, "s3cret") || !strings.Contains(out, "REDACTED") {
			t.Errorf("secret not redacted: %s", out)
		}
	}
}

// URL may list servers with credentials in the userinfo.
func TestConfigRedactsURLCredentials(t *testing.T) {
	cfg := Config{URL: "nats://u:s3cret-pw@n1:4222, nats://s3cret-token@n2:4222,n3:4222,u:s3cret@n4,nats://u:s3cret%zz@n5"}
	js, _ := json.Marshal(cfg)
	for _, out := range []string{fmt.Sprintf("%v", cfg), fmt.Sprintf("%+v", cfg), fmt.Sprintf("%#v", cfg), string(js), cfg.LogValue().String()} {
		if strings.Contains(out, "s3cret") {
			t.Errorf("secret not redacted: %s", out)
		}
		for _, host := range []string{"n1:4222", "n2:4222", "n3:4222", "n4", "n5"} {
			if !strings.Contains(out, host) {
				t.Errorf("host %s missing: %s", host, out)
			}
		}
	}
}

func TestNewErrorHidesURLCredentials(t *testing.T) {
	for _, u := range []string{"nats://u:s3cret@127.0.0.1:1", "nats://u:s3cret%zz@127.0.0.1:1"} {
		_, err := New(Config{URL: u})
		if err == nil || strings.Contains(err.Error(), "s3cret") || !strings.Contains(err.Error(), "127.0.0.1:1") {
			t.Errorf("err = %v, want the server without its credentials", err)
		}
	}
}
