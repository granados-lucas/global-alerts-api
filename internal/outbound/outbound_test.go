package outbound

import "testing"

func ptr[T any](v T) *T { return &v }

var alertStates = []string{"ok", "warn", "alert", "no_data"}

func TestNormalizeAplicaPadroes(t *testing.T) {
	c, issues := Normalize(Input{Name: " fix ", Mode: "webhook", URL: "http://simulator:9100/remediate/hook"}, alertStates, "")
	if len(issues) != 0 {
		t.Fatal(issues)
	}
	if c.Name != "fix" || c.Method != "POST" || c.TimeoutMs != 5000 || !c.Enabled || len(c.TriggerStates) != 1 || c.TriggerStates[0] != "alert" {
		t.Fatalf("%+v", c)
	}
}

func TestNormalizeRecusa(t *testing.T) {
	cases := []struct {
		name string
		in   Input
	}{
		{"url com credencial", Input{Name: "x", Mode: "api", URL: "https://u:p@host/x"}},
		{"url não http", Input{Name: "x", Mode: "api", URL: "ftp://host/x"}},
		{"modo inválido", Input{Name: "x", Mode: "soap", URL: "https://host/x"}},
		{"método inválido", Input{Name: "x", Mode: "api", URL: "https://host/x", Method: ptr("TRACE")}},
		{"cabeçalho sensível sem env:", Input{Name: "x", Mode: "api", URL: "https://host/x", Headers: map[string]string{"Authorization": "Bearer abc"}}},
		{"nome de cabeçalho inválido", Input{Name: "x", Mode: "api", URL: "https://host/x", Headers: map[string]string{"a b": "1"}}},
		{"timeout fora da faixa", Input{Name: "x", Mode: "api", URL: "https://host/x", TimeoutMs: ptr(50)}},
		{"gatilho inexistente", Input{Name: "x", Mode: "api", URL: "https://host/x", TriggerStates: []string{"critical"}}},
		{"sem gatilho", Input{Name: "x", Mode: "api", URL: "https://host/x", TriggerStates: []string{}}},
		{"webhook com GET", Input{Name: "x", Mode: "webhook", URL: "https://host/x", Method: ptr("GET")}},
		{"webhook com corpo", Input{Name: "x", Mode: "webhook", URL: "https://host/x", BodyTemplate: ptr("{}")}},
		{"nome vazio", Input{Name: " ", Mode: "api", URL: "https://host/x"}},
	}
	for _, c := range cases {
		if _, issues := Normalize(c.in, alertStates, ""); len(issues) == 0 {
			t.Errorf("%s: deveria recusar", c.name)
		}
	}
}

func TestSegredoPorReferenciaEAceito(t *testing.T) {
	_, issues := Normalize(Input{Name: "x", Mode: "api", URL: "https://host/x", Headers: map[string]string{"Authorization": "env:SIMULATOR_REMEDIATION_TOKEN", "X-Trace": "abc"}}, alertStates, "")
	if len(issues) != 0 {
		t.Fatal(issues)
	}
}
