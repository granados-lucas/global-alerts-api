package health

import (
	"reflect"
	"testing"

	am "github.com/granados-lucas/global-alerts-api/internal/domain/alertmachine"
)

func p(n int) *int { return &n }

func b(s am.State, prio *int, n int) Bucket { return Bucket{State: s, Priority: prio, N: n} }

func status(s Summary) am.State {
	if s.Status == nil {
		return ""
	}
	return *s.Status
}

func healthOf(t *testing.T, buckets ...Bucket) int {
	t.Helper()
	s := Summarize(buckets)
	if s.Health == nil {
		t.Fatal("índice nulo")
	}
	return *s.Health
}

func TestCorSegueAOrdemDeGravidade(t *testing.T) {
	cases := []struct {
		name    string
		buckets []Bucket
		want    am.State
	}{
		{"alert vence", []Bucket{b(am.OK, p(1), 2), b(am.Alert, p(1), 1)}, am.Alert},
		{"warn vence no_data", []Bucket{b(am.OK, p(1), 5), b(am.Warn, p(1), 1), b(am.NoData, p(1), 3)}, am.Warn},
		{"no_data vence ok", []Bucket{b(am.OK, p(1), 5), b(am.NoData, p(1), 1)}, am.NoData},
		{"só ok", []Bucket{b(am.OK, p(1), 1)}, am.OK},
		{"sem alertas", nil, ""},
		{"grupo vazio é ignorado", []Bucket{b(am.Alert, p(1), 0)}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := status(Summarize(c.buckets)); got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestPesoEPrioridade(t *testing.T) {
	for prio, want := range map[int]int{1: 16, 2: 8, 3: 4, 4: 2, 5: 1, 9: 4} {
		if got := WeightOf(p(prio)); got != want {
			t.Fatalf("P%d: peso %d, want %d", prio, got, want)
		}
	}
	if WeightOf(nil) != 4 {
		t.Fatal("sem prioridade conta como P3")
	}
	for _, prio := range []*int{p(1), p(2), p(3), nil} {
		if EffectiveState(am.Alert, prio) != am.Alert {
			t.Fatalf("P1 a P3 e sem prioridade continuam alert (%v)", prio)
		}
	}
	for _, prio := range []int{4, 5} {
		if EffectiveState(am.Alert, p(prio)) != am.Warn {
			t.Fatalf("P%d em alert deveria virar warn", prio)
		}
	}
	if EffectiveState(am.Warn, p(5)) != am.Warn || EffectiveState(am.NoData, p(5)) != am.NoData || EffectiveState(am.OK, p(1)) != am.OK {
		t.Fatal("só alert é rebaixado")
	}
}

func TestSummarize(t *testing.T) {
	empty := Summarize(nil)
	if empty.Total != 0 || empty.Status != nil || empty.Health != nil || empty.Downgraded != 0 || !reflect.DeepEqual(empty.Counts, EmptyCounts()) {
		t.Fatalf("vazio: %+v", empty)
	}

	s := Summarize([]Bucket{b(am.OK, p(2), 40), b(am.Alert, p(3), 1)})
	if status(s) != am.Alert || s.Total != 41 || s.Downgraded != 0 || s.Counts[am.OK] != 40 || s.Counts[am.Alert] != 1 {
		t.Fatalf("um P3 em alert deixa vermelho entre muitos saudáveis: %+v", s)
	}

	s = Summarize([]Bucket{b(am.OK, p(1), 10), b(am.Alert, p(5), 2), b(am.Alert, p(4), 1)})
	if status(s) != am.Warn || s.Downgraded != 3 || s.Counts[am.Alert] != 3 {
		t.Fatalf("P4/P5 em alert só deixa âmbar: %+v", s)
	}
	if status(Summarize([]Bucket{b(am.Alert, p(5), 1), b(am.Alert, p(2), 1)})) != am.Alert {
		t.Fatal("P2 em alert deixa vermelho")
	}
}

func TestIndiceDeSaude(t *testing.T) {
	cases := []struct {
		name    string
		buckets []Bucket
		want    int
	}{
		{"tudo ok", []Bucket{b(am.OK, p(1), 3)}, 100},
		{"um P1 em alert", []Bucket{b(am.Alert, p(1), 1)}, 0},
		{"P1 saudável e P5 em alert: perda 1/17", []Bucket{b(am.OK, p(1), 1), b(am.Alert, p(5), 1)}, 94},
		{"P1 em alert e P5 saudável: perda 16/17", []Bucket{b(am.Alert, p(1), 1), b(am.OK, p(5), 1)}, 6},
		{"no_data desconta 25%", []Bucket{b(am.NoData, p(2), 1)}, 75},
		{"warn desconta 50%", []Bucket{b(am.Warn, nil, 1)}, 50},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := healthOf(t, c.buckets...); got != c.want {
				t.Fatalf("got %d, want %d", got, c.want)
			}
		})
	}
	base := b(am.OK, p(3), 4)
	if healthOf(t, base, b(am.Alert, p(1), 1)) >= healthOf(t, base, b(am.Alert, p(5), 1)) {
		t.Fatal("o mesmo alerta pesa mais quanto mais alta a prioridade")
	}
}

func TestMergeSomaIguaisEMantemDiferentes(t *testing.T) {
	merged := Merge(
		[]Bucket{b(am.OK, p(1), 2), b(am.Alert, nil, 1)},
		[]Bucket{b(am.OK, p(1), 3), b(am.Alert, p(5), 1)},
	)
	if len(merged) != 3 || merged[0].N != 5 {
		t.Fatalf("got %+v", merged)
	}
}

func TestOrdenacao(t *testing.T) {
	values := []*int{nil, p(90), p(10)}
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
