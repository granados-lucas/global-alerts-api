package api_test

import (
	"fmt"
	"testing"
)

func alertID(t *testing.T, e *env, event, monitor, transition string) int {
	t.Helper()
	r := e.hook("datadog", event, monitor, transition, "")
	if r.Status != 200 {
		t.Fatalf("webhook: %d %s", r.Status, r.Body)
	}
	return int(r.json(t)["alertId"].(float64))
}

func TestCombinacoesCicloCompleto(t *testing.T) {
	e := setup(t)
	a1 := alertID(t, e, "e1", "m1", "Triggered")
	a2 := alertID(t, e, "e2", "m2", "Recovered")

	body := fmt.Sprintf(`{"name":"Checkout fora","rule":"and","durationSeconds":0,"alertIds":[%d,%d]}`, a2, a1)
	r := e.do("POST", "/api/combinations", body)
	if r.Status != 201 || r.json(t)["state"] != "ok" {
		t.Fatalf("criar: %d %s", r.Status, r.Body)
	}
	id := int(r.json(t)["id"].(float64))
	if r := e.do("POST", "/api/combinations", body); r.Status != 409 {
		t.Fatalf("nome repetido: %d", r.Status)
	}
	for name, bad := range map[string]string{
		"at_least sem minCount": fmt.Sprintf(`{"name":"x","rule":"at_least","alertIds":[%d]}`, a1),
		"minCount maior que N":  fmt.Sprintf(`{"name":"x","rule":"at_least","minCount":3,"alertIds":[%d]}`, a1),
		"minCount com and":      fmt.Sprintf(`{"name":"x","rule":"and","minCount":1,"alertIds":[%d]}`, a1),
		"alerta repetido":       fmt.Sprintf(`{"name":"x","rule":"or","alertIds":[%d,%d]}`, a1, a1),
		"alerta inexistente":    `{"name":"x","rule":"or","alertIds":[99999]}`,
		"sem alertas":           `{"name":"x","rule":"or","alertIds":[]}`,
		"duração demais":        fmt.Sprintf(`{"name":"x","rule":"or","durationSeconds":86401,"alertIds":[%d]}`, a1),
	} {
		if r := e.do("POST", "/api/combinations", bad); r.Status != 400 {
			t.Errorf("%s: %d %s", name, r.Status, r.Body)
		}
	}

	// m2 passa a alertar: o webhook já avalia a combinação; o avaliador periódico depois não encontra o que mudar.
	alertID(t, e, "e3", "m2", "Triggered")
	if got := e.do("GET", fmt.Sprintf("/api/combinations/%d", id), "").json(t)["state"]; got != "alert" {
		t.Fatalf("depois do webhook: %v", got)
	}
	if got := e.do("POST", "/api/combinations/evaluate", "").json(t); got["evaluated"] != 1.0 || got["changed"] != 0.0 || got["failed"] != 0.0 {
		t.Fatalf("avaliar: %v", got)
	}
	list := e.do("GET", "/api/combinations", "").json(t)["items"].([]any)
	if len(list) != 1 || list[0].(map[string]any)["state"] != "alert" || list[0].(map[string]any)["alertingCount"] != 2.0 {
		t.Fatalf("lista: %v", list)
	}
	detail := e.do("GET", fmt.Sprintf("/api/combinations/%d", id), "").json(t)
	if audit := detail["audit"].([]any); audit[0].(map[string]any)["kind"] != "combination_state_changed" {
		t.Fatalf("auditoria: %v", audit)
	}

	// Troca a regra para at_least 1 e reduz os alertas; a mudança fica na auditoria.
	r = e.do("PATCH", fmt.Sprintf("/api/combinations/%d", id), fmt.Sprintf(`{"rule":"at_least","minCount":1,"alertIds":[%d]}`, a1))
	if r.Status != 200 || r.json(t)["rule"] != "at_least" {
		t.Fatalf("patch: %d %s", r.Status, r.Body)
	}
	if r := e.do("PATCH", fmt.Sprintf("/api/combinations/%d", id), `{"minCount":5}`); r.Status != 400 {
		t.Fatalf("minCount > N: %d", r.Status)
	}
	if r := e.do("PATCH", fmt.Sprintf("/api/combinations/%d", id), `{}`); r.Status != 400 {
		t.Fatalf("vazio: %d", r.Status)
	}
	if r := e.do("PATCH", "/api/combinations/999", `{"name":"y"}`); r.Status != 404 {
		t.Fatalf("inexistente: %d", r.Status)
	}

	// Arquivar zera o estado (sem disparar nada ao restaurar) e some da lista padrão.
	r = e.do("DELETE", fmt.Sprintf("/api/combinations/%d", id), "")
	if r.Status != 200 || r.json(t)["archivedAt"] == nil || r.json(t)["state"] != "ok" {
		t.Fatalf("arquivar: %d %s", r.Status, r.Body)
	}
	if n := len(e.do("GET", "/api/combinations", "").json(t)["items"].([]any)); n != 0 {
		t.Fatalf("lista sem arquivadas: %d", n)
	}
	if n := len(e.do("GET", "/api/combinations?includeArchived=true", "").json(t)["items"].([]any)); n != 1 {
		t.Fatalf("lista com arquivadas: %d", n)
	}
}

