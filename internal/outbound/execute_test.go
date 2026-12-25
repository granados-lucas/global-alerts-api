package outbound

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

func target(srv *httptest.Server, mutate func(*Target)) Target {
	t := Target{Mode: "webhook", URL: srv.URL, Method: "POST", Headers: map[string]string{}, TimeoutMs: 2000}
	if mutate != nil {
		mutate(&t)
	}
	return t
}

func hostOf(srv *httptest.Server) []string {
	u, _ := url.Parse(srv.URL)
	return []string{u.Host}
}

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestDestinoForaDaListaEPulado(t *testing.T) {
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	defer srv.Close()
	e := NewExecutor([]string{"outro.example"}, env(nil))
	out := e.Run(context.Background(), target(srv, nil), Spec{Payload: map[string]any{}})
	if out.Status != "skipped" || called || out.Error == nil || *out.Error != "destination not in REMEDIATION_ALLOWED_HOSTS" {
		t.Fatalf("got %+v called=%v", out, called)
	}
}

func TestEnviaPayloadPadraoESegredoPorEnv(t *testing.T) {
	var gotAuth, gotBody, gotType string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotAuth, gotBody, gotType = r.Header.Get("Authorization"), string(b), r.Header.Get("Content-Type")
	}))
	defer srv.Close()
	e := NewExecutor(hostOf(srv), env(map[string]string{"TOKEN": "s3cr3t"}))
	out := e.Run(context.Background(), target(srv, func(t *Target) { t.Headers = map[string]string{"Authorization": "env:TOKEN"} }), Spec{Payload: map[string]any{"a": 1}})
	if out.Status != "success" || *out.HTTPStatus != 200 || gotAuth != "s3cr3t" || gotBody != `{"a":1}` || gotType != "application/json" {
		t.Fatalf("got %+v auth=%q body=%q type=%q", out, gotAuth, gotBody, gotType)
	}
}

func TestVariavelDeAmbienteAusenteFalhaSemChamar(t *testing.T) {
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	defer srv.Close()
	e := NewExecutor(hostOf(srv), env(nil))
	out := e.Run(context.Background(), target(srv, func(t *Target) { t.Headers = map[string]string{"X-Token": "env:NOPE"} }), Spec{})
	if out.Status != "failed" || called || *out.Error != "Error: environment variable NOPE is not set" {
		t.Fatalf("got %+v called=%v", out, called)
	}
}

func TestModoApiRenderizaModeloComEscapeJSON(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { b, _ := io.ReadAll(r.Body); got = string(b) }))
	defer srv.Close()
	tpl := `{"text":"{{alert.name}} em {{ alert.application }}","p":"{{alert.priority}}","x":"{{nada}}"}`
	e := NewExecutor(hostOf(srv), env(nil))
	e.Run(context.Background(), target(srv, func(t *Target) { t.Mode, t.BodyTemplate = "api", &tpl }),
		Spec{Vars: map[string]any{"alert.name": `CPU "alta" <1>`, "alert.application": "checkout", "alert.priority": nil}})
	if want := `{"text":"CPU \"alta\" <1> em checkout","p":"","x":""}`; got != want {
		t.Fatalf("got %s want %s", got, want)
	}
}

func TestGetENaoSegueRedirecionamentoNemEnviaCorpo(t *testing.T) {
	var method string
	var bodyLen int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/alvo" {
			t.Error("seguiu o redirecionamento")
		}
		method = r.Method
		b, _ := io.ReadAll(r.Body)
		bodyLen = len(b)
		http.Redirect(w, r, "/alvo", http.StatusFound)
	}))
	defer srv.Close()
	e := NewExecutor(hostOf(srv), env(nil))
	out := e.Run(context.Background(), target(srv, func(t *Target) { t.Mode, t.Method = "api", "GET" }), Spec{Payload: map[string]any{"a": 1}})
	if method != "GET" || bodyLen != 0 || out.Status != "failed" || *out.Error != "HTTP 302" {
		t.Fatalf("got %+v method=%s body=%d", out, method, bodyLen)
	}
}

func TestTimeoutEFalhaHTTP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/lento" {
			time.Sleep(500 * time.Millisecond)
		}
		w.WriteHeader(500)
	}))
	defer srv.Close()
	e := NewExecutor(hostOf(srv), env(nil))
	slow := e.Run(context.Background(), target(srv, func(t *Target) { t.URL += "/lento"; t.TimeoutMs = 100 }), Spec{})
	if slow.Status != "failed" || *slow.Error != "timeout" || slow.HTTPStatus != nil {
		t.Fatalf("got %+v", slow)
	}
	bad := e.Run(context.Background(), target(srv, nil), Spec{})
	if bad.Status != "failed" || *bad.HTTPStatus != 500 || *bad.Error != "HTTP 500" {
		t.Fatalf("got %+v", bad)
	}
}

func TestLimiteDeConcorrenciaEFilaCheia(t *testing.T) {
	release := make(chan struct{})
	var mu sync.Mutex
	inflight, peak := 0, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		inflight++
		peak = max(peak, inflight)
		mu.Unlock()
		<-release
		mu.Lock()
		inflight--
		mu.Unlock()
	}))
	defer srv.Close()
	e := NewExecutor(hostOf(srv), env(nil))
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			e.Run(context.Background(), target(srv, func(t *Target) { t.TimeoutMs = 5000 }), Spec{})
		}()
	}
	time.Sleep(300 * time.Millisecond)
	mu.Lock()
	p := peak
	mu.Unlock()
	close(release)
	wg.Wait()
	if p != maxInFlight {
		t.Fatalf("pico de chamadas simultâneas: %d, esperado %d", p, maxInFlight)
	}

	full := NewExecutor(hostOf(srv), env(nil))
	full.queued.Store(maxQueued)
	for range maxInFlight {
		full.slots <- struct{}{}
	}
	out := full.Run(context.Background(), target(srv, nil), Spec{})
	if out.Status != "skipped" || !strings.Contains(*out.Error, "queue full") {
		t.Fatalf("got %+v", out)
	}
}
