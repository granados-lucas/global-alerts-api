package health

import (
	"reflect"
	"testing"

	am "github.com/granados-lucas/global-alerts-api/internal/domain/alertmachine"
)

func counts(ok, warn, alert, noData int) Counts {
	return Counts{am.OK: ok, am.Warn: warn, am.Alert: alert, am.NoData: noData}
}

func status(s Summary) am.State {
	if s.Status == nil {
		return ""
	}
	return *s.Status
}

func TestCorSegueAOrdemDeGravidade(t *testing.T) {
	cases := []struct {
		name string
		in   Counts
		want am.State
	}{
		{"alert vence", counts(2, 0, 1, 0), am.Alert},
		{"warn vence no_data", counts(5, 1, 0, 3), am.Warn},
		{"no_data vence ok", counts(5, 0, 0, 1), am.NoData},
		{"só ok", counts(1, 0, 0, 0), am.OK},
		{"sem alertas", nil, ""},
		{"contagem zerada é ignorada", counts(0, 0, 0, 0), ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := status(Summarize(c.in)); got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestSummarize(t *testing.T) {
	empty := Summarize(nil)
	if empty.Total != 0 || empty.Status != nil || empty.Health != nil || !reflect.DeepEqual(empty.Counts, EmptyCounts()) {
		t.Fatalf("vazio: %+v", empty)
	}
	s := Summarize(counts(40, 0, 1, 0))
	if status(s) != am.Alert || s.Total != 41 || s.Counts[am.OK] != 40 || s.Counts[am.Alert] != 1 {
		t.Fatalf("um alert deixa vermelho entre muitos saudáveis: %+v", s)
	}
}

func TestIndiceDeSaude(t *testing.T) {
	cases := []struct {
		name string
		in   Counts
		want int
	}{
		{"tudo ok", counts(3, 0, 0, 0), 100},
		{"um alert", counts(0, 0, 1, 0), 0},
		{"metade em alert", counts(1, 0, 1, 0), 50},
		{"no_data desconta 25%", counts(0, 0, 0, 1), 75},
		{"warn desconta 50%", counts(0, 1, 0, 0), 50},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := Summarize(c.in)
			if s.Health == nil || *s.Health != c.want {
				t.Fatalf("got %v, want %d", s.Health, c.want)
			}
		})
	}
}

func TestMergeSomaContagens(t *testing.T) {
	merged := Merge(counts(2, 0, 1, 0), counts(3, 1, 0, 0))
	if !reflect.DeepEqual(merged, counts(5, 1, 1, 0)) {
		t.Fatalf("got %+v", merged)
	}
}

func TestOrdenacao(t *testing.T) {
	n := func(v int) *int { return &v }
	values := []*int{nil, n(90), n(10)}
	SortByHealthAsc(values)
	if *values[0] != 10 || *values[1] != 90 || values[2] != nil {
		t.Fatalf("pior índice primeiro, sem índice no fim: %v", values)
	}
	alert, ok := am.Alert, am.OK
	states := []*am.State{&ok, nil, &alert}
	SortBySeverityDesc(states)
	if *states[0] != am.Alert || *states[1] != am.OK || states[2] != nil {
		t.Fatalf("got %v", states)
	}
}
