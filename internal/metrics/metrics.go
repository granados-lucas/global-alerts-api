// Package metrics guarda as métricas do processo (contadores e histogramas) e as escreve no formato de texto do Prometheus.
// O estado que vive no banco (alertas por estado, silêncios pendentes) é medido na hora da coleta e entra como Gauge.
// Sem rótulos de alta cardinalidade: nunca id de alerta, nome ou usuário.
package metrics

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
)

type Labels map[string]string

type kind int

const (
	counter kind = iota
	histogram
)

type definition struct {
	name string
	kind kind
	help string
}

// Em ordem de saída; só estes nomes existem.
var definitions = []definition{
	{"webhook_requests_total", counter, "Webhooks recebidos, por fonte e resultado."},
	{"webhook_duration_seconds", histogram, "Tempo de processamento do webhook, por fonte."},
	{"remediation_runs_total", counter, "Execuções de remediação, por resultado."},
	{"combination_transitions_total", counter, "Mudanças de estado das combinações, por novo estado."},
	{"combination_evaluation_errors_total", counter, "Falhas ao avaliar combinações depois de um evento (o avaliador periódico recupera)."},
	{"combination_automation_runs_total", counter, "Execuções de automação de combinação, por resultado."},
	{"mute_operations_total", counter, "Operações de silenciar/reativar, por ação e resultado."},
	{"provider_api_requests_total", counter, "Chamadas à API da fonte, por operação e resultado."},
	{"reconciliation_runs_total", counter, "Execuções da reconciliação, por fonte e resultado."},
	{"reconciliation_duration_seconds", histogram, "Duração da reconciliação, por fonte."},
	{"unhandled_errors_total", counter, "Erros inesperados que viraram resposta 500."},
}

var Buckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}

const Prefix = "global_alerts_"

type series struct {
	labels  Labels
	value   float64
	buckets []float64
	sum     float64
}

var (
	mu    sync.Mutex
	store = map[string]map[string]*series{}
)

func keyOf(l Labels) string {
	keys := make([]string, 0, len(l))
	for k := range l {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = k + "=" + l[k]
	}
	b, _ := json.Marshal(parts)
	return string(b)
}

func get(name string, l Labels) *series {
	all := store[name]
	if all == nil {
		all = map[string]*series{}
		store[name] = all
	}
	key := keyOf(l)
	s := all[key]
	if s == nil {
		s = &series{labels: l, buckets: make([]float64, len(Buckets))}
		all[key] = s
	}
	return s
}

func Inc(name string, l Labels) { Add(name, l, 1) }

func Add(name string, l Labels, by float64) {
	mu.Lock()
	defer mu.Unlock()
	get(name, l).value += by
}

func Observe(name string, l Labels, seconds float64) {
	mu.Lock()
	defer mu.Unlock()
	s := get(name, l)
	s.value++
	s.sum += seconds
	for i, bound := range Buckets {
		if seconds <= bound {
			s.buckets[i]++
		}
	}
}

// Read devolve o valor de uma série (testes e tela de status).
func Read(name string, l Labels) float64 {
	mu.Lock()
	defer mu.Unlock()
	if s := store[name][keyOf(l)]; s != nil {
		return s.value
	}
	return 0
}

func Reset() {
	mu.Lock()
	defer mu.Unlock()
	store = map[string]map[string]*series{}
}

// Gauge é uma medida calculada na hora da coleta.
type Gauge struct {
	Name, Help string
	Samples    []Sample
}

type Sample struct {
	Labels Labels
	Value  float64
}

var escaper = strings.NewReplacer(`\`, `\\`, "\n", `\n`, `"`, `\"`)

func format(l Labels) string {
	if len(l) == 0 {
		return ""
	}
	keys := make([]string, 0, len(l))
	for k := range l {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf(`%s="%s"`, k, escaper.Replace(l[k]))
	}
	return "{" + strings.Join(parts, ",") + "}"
}

func num(v float64) string { return fmt.Sprintf("%g", v) }

func Render(gauges []Gauge) string {
	mu.Lock()
	defer mu.Unlock()
	var b strings.Builder
	for _, d := range definitions {
		full := Prefix + d.name
		typ := "counter"
		if d.kind == histogram {
			typ = "histogram"
		}
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s %s\n", full, d.help, full, typ)
		all := store[d.name]
		keys := make([]string, 0, len(all))
		for k := range all {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			s := all[k]
			if d.kind == counter {
				fmt.Fprintf(&b, "%s%s %s\n", full, format(s.labels), num(s.value))
				continue
			}
			with := func(le string) Labels {
				out := Labels{"le": le}
				for lk, lv := range s.labels {
					out[lk] = lv
				}
				return out
			}
			for i, bound := range Buckets {
				fmt.Fprintf(&b, "%s_bucket%s %s\n", full, format(with(num(bound))), num(s.buckets[i]))
			}
			fmt.Fprintf(&b, "%s_bucket%s %s\n%s_sum%s %s\n%s_count%s %s\n",
				full, format(with("+Inf")), num(s.value), full, format(s.labels), num(s.sum), full, format(s.labels), num(s.value))
		}
	}
	for _, g := range gauges {
		full := Prefix + g.Name
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s gauge\n", full, g.Help, full)
		for _, s := range g.Samples {
			fmt.Fprintf(&b, "%s%s %s\n", full, format(s.Labels), num(s.Value))
		}
	}
	return b.String()
}