func TestAutomacoesDeCombinacao(t *testing.T) {
	e := setup(t)
	a1 := alertID(t, e, "e1", "m1", "Triggered")
	r := e.do("POST", "/api/combinations", fmt.Sprintf(`{"name":"C","rule":"or","alertIds":[%d],"automations":[{"name":"avisar","mode":"webhook","url":"http://hook.example/x","triggerStates":["alert","ok"]}]}`, a1))
	if r.Status != 201 {
		t.Fatalf("criar com automação: %d %s", r.Status, r.Body)
	}
	id := int(r.json(t)["id"].(float64))
	base := fmt.Sprintf("/api/combinations/%d/automations", id)

	if r := e.do("POST", base, `{"name":"x","mode":"webhook","url":"http://hook.example/x","triggerStates":["pending"]}`); r.Status != 400 {
		t.Fatalf("gatilho pending: %d", r.Status)
	}
	if r := e.do("POST", "/api/combinations/999/automations", `{"name":"x","mode":"webhook","url":"http://hook.example/x"}`); r.Status != 404 {
		t.Fatalf("combinação inexistente: %d", r.Status)
	}
	r = e.do("POST", base, `{"name":"api","mode":"api","url":"http://hook.example/y","method":"PUT","bodyTemplate":"{\"c\":\"{{combination.name}}\"}","headers":{"Authorization":"env:HOOK_TOKEN"}}`)
	if r.Status != 201 || r.json(t)["method"] != "PUT" {
		t.Fatalf("criar automação: %d %s", r.Status, r.Body)
	}
	aid := int(r.json(t)["id"].(float64))
	one := fmt.Sprintf("%s/%d", base, aid)

	if r := e.do("PATCH", one, `{"headers":{"Authorization":"texto-puro"}}`); r.Status != 400 {
		t.Fatalf("segredo em texto puro: %d", r.Status)
	}
	if r := e.do("PATCH", one, `{"mode":"webhook"}`); r.Status != 400 {
		t.Fatalf("webhook com PUT e modelo: %d", r.Status)
	}
	if r := e.do("PATCH", one, `{}`); r.Status != 400 {
		t.Fatalf("vazio: %d", r.Status)
	}
	if r := e.do("PATCH", base+"/999", `{"enabled":false}`); r.Status != 404 {
		t.Fatalf("automação inexistente: %d", r.Status)
	}
	r = e.do("PATCH", one, `{"enabled":false,"bodyTemplate":null,"triggerStates":["ok"]}`)
	got := r.json(t)
	if r.Status != 200 || got["enabled"] != false || got["bodyTemplate"] != nil || len(got["triggerStates"].([]any)) != 1 {
		t.Fatalf("patch: %d %s", r.Status, r.Body)
	}
}

// O estado da combinação já vale quando o webhook responde 200 (só as chamadas de saída ficam para depois).
func TestWebhookAvaliaCombinacoesAntesDeResponder(t *testing.T) {
	e := setup(t)
	a1 := alertID(t, e, "e1", "m1", "Recovered")
	a2 := alertID(t, e, "e2", "m2", "Recovered")
	r := e.do("POST", "/api/combinations", fmt.Sprintf(`{"name":"C","rule":"and","durationSeconds":0,"alertIds":[%d,%d]}`, a1, a2))
	id := int(r.json(t)["id"].(float64))
	state := func() any { return e.do("GET", fmt.Sprintf("/api/combinations/%d", id), "").json(t)["state"] }

	alertID(t, e, "e3", "m1", "Triggered")
	if state() != "ok" {
		t.Fatalf("só um dos dois alertando: %v", state())
	}
	alertID(t, e, "e4", "m2", "Triggered")
	if state() != "alert" {
		t.Fatalf("os dois alertando: %v", state())
	}
	alertID(t, e, "e5", "m2", "Recovered")
	if state() != "ok" {
		t.Fatalf("um recuperou: %v", state())
	}
}
