// Oráculo independente: reimplementa as regras esperadas da máquina de estados.
const TRIGGERS = { hook: ["alert"], api: ["alert", "warn"], flaky: ["alert"] };
const SEVERITY = { ok: 0, no_data: 1, warn: 2, alert: 3 };
// Quanto cada estado desconta do índice de saúde (todo alerta pesa igual).
const FACTOR = { ok: 0, no_data: 0.25, warn: 0.5, alert: 1 };

export function createModel(monitors) {
  const byId = new Map(
    monitors.map((m) => [m.monitorId, { monitor: m, state: "no_data", truth: "no_data", lastTs: null, transitions: 0, remediations: 0 }]),
  );
  return {
    get: (id) => byId.get(id),
    all: () => [...byId.values()],
    /** Retorna 'applied' | 'unchanged' | 'stale' como a aplicação principal deve responder. */
    apply(id, state, ts) {
      const m = byId.get(id);
      if (m.lastTs !== null && ts < m.lastTs) return "stale";
      m.lastTs = ts;
      m.truth = state; // evento entregue: o que o provedor tem e o que o app mostra coincidem
      if (m.state === state) return "unchanged";
      m.state = state;
      m.transitions += 1;
      const kind = m.monitor.remediation;
      if (kind && TRIGGERS[kind].includes(state)) m.remediations += 1;
      return "applied";
    },
    /** Mudança no provedor sem webhook (monitor silenciado): só a verdade do provedor muda. */
    silentChange(id, state) {
      byId.get(id).truth = state;
    },
    /** Cor (pior estado) e índice de saúde de um conjunto de aplicações: reimplementação independente. */
    health(applicationNames) {
      const set = new Set(applicationNames);
      let status = null;
      let loss = 0;
      let total = 0;
      for (const m of byId.values()) {
        if (!set.has(m.monitor.application)) continue;
        if (status === null || SEVERITY[m.state] > SEVERITY[status]) status = m.state;
        loss += FACTOR[m.state];
        total += 1;
      }
      return { status, health: total === 0 ? null : Math.round(100 * (1 - loss / total)) };
    },
    journeyStatus(applicationNames) {
      return this.health(applicationNames).status;
    },
    applicationStatus(name) {
      return this.health([name]).status;
    },
  };
}
