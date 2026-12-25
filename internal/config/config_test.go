package config

import "testing"

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestLoadAplicaPadroes(t *testing.T) {
	c, err := Load(env(map[string]string{"DATABASE_URL": "postgresql://u:p@db:5432/x", "REMEDIATION_ALLOWED_HOSTS": " Simulator:9100 , b.example "}))
	if err != nil {
		t.Fatal(err)
	}
	if c.Addr != ":3000" || c.AuthUserHeader != "x-forwarded-email" || len(c.AllowedHosts) != 2 || c.AllowedHosts[0] != "simulator:9100" {
		t.Fatalf("%+v", c)
	}
}

func TestLoadRecusaConfiguracaoInvalidaSemVazarValores(t *testing.T) {
	cases := map[string]map[string]string{
		"DATABASE_URL":     {"DATABASE_URL": "mysql://u:senha-secreta@h/x"},
		"AUTH_USER_HEADER": {"DATABASE_URL": "postgres://h/x", "AUTH_USER_HEADER": "bad header"},
		"WEBHOOK_SECRET":   {"DATABASE_URL": "postgres://h/x", "WEBHOOK_SECRET": "curto"},
	}
	for name, m := range cases {
		_, err := Load(env(m))
		if err == nil {
			t.Fatalf("%s: deveria recusar", name)
		}
		if got := err.Error(); got != "Invalid or missing environment variable: "+name {
			t.Fatalf("mensagem: %q", got)
		}
	}
}

func TestDatadogAPIOpcional(t *testing.T) {
	base := map[string]string{"DATABASE_URL": "postgres://h/x"}
	with := func(extra map[string]string) map[string]string {
		m := map[string]string{}
		for k, v := range base {
			m[k] = v
		}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	if c, err := Load(env(base)); err != nil || c.Datadog != nil {
		t.Fatalf("sem chaves: %+v %v", c.Datadog, err)
	}
	c, err := Load(env(with(map[string]string{"DD_API_KEY": "12345678", "DD_APP_KEY": "abcdefgh", "DD_SITE": "datadoghq.eu"})))
	if err != nil || c.Datadog.BaseURL != "https://api.datadoghq.eu" {
		t.Fatalf("site: %+v %v", c.Datadog, err)
	}
	c, err = Load(env(with(map[string]string{"DD_API_KEY": "12345678", "DD_APP_KEY": "abcdefgh", "DD_API_BASE_URL": "http://simulator:9100/"})))
	if err != nil || c.Datadog.BaseURL != "http://simulator:9100" {
		t.Fatalf("override: %+v %v", c.Datadog, err)
	}
	for name, extra := range map[string]map[string]string{
		"DD_SITE":         {"DD_API_KEY": "12345678", "DD_APP_KEY": "abcdefgh", "DD_SITE": "evil.example"},
		"DD_API_KEY":      {"DD_API_KEY": "curta", "DD_APP_KEY": "abcdefgh"},
		"DD_API_BASE_URL": {"DD_API_KEY": "12345678", "DD_APP_KEY": "abcdefgh", "DD_API_BASE_URL": "ftp://x"},
	} {
		if _, err := Load(env(with(extra))); err == nil || err.Error() != "Invalid or missing environment variable: "+name {
			t.Errorf("%s: %v", name, err)
		}
	}
}
