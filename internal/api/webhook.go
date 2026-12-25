package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"time"

	"github.com/granados-lucas/global-alerts-api/internal/httpx"
	"github.com/granados-lucas/global-alerts-api/internal/ingest"
	"github.com/granados-lucas/global-alerts-api/internal/metrics"
	"github.com/granados-lucas/global-alerts-api/internal/providers"
	"github.com/granados-lucas/global-alerts-api/internal/providers/registry"
)

var requestIDRe = regexp.MustCompile(`^[\w.-]{1,64}$`)

func newRequestID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// webhook é o WEBHOOK ÚNICO: uma URL e um segredo para qualquer ferramenta. A fonte vem no corpo ("source": "datadog"), então
// trocar de ferramenta é mudar o modelo de payload dela, não a URL nem o segredo (o SNS, que não personaliza o corpo, é
// reconhecido pelo envelope). A fonte reentrega em 5xx: 4xx só para erros que reenviar não resolve, 2xx para duplicatas.
func (a *API) webhook(w http.ResponseWriter, r *http.Request) {
	requestID := r.Header.Get("X-Request-Id")
	if !requestIDRe.MatchString(requestID) {
		requestID = newRequestID()
	}
	w.Header().Set("X-Request-Id", requestID)
	started := time.Now()
	source := "unknown" // rótulo das métricas: só valores conhecidos, sem cardinalidade livre
	outcome := a.handleWebhook(w, r, a.Log.With("requestId", requestID), &source)
	metrics.Inc("webhook_requests_total", metrics.Labels{"provider": source, "outcome": outcome})
	metrics.Observe("webhook_duration_seconds", metrics.Labels{"provider": source}, time.Since(started).Seconds())
}

// handleWebhook responde e devolve o desfecho para as métricas.
func (a *API) handleWebhook(w http.ResponseWriter, r *http.Request, log *slog.Logger, source *string) string {
	if !providers.Authenticate(a.Cfg.WebhookSecret, r.Header) {
		log.Warn("Webhook rejected: invalid credentials")
		httpx.Error(w, http.StatusUnauthorized, "unauthorized")
		return "unauthorized"
	}
	body, err := httpx.ReadBody(r)
	if err != nil {
		httpx.Respond(w, err)
		return "rejected"
	}
	if !json.Valid(body) {
		httpx.Error(w, http.StatusBadRequest, "invalid JSON")
		return "rejected"
	}
	id := providers.SourceOf(body)
	provider := registry.Get(id, RegistryConfig(a.Cfg))
	if provider == nil {
		log.Warn("Webhook rejected: unknown source")
		httpx.Error(w, http.StatusBadRequest, "unknown source")
		return "unknown_source"
	}
	*source = id
	if h, ok := provider.(providers.Handshaker); ok {
		handled, err := h.Handshake(r.Context(), body)
		if err != nil {
			return a.webhookError(w, log, id, err)
		}
		if handled != nil {
			log.Info("Webhook handshake handled", "source", id, "message", handled.Message)
			httpx.JSON(w, 200, map[string]string{"status": "handshake", "message": handled.Message})
			return "handshake"
		}
	}
	event, err := provider.Parse(body)
	if err != nil {
		return a.webhookError(w, log, id, err)
	}
	result, err := ingest.Ingest(r.Context(), a.Pool, event, "")
	if err != nil {
		return a.webhookError(w, log, id, err)
	}
	if result.Status == ingest.Duplicate {
		httpx.JSON(w, 200, map[string]string{"status": "duplicate"})
		return "duplicate"
	}
	a.afterIngest(r.Context(), result)
	log.Info("Webhook processed", "source", id, "alertId", result.AlertID, "outcome", result.Outcome, "to", result.To)
	httpx.JSON(w, 200, map[string]any{"status": result.Outcome, "alertId": result.AlertID, "state": result.To})
	return string(result.Outcome)
}

func (a *API) webhookError(w http.ResponseWriter, log *slog.Logger, source string, err error) string {
	if errors.Is(err, providers.ErrPayload) {
		log.Warn("Webhook rejected: invalid payload", "source", source, "reason", err.Error())
		httpx.Error(w, http.StatusBadRequest, "invalid payload")
		return "invalid"
	}
	if httpx.Respond(w, err) >= 500 {
		return "error"
	}
	return "rejected"
}

// afterIngest roda o que depende da transição: a avaliação das combinações acontece antes da resposta (o estado delas já
// vale quando o chamador recebe 200); remediações e automações, depois dela.
func (a *API) afterIngest(ctx context.Context, result ingest.Result) {
	if a.OnIngested == nil {
		return
	}
	if after := a.OnIngested(ctx, result, true); after != nil {
		a.AfterResponse(after)
	}
}
