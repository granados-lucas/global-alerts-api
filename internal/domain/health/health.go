// Package health calcula a saúde de uma aplicação ou jornada a partir dos seus alertas ativos.
//
// PESO = PRIORIDADE do alerta (P1 a P5; 1 é a mais alta). A escala é exponencial para que um P1 pese mais
// que vários P5 juntos; alerta sem prioridade conta como P3. Dois resultados, ambos dos mesmos alertas:
//   - Status (cor): pior estado, com REBAIXAMENTO por prioridade: "alert" só deixa vermelho se for P1 a P3;
//     P4 e P5 em "alert" deixam âmbar (warn).
//   - Health (índice, 0 a 100): média ponderada pelo peso; 100 = tudo saudável.
package health

import (
	"math"
	"sort"

	am "github.com/granados-lucas/global-alerts-api/internal/domain/alertmachine"
)

var priorityWeights = map[int]int{1: 16, 2: 8, 3: 4, 4: 2, 5: 1}

const (
	DefaultPriority = 3
	// MaxRedPriority é a prioridade mais baixa (número mais alto) que ainda pode deixar um item vermelho.
	MaxRedPriority = 3
)

// Gravidade para escolher o pior estado: um "alert" que conta vence tudo.
var severity = map[am.State]int{am.OK: 0, am.NoData: 1, am.Warn: 2, am.Alert: 3}

// Quanto cada estado desconta do índice (no_data pesa pouco: não é falha comprovada).
var stateFactor = map[am.State]float64{am.OK: 0, am.NoData: 0.25, am.Warn: 0.5, am.Alert: 1}

type Counts map[am.State]int

// Bucket agrupa alertas ativos por estado e prioridade (nil = sem prioridade).
type Bucket struct {
	State    am.State
	Priority *int
	N        int
}

type Summary struct {
	Counts Counts
	Total  int
	// Status é a cor, já com o rebaixamento por prioridade. nil = sem alertas.
	Status *am.State
	// Health é o índice ponderado (0 a 100). nil = sem alertas.
	Health *int
	// Downgraded conta alertas em "alert" que não deixam vermelho por serem de baixa prioridade (P4/P5).
	Downgraded int
}

func EmptyCounts() Counts {
	return Counts{am.OK: 0, am.Warn: 0, am.Alert: 0, am.NoData: 0}
}

func normalize(p *int) int {
	if p != nil {
		if _, ok := priorityWeights[*p]; ok {
			return *p
		}
	}
	return DefaultPriority
}

func WeightOf(p *int) int { return priorityWeights[normalize(p)] }

// EffectiveState é o estado que conta para a cor: "alert" de prioridade baixa vira "warn".
func EffectiveState(s am.State, p *int) am.State {
	if s == am.Alert && normalize(p) > MaxRedPriority {
		return am.Warn
	}
	return s
}

func Summarize(buckets []Bucket) Summary {
	out := Summary{Counts: EmptyCounts()}
	var weight, loss float64
	for _, b := range buckets {
		if b.N <= 0 {
			continue
		}
		out.Counts[b.State] += b.N
		out.Total += b.N
		eff := EffectiveState(b.State, b.Priority)
		if eff != b.State {
			out.Downgraded += b.N
		}
		if out.Status == nil || severity[eff] > severity[*out.Status] {
			e := eff
			out.Status = &e
		}
		w := float64(WeightOf(b.Priority))
		weight += w * float64(b.N)
		loss += w * stateFactor[b.State] * float64(b.N)
	}
	if out.Total > 0 {
		h := int(math.Round(100 * (1 - loss/weight)))
		out.Health = &h
	}
	return out
}

// Merge une listas de grupos (ex.: as aplicações de uma jornada) somando os iguais, na ordem da primeira aparição.
func Merge(lists ...[]Bucket) []Bucket {
	type key struct {
		state am.State
		prio  int // 0 = sem prioridade
	}
	index := map[key]int{}
	var merged []Bucket
	for _, list := range lists {
		for _, b := range list {
			k := key{state: b.State}
			if b.Priority != nil {
				k.prio = *b.Priority
			}
			if i, ok := index[k]; ok {
				merged[i].N += b.N
				continue
			}
			index[k] = len(merged)
			merged = append(merged, b)
		}
	}
	return merged
}

// SortBySeverityDesc ordena do mais grave para o menos grave; sem estado (nil) vai para o fim.
func SortBySeverityDesc(states []*am.State) {
	rank := func(s *am.State) int {
		if s == nil {
			return -1
		}
		return severity[*s]
	}
	sort.SliceStable(states, func(i, j int) bool { return rank(states[i]) > rank(states[j]) })
}

// SortByHealthAsc ordena pior saúde primeiro (índice menor); sem índice vai para o fim.
func SortByHealthAsc(values []*int) {
	rank := func(v *int) int {
		if v == nil {
			return 101
		}
		return *v
	}
	sort.SliceStable(values, func(i, j int) bool { return rank(values[i]) < rank(values[j]) })
}
