// Package alertmachine é a fonte única de estados e transições de um alerta.
// Puro, sem I/O. Estados e transições são premissas iniciais (ver PRODUCT.md do projeto original).
package alertmachine

type State string
type Event string

const (
	OK     State = "ok"
	Warn   State = "warn"
	Alert  State = "alert"
	NoData State = "no_data"
)

const (
	Recovered   Event = "recovered"
	Warned      Event = "warned"
	Triggered   Event = "triggered"
	DataMissing Event = "data_missing"
)

var States = []State{OK, Warn, Alert, NoData}
var Events = []Event{Recovered, Warned, Triggered, DataMissing}

var target = map[Event]State{Recovered: OK, Warned: Warn, Triggered: Alert, DataMissing: NoData}

// EventTo devolve o evento que leva a um estado, para quando o provedor informa o estado e não a transição.
func EventTo(s State) Event {
	for _, e := range Events {
		if target[e] == s {
			return e
		}
	}
	return ""
}

// ValidState diz se s é um dos estados conhecidos.
func ValidState(s State) bool {
	for _, k := range States {
		if k == s {
			return true
		}
	}
	return false
}

type Kind string

const (
	Changed   Kind = "changed"
	Unchanged Kind = "unchanged"
	Rejected  Kind = "rejected"
)

// Result é o desfecho de aplicar um evento a um estado. From e To só valem em Changed.
type Result struct {
	Kind  Kind
	State State // estado atual (Unchanged e Rejected)
	From  State
	To    State
	Event Event
}

// Transition aplica o evento. Premissa: qualquer estado alcança qualquer outro; restrições entrariam em target/Edges.
func Transition(state State, event Event) Result {
	to, known := target[event]
	if !known {
		return Result{Kind: Rejected, State: state, Event: event}
	}
	// Evento que leva ao estado atual (reentrega ou repetição) não é transição.
	if to == state {
		return Result{Kind: Unchanged, State: state, Event: event}
	}
	return Result{Kind: Changed, From: state, To: to, Event: event}
}

type Edge struct {
	From  State
	Event Event
	To    State
}

// Edges lista cada transição permitida, para o grafo da interface.
func Edges() []Edge {
	var edges []Edge
	for _, from := range States {
		for _, e := range Events {
			if target[e] != from {
				edges = append(edges, Edge{From: from, Event: e, To: target[e]})
			}
		}
	}
	return edges
}

// StateFor devolve o estado a que um evento leva (vazio se o evento é desconhecido).
func StateFor(e Event) State { return target[e] }
