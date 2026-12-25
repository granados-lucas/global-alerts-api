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
