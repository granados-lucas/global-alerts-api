package metrics

import (
	"strings"
	"testing"
)

func TestContadorHistogramaEEscapeDeRotulos(t *testing.T) {
	Reset()
	Inc("remediation_runs_total", Labels{"status": "a\"b\\c\nd"})
	Add("webhook_requests_total", Labels{"provider": "datadog", "outcome": "applied"}, 2)
	Observe("webhook_duration_seconds", Labels{"provider": "datadog"}, 0.03)
	if Read("webhook_requests_total", Labels{"outcome": "applied", "provider": "datadog"}) != 2 {
		t.Fatal("rótulos em outra ordem devem cair na mesma série")
	}
	out := Render([]Gauge{{Name: "alerts", Help: "Alertas.", Samples: []Sample{{Labels: Labels{"state": "ok"}, Value: 3}}}})
	for _, want := range []string{
		`global_alerts_remediation_runs_total{status="a\"b\\c\nd"} 1`,
		`global_alerts_webhook_requests_total{outcome="applied",provider="datadog"} 2`,
		`global_alerts_webhook_duration_seconds_bucket{le="0.025",provider="datadog"} 0`,
		`global_alerts_webhook_duration_seconds_bucket{le="0.05",provider="datadog"} 1`,
		`global_alerts_webhook_duration_seconds_bucket{le="+Inf",provider="datadog"} 1`,
		`global_alerts_webhook_duration_seconds_count{provider="datadog"} 1`,
		"# TYPE global_alerts_alerts gauge", `global_alerts_alerts{state="ok"} 3`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("faltou %q em:\n%s", want, out)
		}
	}
}
