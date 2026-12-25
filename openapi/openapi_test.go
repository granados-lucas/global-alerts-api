package openapi_test

import (
	"context"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
)

func load(t *testing.T) *openapi3.T {
	t.Helper()
	doc, err := openapi3.NewLoader().LoadFromFile("openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := doc.Validate(context.Background()); err != nil {
		t.Fatal(err)
	}
	return doc
}

// Rotas do projeto original (reconstrucao/05-api.md) e as de leitura novas: o contrato não pode perder nenhuma.
var wantOperations = []string{
	"POST /api/webhooks",
	"GET /api/alerts", "POST /api/alerts",
	"GET /api/alerts/{id}", "PATCH /api/alerts/{id}", "DELETE /api/alerts/{id}",
	"POST /api/alerts/{id}/remediations", "PATCH /api/alerts/{id}/remediations/{remediationId}",
	"POST /api/alerts/{id}/mute", "POST /api/alerts/{id}/unmute",
	"GET /api/mute-operations", "POST /api/mute-operations/recover",
	"GET /api/applications", "GET /api/applications/{name}", "GET /api/recent-changes", "GET /api/state-machine",
	"GET /api/journeys", "POST /api/journeys",
	"GET /api/journeys/{id}", "PATCH /api/journeys/{id}", "DELETE /api/journeys/{id}", "PUT /api/journeys/{id}/applications",
	"GET /api/combinations", "POST /api/combinations", "POST /api/combinations/evaluate",
	"GET /api/combinations/{id}", "PATCH /api/combinations/{id}", "DELETE /api/combinations/{id}",
	"POST /api/combinations/{id}/automations", "PATCH /api/combinations/{id}/automations/{automationId}",
	"GET /api/reconciliation", "POST /api/reconciliation", "GET /api/reconciliation/{id}",
	"GET /api/status", "GET /api/health/live", "GET /api/health", "GET /api/metrics",
}

func TestContratoValidoETemTodasAsOperacoes(t *testing.T) {
	doc := load(t)
	got := map[string]bool{}
	for path, item := range doc.Paths.Map() {
		for method := range item.Operations() {
			got[method+" "+path] = true
		}
	}
	for _, op := range wantOperations {
		if !got[op] {
			t.Errorf("falta a operação %s", op)
		}
		delete(got, op)
	}
	for op := range got {
		t.Errorf("operação não prevista: %s", op)
	}
}

func TestPrioridadeEOpcionalNaCriacaoENaAtualizacao(t *testing.T) {
	doc := load(t)
	create := doc.Components.Schemas["CreateAlert"].Value
	for _, name := range create.Required {
		if name == "priority" {
			t.Fatal("priority não pode ser obrigatória na criação")
		}
	}
	if create.Properties["priority"] == nil {
		t.Fatal("priority deveria existir")
	}
	prio := doc.Components.Schemas["Priority"].Value
	if !prio.Nullable || prio.Min == nil || *prio.Min != 1 || prio.Max == nil || *prio.Max != 5 {
		t.Fatalf("Priority deveria ser inteiro 1 a 5 e nulável: %+v", prio)
	}
}
