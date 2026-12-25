package api_test

import (
	"fmt"
	"testing"
	"time"
)

func waitRun(t *testing.T, e *env, id int) map[string]any {
	t.Helper()
	for range 100 {
		run := e.do("GET", fmt.Sprintf("/api/reconciliation/%d", id), "").json(t)
		if run["status"] != "running" {
			return run
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("a reconciliação não terminou")
	return nil
}

func alertState(t *testing.T, e *env, id int) string {
	t.Helper()
	return e.do("GET", fmt.Sprintf("/api/alerts/%d", id), "").json(t)["alert"].(map[string]any)["state"].(string)
}

func TestReconciliacaoSemCredenciaisEOpcoesInvalidas(t *testing.T) {
	e := setup(t)
	if r := e.do("POST", "/api/reconciliation", `{}`); r.Status != 503 {
		t.Fatalf("sem credenciais: %d %s", r.Status, r.Body)
	}
	for _, body := range []string{`{"provider":"zabbix"}`, `{"pageSize":5}`, `{"maxPages":501}`, `{"trigger":"x"}`, `{"tags":["a","b","c","d","e","f","g","h","i","j","k"]}`} {
		if r := e.do("POST", "/api/reconciliation", body); r.Status != 400 {
			t.Errorf("%s: %d", body, r.Status)
		}
	}
	if r := e.do("GET", "/api/reconciliation/999", ""); r.Status != 404 {
		t.Fatalf("inexistente: %d", r.Status)
	}
}

func TestReconciliacaoCorrigeCriaMantemEReportaAusentes(t *testing.T) {
	f := newFakeDatadog(t)
	e := setupWith(t, f.config())
	drifted := alertID(t, e, "e1", "100", "Triggered") // aplicação diz alert; a fonte diz OK
	inSync := alertID(t, e, "e2", "200", "Triggered")  // já em alert
	kept := alertID(t, e, "e3", "300", "Triggered")    // fonte diz Skipped: mantém
	gone := alertID(t, e, "e4", "400", "Recovered")    // a fonte não lista mais
	f.list = `[
	  {"id":100,"name":"A","overall_state":"OK","tags":["service:checkout"]},
	  {"id":200,"name":"B","overall_state":"Alert","tags":["service:checkout"]},
	  {"id":300,"name":"C","overall_state":"Skipped","tags":["service:checkout"]},
	  {"id":500,"name":"Novo","overall_state":"Warn","tags":["service:pagamentos"],"priority":2}
	]`

	// Prévia: relata sem alterar nada.
	r := e.do("POST", "/api/reconciliation", `{"dryRun":true}`)
	if r.Status != 202 || r.json(t)["status"] != "running" || r.json(t)["dryRun"] != true {
		t.Fatalf("iniciar: %d %s", r.Status, r.Body)
	}
	run := waitRun(t, e, int(r.json(t)["id"].(float64)))
	sum := run["summary"].(map[string]any)
	if run["status"] != "succeeded" || sum["corrected"] != 1.0 || sum["created"] != 1.0 || sum["inSync"] != 1.0 || sum["kept"] != 1.0 || sum["missing"] != 1.0 {
		t.Fatalf("prévia: %v", run)
	}
	if alertState(t, e, drifted) != "alert" {
		t.Fatal("prévia não pode alterar alertas")
	}

	r = e.do("POST", "/api/reconciliation", `{}`)
	id := int(r.json(t)["id"].(float64))
	run = waitRun(t, e, id)
	sum = run["summary"].(map[string]any)
	if run["status"] != "succeeded" || sum["corrected"] != 1.0 || sum["created"] != 1.0 || sum["inSync"] != 1.0 || sum["kept"] != 1.0 || sum["missing"] != 1.0 || sum["seen"] != 4.0 || sum["pages"] != 1.0 {
		t.Fatalf("execução: %v", run)
	}
	if alertState(t, e, drifted) != "ok" || alertState(t, e, inSync) != "alert" || alertState(t, e, kept) != "alert" || alertState(t, e, gone) != "ok" {
		t.Fatal("estados após reconciliar")
	}
	apps := e.do("GET", "/api/applications", "").json(t)["applications"].([]any)
	found := false
	for _, a := range apps {
		if a.(map[string]any)["name"] == "pagamentos" {
			found = true
		}
	}
	if !found {
		t.Fatalf("monitor desconhecido deve criar a aplicação e o alerta: %v", apps)
	}
	details := sum["details"].([]any)
	actions := map[string]string{}
	for _, d := range details {
		m := d.(map[string]any)
		actions[m["externalId"].(string)] = m["action"].(string)
	}
	if actions["100"] != "corrected" || actions["500"] != "created" || actions["300"] != "kept" || actions["400"] != "missing" {
		t.Fatalf("detalhes: %v", actions)
	}
	var providerState string
	_ = e.pool.QueryRow(t.Context(), `SELECT provider_state FROM alerts WHERE id = $1`, drifted).Scan(&providerState)
	if providerState != "OK" {
		t.Fatalf("estado bruto da fonte: %q", providerState)
	}
	var audits int
	_ = e.pool.QueryRow(t.Context(), `SELECT count(*) FROM audit_log WHERE kind = 'reconciliation_run'`).Scan(&audits)
	if audits != 2 {
		t.Fatalf("auditoria: %d", audits)
	}
	if n := len(e.do("GET", "/api/reconciliation", "").json(t)["runs"].([]any)); n != 2 {
		t.Fatalf("lista: %d", n)
	}

	// Sem createMissing, o monitor desconhecido é só contado.
	f.list = `[{"id":900,"name":"X","overall_state":"Alert","tags":["service:x"]}]`
	r = e.do("POST", "/api/reconciliation", `{"createMissing":false}`)
	run = waitRun(t, e, int(r.json(t)["id"].(float64)))
	if run["summary"].(map[string]any)["skipped"] != 1.0 {
		t.Fatalf("createMissing=false: %v", run)
	}
}

func TestReconciliacaoUmaPorFonteEFalhaDaFonteFicaNoRegistro(t *testing.T) {
	f := newFakeDatadog(t)
	e := setupWith(t, f.config())
	if _, err := e.pool.Exec(t.Context(), `INSERT INTO reconciliation_runs (provider, trigger, actor) VALUES ('datadog', 'manual', 'x')`); err != nil {
		t.Fatal(err)
	}
	if r := e.do("POST", "/api/reconciliation", `{}`); r.Status != 409 {
		t.Fatalf("já existe uma em andamento: %d %s", r.Status, r.Body)
	}
	// Uma execução abandonada há mais de 30 min não bloqueia.
	if _, err := e.pool.Exec(t.Context(), `UPDATE reconciliation_runs SET started_at = now() - interval '31 minutes'`); err != nil {
		t.Fatal(err)
	}
	// Resposta inesperada da fonte: a execução termina como failed, com o motivo no registro (nunca como 500 ou execução presa).
	f.list = `not json`
	r := e.do("POST", "/api/reconciliation", `{}`)
	if r.Status != 202 {
		t.Fatalf("depois de abandonada: %d %s", r.Status, r.Body)
	}
	run := waitRun(t, e, int(r.json(t)["id"].(float64)))
	if run["status"] != "failed" || run["error"] != "Datadog returned an unexpected monitor list" || run["finishedAt"] == nil {
		t.Fatalf("falha da fonte: %v", run)
	}
	var abandoned string
	_ = e.pool.QueryRow(t.Context(), `SELECT error FROM reconciliation_runs ORDER BY id LIMIT 1`).Scan(&abandoned)
	if abandoned != "abandoned: the process stopped before finishing" {
		t.Fatalf("a execução antiga deve ser marcada como abandonada: %q", abandoned)
	}
}
