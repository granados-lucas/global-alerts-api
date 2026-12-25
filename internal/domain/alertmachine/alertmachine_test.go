package alertmachine

import "testing"

func TestTransition(t *testing.T) {
	cases := []struct {
		name  string
		state State
		event Event
		want  Result
	}{
		{"muda de estado", OK, Triggered, Result{Kind: Changed, From: OK, To: Alert, Event: Triggered}},
		{"recupera", Alert, Recovered, Result{Kind: Changed, From: Alert, To: OK, Event: Recovered}},
		{"repetição não é transição", Alert, Triggered, Result{Kind: Unchanged, State: Alert, Event: Triggered}},
		{"evento desconhecido é rejeitado", OK, Event("bogus"), Result{Kind: Rejected, State: OK, Event: "bogus"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := Transition(c.state, c.event); got != c.want {
				t.Fatalf("got %+v, want %+v", got, c.want)
			}
		})
	}
}

func TestTodosOsParesSemLacunas(t *testing.T) {
	for _, s := range States {
		for _, e := range Events {
			if Transition(s, e).Kind == Rejected {
				t.Fatalf("%s/%s rejeitado", s, e)
			}
		}
	}
}

func TestEdges(t *testing.T) {
	edges := Edges()
	if len(edges) != len(States)*(len(Events)-1) {
		t.Fatalf("got %d arestas", len(edges))
	}
	want := Edge{From: NoData, Event: Warned, To: Warn}
	for _, e := range edges {
		if e == want {
			return
		}
	}
	t.Fatalf("falta a aresta %+v", want)
}

func TestEventTo(t *testing.T) {
	for _, e := range Events {
		if got := EventTo(target[e]); got != e {
			t.Fatalf("EventTo(%s) = %s, want %s", target[e], got, e)
		}
	}
}
