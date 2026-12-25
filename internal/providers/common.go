package providers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Utilitários dos adaptadores: nada aqui conhece o formato de uma ferramenta específica.

// Body é um objeto JSON lido campo a campo. Variáveis de modelo das ferramentas chegam como texto,
// mas números são aceitos por tolerância (Text); String exige texto de verdade.
type Body map[string]json.RawMessage

func ParseBody(raw []byte) (Body, error) {
	var b Body
	if err := json.Unmarshal(raw, &b); err != nil || b == nil {
		return nil, fmt.Errorf("%w: corpo não é um objeto JSON", ErrPayload)
	}
	return b, nil
}

// Text lê texto ou número como texto; ausente ou null vira "" e ok=false.
func (b Body) Text(name string) (value string, ok bool, err error) {
	raw, present := b[name]
	if !present || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return "", false, nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s, true, nil
	}
	var n json.Number
	if json.Unmarshal(raw, &n) == nil {
		return n.String(), true, nil
	}
	return "", false, fmt.Errorf("%w: campo %s", ErrPayload, name)
}

// RequiredText é Text com valor não vazio.
func (b Body) RequiredText(name string) (string, error) {
	v, _, err := b.Text(name)
	if err != nil {
		return "", err
	}
	if v == "" {
		return "", fmt.Errorf("%w: campo %s é obrigatório", ErrPayload, name)
	}
	return v, nil
}

// String lê só texto; ausente vira "".
func (b Body) String(name string) (string, error) {
	raw, present := b[name]
	if !present {
		return "", nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", fmt.Errorf("%w: campo %s deve ser texto", ErrPayload, name)
	}
	return s, nil
}

// Strings lê uma lista de textos; ausente vira lista vazia.
func (b Body) Strings(name string) ([]string, error) {
	raw, present := b[name]
	if !present {
		return []string{}, nil
	}
	var l []string
	if err := json.Unmarshal(raw, &l); err != nil || l == nil {
		return nil, fmt.Errorf("%w: campo %s deve ser lista de textos", ErrPayload, name)
	}
	return l, nil
}

// ApplicationFromTags: a aplicação de um monitor vem da tag service: (fallback app:, application:); sem elas, "unassigned".
func ApplicationFromTags(tags []string) string {
	for _, key := range []string{"service", "app", "application"} {
		for _, tag := range tags {
			if strings.HasPrefix(strings.ToLower(tag), key+":") {
				if v := strings.TrimSpace(tag[len(key)+1:]); v != "" {
					return v
				}
			}
		}
	}
	return "unassigned"
}

// SafeHTTPURL: o link vira href na interface, então só http(s) passa.
func SafeHTTPURL(value string) *string {
	if value == "" {
		return nil
	}
	u, err := url.Parse(value)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil
	}
	s := u.String()
	return &s
}

var priorityRe = regexp.MustCompile(`(?i)^P?([1-5])$`)

// ParsePriority: "P2", "2" ou 2 viram 2 (1 a 5); qualquer outra coisa é nil. A prioridade é opcional.
func ParsePriority(value string) *int {
	m := priorityRe.FindStringSubmatch(strings.TrimSpace(value))
	if m == nil {
		return nil
	}
	n, _ := strconv.Atoi(m[1])
	return &n
}

var (
	epochRe = regexp.MustCompile(`^\d+$`)
	tzRe    = regexp.MustCompile(`([+-]\d{2})(\d{2})$`)
)

// ParseTime lê epoch em milissegundos (texto) ou data ISO, inclusive com fuso "+0000"; inválido vira nil.
func ParseTime(value string) *time.Time {
	text := strings.TrimSpace(value)
	if text == "" {
		return nil
	}
	if epochRe.MatchString(text) {
		ms, err := strconv.ParseInt(text, 10, 64)
		if err != nil || ms <= 0 {
			return nil
		}
		t := time.UnixMilli(ms).UTC()
		return &t
	}
	text = tzRe.ReplaceAllString(text, "$1:$2")
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05", "2006-01-02 15:04:05", "2006-01-02"} {
		if t, err := time.Parse(layout, text); err == nil && t.UnixMilli() > 0 {
			t = t.UTC()
			return &t
		}
	}
	return nil
}

var unresolvedRe = regexp.MustCompile(`(?i)\$\{|^null$|^undefined$`)

// Unresolved: variável de modelo que a ferramenta não preencheu (ex.: "${latestEvent.deepLink}") conta como vazia.
func Unresolved(value string) bool {
	v := strings.TrimSpace(value)
	return v == "" || unresolvedRe.MatchString(v)
}

var tokenRe = regexp.MustCompile(`^[A-Za-z_][\w-]*:\S+$`)

// TokensFrom extrai pares chave:valor de um texto livre (descrição), separados por espaço.
func TokensFrom(text string) []string {
	out := []string{}
	for _, tok := range strings.Fields(text) {
		if tokenRe.MatchString(tok) {
			out = append(out, tok)
		}
	}
	return out
}

// Now permite fixar o relógio nos testes dos adaptadores.
var Now = time.Now
