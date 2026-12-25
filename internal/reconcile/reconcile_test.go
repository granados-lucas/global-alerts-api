package reconcile_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/granados-lucas/global-alerts-api/internal/db/dbtest"
	am "github.com/granados-lucas/global-alerts-api/internal/domain/alertmachine"
	"github.com/granados-lucas/global-alerts-api/internal/providers"
	"github.com/granados-lucas/global-alerts-api/internal/reconcile"
)

type fakeSource struct {
	pages  [][]providers.ProviderMonitor
	limits int // quantas chamadas devolvem 429 antes de responder
	calls  int
	rl     providers.RateLimitInfo
}

func (f *fakeSource) ListMonitors(_ context.Context, page, _ int, _ []string) ([]providers.ProviderMonitor, providers.RateLimitInfo, error) {
	f.calls++
	if f.limits > 0 {
		f.limits--
		reset := 7.0
		rl := providers.RateLimitInfo{ResetSeconds: &reset}
		return nil, rl, &providers.RateLimitError{APIError: providers.APIError{Message: "Datadog rate limit reached (429)", Status: 429}, RateLimit: rl}
	}
	if page >= len(f.pages) {
		return nil, f.rl, nil
	}
	return f.pages[page], f.rl, nil
}

func monitor(id string, e am.Event) providers.ProviderMonitor {
	return providers.ProviderMonitor{ExternalID: id, Name: "monitor " + id, Application: "checkout", Event: e, RawState: "x", Tags: []string{}}
}

func service(t *testing.T, src providers.MonitorSource, sleeps *[]time.Duration) reconcile.Service {
	pool := dbtest.New(t)
	return reconcile.Service{
		Pool: pool, Known: func(string) bool { return true }, Source: func(string) providers.MonitorSource { return src },
		Sleep: func(_ context.Context, d time.Duration) { *sleeps = append(*sleeps, d) },
	}
}

func run(t *testing.T, s reconcile.Service, o reconcile.Options) reconcile.Run {
	t.Helper()
	r, err := s.Start(context.Background(), o, "tester", "manual")
	if err != nil {
		t.Fatal(err)
	}
	return s.Execute(context.Background(), r.ID, o)
}

func options(t *testing.T) reconcile.Options {
	o, _, err := reconcile.ParseRequest(nil)
	if err != nil {
		t.Fatal(err)
	}
	o.PageSize = 10
	return o
}

func TestLimiteDeUsoEsperaOResetETentaDeNovo(t *testing.T) {
	var sleeps []time.Duration
	src := &fakeSource{pages: [][]providers.ProviderMonitor{{monitor("1", am.Triggered)}}, limits: 2}
	s := service(t, src, &sleeps)
	r := run(t, s, options(t))
	if r.Status != "succeeded" || src.calls != 3 || len(sleeps) != 2 || sleeps[0] != 8*time.Second {
		t.Fatalf("status=%s chamadas=%d esperas=%v", r.Status, src.calls, sleeps)
	}
}

func TestLimiteDeUsoPersistenteFalhaDepoisDasTentativas(t *testing.T) {
	var sleeps []time.Duration
	src := &fakeSource{limits: 100}
	s := service(t, src, &sleeps)
	r := run(t, s, options(t))
	if r.Status != "failed" || src.calls != 6 || r.Error == nil {
		t.Fatalf("status=%s chamadas=%d erro=%v", r.Status, src.calls, r.Error)
	}
}

func TestLimiteDePaginasDeixaAExecucaoParcial(t *testing.T) {
	var sleeps []time.Duration
	page := make([]providers.ProviderMonitor, 10)
	for i := range page {
		page[i] = monitor(string(rune('a'+i)), am.Recovered)
	}
	src := &fakeSource{pages: [][]providers.ProviderMonitor{page, page, page}}
	s := service(t, src, &sleeps)
	o := options(t)
	o.MaxPages = 2
	r := run(t, s, o)
	if r.Status != "partial" || src.calls != 2 || r.Error == nil {
		t.Fatalf("status=%s chamadas=%d", r.Status, src.calls)
	}
}

func TestOrcamentoDeTempoDeixaAExecucaoParcial(t *testing.T) {
	var sleeps []time.Duration
	page := make([]providers.ProviderMonitor, 10)
	for i := range page {
		page[i] = monitor(string(rune('a'+i)), am.Recovered)
	}
	src := &fakeSource{pages: [][]providers.ProviderMonitor{page, page}}
	s := service(t, src, &sleeps)
	clock := time.Now()
	s.Now = func() time.Time { clock = clock.Add(6 * time.Minute); return clock }
	r := run(t, s, options(t))
	if r.Status != "partial" || r.Error == nil || *r.Error != "time budget exhausted before the last page" {
		t.Fatalf("status=%s erro=%v", r.Status, r.Error)
	}
}

func TestMonitorRepetidoEntrePaginasContaUmaVez(t *testing.T) {
	var sleeps []time.Duration
	page := make([]providers.ProviderMonitor, 10)
	for i := range page {
		page[i] = monitor(string(rune('a'+i)), am.Recovered)
	}
	src := &fakeSource{pages: [][]providers.ProviderMonitor{page, page[:3]}}
	s := service(t, src, &sleeps)
	r := run(t, s, options(t))
	if r.Status != "succeeded" || !strings.Contains(string(r.Summary), `"seen": 10`) {
		t.Fatalf("%s %s", r.Status, r.Summary)
	}
}

func TestStartRecusaFonteNaoConfigurada(t *testing.T) {
	var sleeps []time.Duration
	s := service(t, &fakeSource{}, &sleeps)
	s.Source = func(string) providers.MonitorSource { return nil }
	if _, err := s.Start(context.Background(), options(t), "x", "manual"); err == nil {
		t.Fatal("deveria recusar sem credenciais")
	}
}
