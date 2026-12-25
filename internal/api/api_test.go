package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers/legacy"
	"github.com/granados-lucas/global-alerts-api/internal/api"
	"github.com/granados-lucas/global-alerts-api/internal/combination"
	"github.com/granados-lucas/global-alerts-api/internal/config"
	"github.com/granados-lucas/global-alerts-api/internal/db/dbtest"
	"github.com/granados-lucas/global-alerts-api/internal/hooks"
	"github.com/granados-lucas/global-alerts-api/internal/outbound"
	"github.com/granados-lucas/global-alerts-api/internal/remediation"
	"github.com/jackc/pgx/v5/pgxpool"
)

const secret = "segredo-do-webhook-1234567890"

type env struct {
	t       *testing.T
	handler http.Handler
	spec    *openapi3.T
	pool    *pgxpool.Pool
}

func setup(t *testing.T) *env {
	t.Helper()
	return setupWith(t, config.Config{WebhookSecret: secret, AuthUserHeader: "x-forwarded-email", Addr: ":0"})
}

func setupWith(t *testing.T, cfg config.Config) *env {
	t.Helper()
	pool := dbtest.New(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	a := api.New(pool, cfg, log)
	// Mesmo encadeamento da produção; o executor só chama destinos permitidos (nenhum aqui).
	exec := outbound.NewExecutor(cfg.AllowedHosts, func(string) string { return "" })
	a.OnIngested = hooks.Hooks{Remediation: remediation.Runner{Pool: pool, Exec: exec, Log: log}, Automations: combination.Runner{Pool: pool, Exec: exec, Log: log}, Log: log}.Handle
	a.RunAutomations = combination.Runner{Pool: pool, Exec: exec, Log: log}.Run
	spec, err := openapi3.NewLoader().LoadFromFile("../../openapi/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return &env{t: t, handler: a.Handler(), spec: spec, pool: pool}
}

type result struct {
	Status int
	Body   []byte
}

func (r result) json(t *testing.T) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(r.Body, &m); err != nil {
		t.Fatalf("corpo não é JSON: %s", r.Body)
	}
	return m
}

// do chama a API e confere a resposta contra o contrato OpenAPI (corpo e status declarados).
func (e *env) do(method, path, body string, headers ...string) result {
	e.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	res := result{Status: rec.Code, Body: rec.Body.Bytes()}

	router, err := legacy.NewRouter(e.spec)
	if err != nil {
		e.t.Fatal(err)
	}
	route, params, err := router.FindRoute(httptest.NewRequest(method, path, nil))
	if err != nil {
		e.t.Fatalf("%s %s não está no contrato: %v", method, path, err)
	}
	in := &openapi3filter.ResponseValidationInput{
		RequestValidationInput: &openapi3filter.RequestValidationInput{Request: req, PathParams: params, Route: route, Options: &openapi3filter.Options{AuthenticationFunc: openapi3filter.NoopAuthenticationFunc}},
		Status:                 rec.Code,
		Header:                 rec.Header(),
		Options:                &openapi3filter.Options{IncludeResponseStatus: true},
	}
	in.SetBodyBytes(rec.Body.Bytes())
	if err := openapi3filter.ValidateResponse(context.Background(), in); err != nil {
		e.t.Errorf("%s %s (%d): resposta fora do contrato: %v\n%s", method, path, rec.Code, err, rec.Body.String())
	}
	return res
}

func (e *env) hook(source, eventID, monitorID, transition, extra string) result {
	body := `{"source":"` + source + `","event_id":"` + eventID + `","monitor_id":"` + monitorID + `","monitor_name":"API: erro","transition":"` + transition + `","tags":"service:checkout,env:prod"` + extra + `}`
	return e.do("POST", "/api/webhooks", body, "X-Webhook-Secret", secret)
}

func TestWebhookAutenticacaoEFluxo(t *testing.T) {
	e := setup(t)
	if r := e.do("POST", "/api/webhooks", `{}`); r.Status != 401 {
		t.Fatalf("sem segredo: %d", r.Status)
	}
	if r := e.do("POST", "/api/webhooks", `{"source":"zabbix"}`, "X-Webhook-Secret", secret); r.Status != 400 || !bytes.Contains(r.Body, []byte("unknown source")) {
		t.Fatalf("fonte desconhecida: %d %s", r.Status, r.Body)
	}
	if r := e.do("POST", "/api/webhooks", `nao e json`, "X-Webhook-Secret", secret); r.Status != 400 || !bytes.Contains(r.Body, []byte("invalid JSON")) {
		t.Fatalf("json inválido: %d %s", r.Status, r.Body)
	}
	if r := e.do("POST", "/api/webhooks", `{"source":"datadog"}`, "X-Webhook-Secret", secret); r.Status != 400 || !bytes.Contains(r.Body, []byte("invalid payload")) {
		t.Fatalf("payload inválido: %d %s", r.Status, r.Body)
	}

	r := e.hook("datadog", "e1", "m1", "Triggered", "")
	got := r.json(t)
	if r.Status != 200 || got["status"] != "applied" || got["state"] != "alert" {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	if r := e.hook("datadog", "e1", "m1", "Triggered", ""); string(bytes.TrimSpace(r.Body)) != `{"status":"duplicate"}` {
		t.Fatalf("duplicata: %s", r.Body)
	}
	if got := e.hook("datadog", "e2", "m1", "Re-Triggered", "").json(t); got["status"] != "unchanged" {
		t.Fatalf("%v", got)
	}
}

func TestPrioridadeEOpcionalNaCriacaoEPeloWebhook(t *testing.T) {
	e := setup(t)
	// Sem prioridade na criação.
	r := e.do("POST", "/api/alerts", `{"provider":"datadog","externalId":"a-1","name":"Sem prioridade","application":"billing"}`)
	if r.Status != 201 || r.json(t)["priority"] != nil {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	// Com prioridade explícita nula e com valor.
	if r := e.do("POST", "/api/alerts", `{"externalId":"a-2","name":"Nula","application":"billing","priority":null}`); r.Status != 201 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	if r := e.do("POST", "/api/alerts", `{"externalId":"a-3","name":"Com","application":"billing","priority":2}`); r.Status != 201 || r.json(t)["priority"] != float64(2) {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	// Valor inválido continua recusado.
	if r := e.do("POST", "/api/alerts", `{"externalId":"a-4","name":"Ruim","application":"billing","priority":9}`); r.Status != 400 {
		t.Fatalf("priority 9: %d", r.Status)
	}
	// Pelo webhook, sem prioridade.
	if got := e.hook("datadog", "w1", "w-1", "Triggered", "").json(t); got["status"] != "applied" {
		t.Fatalf("%v", got)
	}
	// Limpar a prioridade por PATCH com null.
	id := int(e.do("GET", "/api/alerts?search=Com", "").json(t)["items"].([]any)[0].(map[string]any)["id"].(float64))
	if r := e.do("PATCH", "/api/alerts/"+itoa(id), `{"priority":null}`); r.Status != 200 || r.json(t)["priority"] != nil {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func TestAlertasCriarDuplicarAtualizarArquivarELer(t *testing.T) {
	e := setup(t)
	create := `{"provider":"datadog","externalId":"mon-1","name":"Latência","application":"checkout","priority":2,"tags":["env:prod"],"link":"https://app.datadoghq.com/monitors/1",
		"remediations":[{"name":"fix","mode":"webhook","url":"http://simulator:9100/remediate/hook"}]}`
	r := e.do("POST", "/api/alerts", create, "x-forwarded-email", "ana@empresa.com")
	if r.Status != 201 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	id := itoa(int(r.json(t)["id"].(float64)))
	if r := e.do("POST", "/api/alerts", create); r.Status != 409 {
		t.Fatalf("duplicado: %d", r.Status)
	}
	if r := e.do("POST", "/api/alerts", `{"externalId":"x","name":"","application":"a"}`); r.Status != 400 || !bytes.Contains(r.Body, []byte("issues")) {
		t.Fatalf("validação: %d %s", r.Status, r.Body)
	}
	if r := e.do("PATCH", "/api/alerts/"+id, `{}`); r.Status != 400 {
		t.Fatalf("PATCH vazio: %d", r.Status)
	}
	if r := e.do("PATCH", "/api/alerts/"+id, `{"name":"Latência p95","tags":["env:prod","team:core"]}`); r.Status != 200 || r.json(t)["name"] != "Latência p95" {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	if r := e.do("PATCH", "/api/alerts/abc", `{"name":"x"}`); r.Status != 400 || !bytes.Contains(r.Body, []byte("invalid id")) {
		t.Fatalf("id inválido: %d %s", r.Status, r.Body)
	}
	if r := e.do("GET", "/api/alerts/999999", ""); r.Status != 404 {
		t.Fatalf("inexistente: %d", r.Status)
	}

	d := e.do("GET", "/api/alerts/"+id, "").json(t)
	audit := d["audit"].([]any)
	if len(d["remediations"].([]any)) != 1 || len(audit) < 3 {
		t.Fatalf("detalhe: %v", d)
	}
	first := audit[len(audit)-1].(map[string]any)
	if first["kind"] != "alert_created" || first["actor"] != "ana@empresa.com" {
		t.Fatalf("auditoria deve registrar o ator: %v", first)
	}

	if r := e.do("DELETE", "/api/alerts/"+id, ""); r.Status != 200 || r.json(t)["archivedAt"] == nil {
		t.Fatalf("arquivar: %d %s", r.Status, r.Body)
	}
	if items := e.do("GET", "/api/alerts", "").json(t)["items"].([]any); len(items) != 0 {
		t.Fatalf("arquivado não aparece na lista: %v", items)
	}
}

func TestRemediacaoValidaECorrigeParcialmente(t *testing.T) {
	e := setup(t)
	id := itoa(int(e.do("POST", "/api/alerts", `{"externalId":"r","name":"R","application":"a"}`).json(t)["id"].(float64)))
	bad := `{"name":"x","mode":"api","url":"https://h/x","headers":{"Authorization":"Bearer abc"}}`
	if r := e.do("POST", "/api/alerts/"+id+"/remediations", bad); r.Status != 400 {
		t.Fatalf("segredo literal: %d", r.Status)
	}
	ok := `{"name":"x","mode":"api","url":"https://h/x","headers":{"Authorization":"env:TOKEN"},"triggerStates":["alert","warn"]}`
	r := e.do("POST", "/api/alerts/"+id+"/remediations", ok)
	if r.Status != 201 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	rid := itoa(int(r.json(t)["id"].(float64)))
	if r := e.do("PATCH", "/api/alerts/"+id+"/remediations/"+rid, `{"enabled":false,"timeoutMs":2000}`); r.Status != 200 || r.json(t)["enabled"] != false {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	if r := e.do("PATCH", "/api/alerts/"+id+"/remediations/99999", `{"enabled":true}`); r.Status != 404 {
		t.Fatalf("%d", r.Status)
	}
}

func TestJornadasAplicacoesESaude(t *testing.T) {
	e := setup(t)
	// checkout (P1 em alert) e billing (P5 em alert, rebaixado a warn); ledger saudável.
	e.do("POST", "/api/webhooks", `{"event_id":"g1","monitor_id":"c-1","monitor_name":"Checkout","state":"alert","application":"checkout","priority":"P1"}`, "X-Webhook-Secret", secret)
	e.do("POST", "/api/webhooks", `{"event_id":"g2","monitor_id":"b-1","monitor_name":"Billing","state":"alert","application":"billing","priority":"P5"}`, "X-Webhook-Secret", secret)
	e.do("POST", "/api/webhooks", `{"event_id":"g3","monitor_id":"l-1","monitor_name":"Ledger","state":"ok","application":"ledger"}`, "X-Webhook-Secret", secret)

	apps := e.do("GET", "/api/applications", "").json(t)["applications"].([]any)
	if len(apps) != 3 || apps[0].(map[string]any)["name"] != "checkout" || apps[0].(map[string]any)["status"] != "alert" {
		t.Fatalf("pior primeiro: %v", apps)
	}
	byName := map[string]map[string]any{}
	for _, a := range apps {
		m := a.(map[string]any)
		byName[m["name"].(string)] = m
	}
	if byName["billing"]["status"] != "warn" || byName["billing"]["downgraded"] != float64(1) || byName["ledger"]["health"] != float64(100) {
		t.Fatalf("saúde: %v", byName)
	}

	r := e.do("POST", "/api/journeys", `{"name":"Compra","description":"Do carrinho ao pedido","applications":["checkout","ledger","novo-app"]}`, "x-forwarded-email", "ana@empresa.com")
	if r.Status != 201 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	jid := itoa(int(r.json(t)["id"].(float64)))
	if r := e.do("POST", "/api/journeys", `{"name":"Compra"}`); r.Status != 409 {
		t.Fatalf("nome repetido: %d", r.Status)
	}

	m := e.do("GET", "/api/journeys", "").json(t)
	journeys := m["journeys"].([]any)
	if len(journeys) != 1 || journeys[0].(map[string]any)["status"] != "alert" || len(journeys[0].(map[string]any)["applications"].([]any)) != 3 {
		t.Fatalf("mapa: %v", m)
	}
	unassigned := m["unassigned"].([]any)
	if len(unassigned) != 1 || unassigned[0].(map[string]any)["name"] != "billing" || m["totalApplications"] != float64(4) {
		t.Fatalf("sem jornada: %v", unassigned)
	}

	detail := e.do("GET", "/api/journeys/"+jid, "").json(t)
	if alerts := detail["alerts"].([]any); len(alerts) != 2 || alerts[0].(map[string]any)["state"] != "alert" {
		t.Fatalf("alertas da jornada, mais graves primeiro: %v", detail["alerts"])
	}
	if r := e.do("PUT", "/api/journeys/"+jid+"/applications", `{"applications":["billing"]}`); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	if r := e.do("PATCH", "/api/journeys/"+jid, `{"name":"Compra e entrega"}`); r.Status != 200 || r.json(t)["name"] != "Compra e entrega" {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	if got := e.do("GET", "/api/journeys", "").json(t)["journeys"].([]any)[0].(map[string]any)["status"]; got != "warn" {
		t.Fatalf("depois de trocar as aplicações a jornada fica só com billing (warn): %v", got)
	}
	if r := e.do("DELETE", "/api/journeys/"+jid, ""); r.Status != 200 {
		t.Fatalf("%d", r.Status)
	}
	if r := e.do("GET", "/api/journeys/"+jid, ""); r.Status != 404 {
		t.Fatalf("%d", r.Status)
	}

	detailApp := e.do("GET", "/api/applications/checkout", "").json(t)
	if detailApp["application"].(map[string]any)["name"] != "checkout" || len(detailApp["alerts"].([]any)) != 1 {
		t.Fatalf("%v", detailApp)
	}
	if r := e.do("GET", "/api/applications/nao-existe", ""); r.Status != 404 {
		t.Fatalf("%d", r.Status)
	}
}

func TestLeiturasNovasEHealth(t *testing.T) {
	e := setup(t)
	e.hook("datadog", "e1", "m1", "Triggered", "")
	e.hook("datadog", "e2", "m1", "Recovered", "")
	changes := e.do("GET", "/api/recent-changes?limit=5", "").json(t)["items"].([]any)
	if len(changes) != 2 || changes[0].(map[string]any)["toState"] != "ok" {
		t.Fatalf("%v", changes)
	}
	sm := e.do("GET", "/api/state-machine", "").json(t)
	if len(sm["edges"].([]any)) != 12 {
		t.Fatalf("arestas: %d", len(sm["edges"].([]any)))
	}
	if r := e.do("GET", "/api/health/live", ""); r.Status != 200 {
		t.Fatal(r.Status)
	}
	if r := e.do("GET", "/api/health", ""); r.Status != 200 {
		t.Fatal(r.Status)
	}
	if r := e.do("GET", "/api/alerts?limit=500", ""); r.Status != 400 {
		t.Fatalf("limit fora da faixa: %d", r.Status)
	}
	if r := e.do("GET", "/api/alerts?state=critico", ""); r.Status != 400 {
		t.Fatalf("estado inválido: %d", r.Status)
	}
}

func TestPaginacaoPorCursor(t *testing.T) {
	e := setup(t)
	for i := 0; i < 5; i++ {
		e.do("POST", "/api/alerts", `{"externalId":"p`+itoa(i)+`","name":"Alerta `+itoa(i)+`","application":"a"}`)
	}
	page := e.do("GET", "/api/alerts?limit=2", "").json(t)
	items := page["items"].([]any)
	if len(items) != 2 || page["nextCursor"] == nil {
		t.Fatalf("%v", page)
	}
	next := e.do("GET", "/api/alerts?limit=2&before="+itoa(int(page["nextCursor"].(float64))), "").json(t)
	if len(next["items"].([]any)) != 2 || next["items"].([]any)[0].(map[string]any)["id"].(float64) >= items[1].(map[string]any)["id"].(float64) {
		t.Fatalf("%v", next)
	}
	last := e.do("GET", "/api/alerts?limit=2&before="+itoa(int(next["nextCursor"].(float64))), "").json(t)
	if len(last["items"].([]any)) != 1 || last["nextCursor"] != nil {
		t.Fatalf("%v", last)
	}
}
