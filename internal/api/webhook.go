package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"

	"github.com/granados-lucas/global-alerts-api/internal/httpx"
	"github.com/granados-lucas/global-alerts-api/internal/ingest"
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
	log := a.Log.With("requestId", requestID)

	if !providers.Authenticate(a.Cfg.WebhookSecret, r.Header) {
		log.Warn("Webhook rejected: invalid credentials")
		httpx.Error(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	body, err := httpx.ReadBody(r)
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	if !json.Valid(body) {
		httpx.Error(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	id := providers.SourceOf(body)
	provider := registry.Get(id, registry.Config{CloudWatchTopicARNs: a.Cfg.CloudWatchTopicARNs})
	if provider == nil {
		log.Warn("Webhook rejected: unknown source")
		httpx.Error(w, http.StatusBadRequest, "unknown source")
		return
	}
	if h, ok := provider.(providers.Handshaker); ok {
		handled, err := h.Handshake(r.Context(), body)
		if err != nil {
			a.webhookError(w, log, id, err)
			return
		}
		if handled != nil {
			log.Info("Webhook handshake handled", "source", id, "message", handled.Message)
			httpx.JSON(w, 200, map[string]string{"status": "handshake", "message": handled.Message})
			return
		}
	}
	event, err := provider.Parse(body)
	if err != nil {
		a.webhookError(w, log, id, err)
		return
	}
	result, err := ingest.Ingest(r.Context(), a.Pool, event, "")
	if err != nil {
		a.webhookError(w, log, id, err)
		return
	}
	if result.Status == ingest.Duplicate {
		httpx.JSON(w, 200, map[string]string{"status": "duplicate"})
		return
	}
	a.afterIngest(result)
	log.Info("Webhook processed", "source", id, "alertId", result.AlertID, "outcome", result.Outcome, "to", result.To)
	httpx.JSON(w, 200, map[string]any{"status": result.Outcome, "alertId": result.AlertID, "state": result.To})
}

func (a *API) webhookError(w http.ResponseWriter, log interface{ Warn(string, ...any) }, source string, err error) {
	if errors.Is(err, providers.ErrPayload) {
		log.Warn("Webhook rejected: invalid payload", "source", source, "reason", err.Error())
		httpx.Error(w, http.StatusBadRequest, "invalid payload")
		return
	}
	httpx.Respond(w, err)
}

// afterIngest é o ponto onde remediações e automações de combinação entram depois da resposta.
func (a *API) afterIngest(result ingest.Result) {
	if a.OnIngested != nil {
		a.AfterResponse(func(ctx context.Context) { a.OnIngested(ctx, result) })
	}
}
