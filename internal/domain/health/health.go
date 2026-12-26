// Package health calcula a saúde de uma aplicação ou jornada a partir dos seus alertas ativos.
//
// Todo alerta pesa igual. Dois resultados, ambos dos mesmos alertas:
//   - Status (cor): o pior estado entre os alertas (alert > warn > no_data > ok).
//   - Health (índice, 0 a 100): 100 menos o desconto médio por alerta; 100 = tudo saudável.
package health

import (
	"math"
	"sort"

	am "github.com/granados-lucas/global-alerts-api/internal/domain/alertmachine"
)

// Gravidade para escolher o pior estado: um "alert" que conta vence tudo.
var severity = map[am.State]int{am.OK: 0, am.NoData: 1, am.Warn: 2, am.Alert: 3}

// Quanto cada estado desconta do índice (no_data pesa pouco: não é falha comprovada).
var stateFactor = map[am.State]float64{am.OK: 0, am.NoData: 0.25, am.Warn: 0.5, am.Alert: 1}

type Counts map[am.State]int

type Summary struct {
	Counts Counts
	Total  int
	// Status é a cor (pior estado). nil = sem alertas.
	Status *am.State
	// Health é o índice (0 a 100). nil = sem alertas.
	Health *int
}

func EmptyCounts() Counts {
	return Counts{am.OK: 0, am.Warn: 0, am.Alert: 0, am.NoData: 0}
}

func Summarize(counts Counts) Summary {
	out := Summary{Counts: EmptyCounts()}
	var loss float64
	for state, n := range counts {
		if n <= 0 {
			continue
		}
		out.Counts[state] += n
		out.Total += n
		if out.Status == nil || severity[state] > severity[*out.Status] {
			st := state
			out.Status = &st
		}
		loss += stateFactor[state] * float64(n)
	}
	if out.Total > 0 {
		h := int(math.Round(100 * (1 - loss/float64(out.Total))))
		out.Health = &h
	}
	return out
}

// Merge soma contagens (ex.: as aplicações de uma jornada).
func Merge(lists ...Counts) Counts {
	merged := EmptyCounts()
	for _, list := range lists {
		for state, n := range list {
			merged[state] += n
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
