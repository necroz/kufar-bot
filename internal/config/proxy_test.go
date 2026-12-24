package config

import (
	"strings"
	"testing"
)

func TestLoadKufarProxyURL(t *testing.T) {
	env := map[string]string{
		"TELEGRAM_BOT_TOKEN": "123:abc",
		"ADMIN_TELEGRAM_IDS": "42",
		"KUFAR_PROXY_URL":    "http://10.77.0.2:18080",
	}
	cfg, err := Load(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.KufarProxyURL != "http://10.77.0.2:18080" {
		t.Fatalf("KufarProxyURL=%q", cfg.KufarProxyURL)
	}
}

func TestLoadKufarProxyURLRejectsBadWithoutLeaking(t *testing.T) {
	for _, proxy := range []string{"ftp://user:secret-pass@10.77.0.2:21", "://user:secret-pass@bad", "http://"} {
		env := map[string]string{
			"TELEGRAM_BOT_TOKEN": "123:abc",
			"ADMIN_TELEGRAM_IDS": "42",
			"KUFAR_PROXY_URL":    proxy,
		}
		_, err := Load(func(k string) string { return env[k] })
		if err == nil {
			t.Fatalf("KUFAR_PROXY_URL=%q: ожидалась ошибка", proxy)
		}
		if strings.Contains(err.Error(), "secret-pass") {
			t.Fatalf("ошибка содержит URL/секрет: %v", err)
		}
	}
}
