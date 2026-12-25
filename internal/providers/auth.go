package providers

import (
	"crypto/subtle"
	"encoding/base64"
	"net/http"
	"regexp"
	"strings"
)

const WebhookSecretHeader = "X-Webhook-Secret"

var basicRe = regexp.MustCompile(`(?i)^Basic\s+(\S+)$`)

func safeEqual(a, b string) bool {
	return len(a) == len(b) && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// Authenticate valida o webhook único. Um segredo só, aceito de duas formas:
//   - cabeçalho X-Webhook-Secret (Datadog, AppDynamics, scripts);
//   - HTTP Basic com o segredo como senha, usuário ignorado (o SNS só sabe autenticar assim).
//
// Sem segredo configurado, nega tudo.
func Authenticate(secret string, h http.Header) bool {
	if secret == "" {
		return false
	}
	if got := h.Get(WebhookSecretHeader); got != "" && safeEqual(got, secret) {
		return true
	}
	m := basicRe.FindStringSubmatch(h.Get("Authorization"))
	if m == nil {
		return false
	}
	decoded, err := base64.StdEncoding.DecodeString(m[1])
	if err != nil {
		return false
	}
	_, password, found := strings.Cut(string(decoded), ":")
	return found && safeEqual(password, secret)
}
