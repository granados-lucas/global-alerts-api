// Package httpx reúne o que as rotas têm em comum: identidade do ator, leitura limitada do corpo e respostas JSON.
package httpx

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/granados-lucas/global-alerts-api/internal/apperr"
	"github.com/granados-lucas/global-alerts-api/internal/metrics"
	"github.com/granados-lucas/global-alerts-api/internal/providers"
)

const MaxBody = 64 * 1024

var ErrTooLarge = errors.New("payload too large")

// Actor lê a identidade do cabeçalho que o SSO na frente da aplicação preenche. A aplicação NÃO pode ficar
// acessível sem passar pelo SSO: qualquer cliente que a alcance direto escolhe o próprio nome.
func Actor(r *http.Request, header string) string {
	v := strings.TrimSpace(r.Header.Get(header))
	if len(v) > 100 {
		v = v[:100]
	}
	if v == "" {
		return "anonymous"
	}
	return v
}

// ReadBody lê o corpo com limite de tamanho.
func ReadBody(r *http.Request) ([]byte, error) {
	if r.ContentLength > MaxBody {
		return nil, ErrTooLarge
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, MaxBody+1))
	if err != nil {
		return nil, err
	}
	if len(body) > MaxBody {
		return nil, ErrTooLarge
	}
	return body, nil
}

func JSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func Error(w http.ResponseWriter, status int, message string) {
	JSON(w, status, map[string]string{"error": message})
}

// Respond converte um erro em resposta; o que não é conhecido vira 500 sem detalhes internos.
func Respond(w http.ResponseWriter, err error) (status int) {
	send := func(code int, message string) { status = code; Error(w, code, message) }
	switch {
	case errors.Is(err, ErrTooLarge):
		send(http.StatusRequestEntityTooLarge, "payload too large")
	case errors.Is(err, errInvalidJSON):
		send(http.StatusBadRequest, "invalid JSON")
	}
	if w.Header().Get("Content-Type") != "" {
		return status
	}
	var pe *providers.APIError
	if errors.As(err, &pe) {
		code := http.StatusBadGateway
		if pe.Status == http.StatusNotFound {
			code = http.StatusNotFound
		}
		send(code, pe.Message)
		return status
	}
	if e, ok := apperr.As(err); ok {
		switch e.Kind {
		case apperr.Validation:
			if len(e.Issues) > 0 {
				status = http.StatusBadRequest
				JSON(w, status, map[string]any{"error": e.Message, "issues": e.Issues})
			} else {
				send(http.StatusBadRequest, e.Message)
			}
		case apperr.NotFound:
			send(http.StatusNotFound, e.Message)
		case apperr.Conflict:
			send(http.StatusConflict, e.Message)
		case apperr.NotConfigured:
			send(http.StatusServiceUnavailable, e.Message)
		case apperr.Unsupported:
			send(http.StatusNotImplemented, e.Message)
		case apperr.BadGateway:
			send(http.StatusBadGateway, e.Message)
		}
		return status
	}
	slog.Error("erro não tratado", "err", err.Error())
	metrics.Inc("unhandled_errors_total", nil)
	send(http.StatusInternalServerError, "internal error")
	return status
}

var errInvalidJSON = errors.New("invalid JSON")

// Decode lê o corpo (limitado) e o decodifica em v. JSON inválido vira 400 "invalid JSON"; tipo errado em um campo vira falha de validação.
func Decode(r *http.Request, v any) error {
	body, err := ReadBody(r)
	if err != nil {
		return err
	}
	return DecodeBytes(body, v)
}

func DecodeBytes(body []byte, v any) error {
	if err := json.Unmarshal(body, v); err != nil {
		var typeErr *json.UnmarshalTypeError
		if errors.As(err, &typeErr) {
			return apperr.Invalid(apperr.Issue{Path: typeErr.Field, Message: "expected " + typeErr.Type.String()})
		}
		return errInvalidJSON
	}
	return nil
}

// DecodeMap lê um objeto JSON como mapa, para PATCH (ausente é diferente de null).
func DecodeMap(r *http.Request) (map[string]json.RawMessage, error) {
	body, err := ReadBody(r)
	if err != nil {
		return nil, err
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(body, &m); err != nil || m == nil {
		return nil, errInvalidJSON
	}
	return m, nil
}
