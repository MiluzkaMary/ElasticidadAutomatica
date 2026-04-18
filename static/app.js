const state = {
  status: null,
  expanded: new Set(),
  haproxyCache: {},
  events: []
};

window.addEventListener("DOMContentLoaded", () => {
  bindUI();
  connectSSE();
  refreshStatus();
  setInterval(refreshStatus, 5000);
});

function bindUI() {
  document.getElementById("btn-new-balancer").addEventListener("click", openModal);
  document.getElementById("btn-modal-cancel").addEventListener("click", closeModal);
  document.getElementById("btn-modal-create").addEventListener("click", createBalancerFlow);

  document.getElementById("btn-save-autoscaler").addEventListener("click", saveAutoscalerConfig);
  document.getElementById("autoscaler-enabled").addEventListener("change", toggleAutoscaler);

  document.getElementById("balancers-body").addEventListener("click", onBalancerTableClick);
}

function connectSSE() {
  const source = new EventSource("/api/events");
  source.onmessage = (event) => {
    try {
      const payload = JSON.parse(event.data);
      addEvent(payload);
    } catch (err) {
      console.error("Error parsing SSE event", err);
    }
  };
  source.onerror = () => {
    console.warn("SSE connection interrupted");
  };
}

async function refreshStatus() {
  try {
    const data = await apiJSON("GET", "/api/status");
    state.status = data;
    renderBalancers(data.loadbalancers || []);
    renderAutoscaler(data.autoscaler || {}, !!data.scalingInProgress);
    seedEventLog(data.eventLog || []);
  } catch (err) {
    console.error("Error loading status", err);
  }
}

function renderBalancers(loadbalancers) {
  const tbody = document.getElementById("balancers-body");
  tbody.innerHTML = "";

  if (!loadbalancers.length) {
    const tr = document.createElement("tr");
    tr.innerHTML = '<td colspan="6">No hay balanceadores creados.</td>';
    tbody.appendChild(tr);
    return;
  }

  loadbalancers.forEach((lb) => {
    const tr = document.createElement("tr");
    tr.innerHTML = `
      <td><span class="expandable-name" data-action="toggle-expand" data-lb-id="${lb.id}">${escapeHTML(lb.name)}</span></td>
      <td>${escapeHTML(lb.ip || "-")}</td>
      <td>${renderStatusBadge(lb.status)}</td>
      <td>${escapeHTML(lb.binaryOriginalName || "-")}</td>
      <td>${(lb.servers || []).length}</td>
      <td>
        <div class="actions-row">
          <button class="btn" data-action="add-server" data-lb-id="${lb.id}">Agregar servidor</button>
          <button class="btn btn-danger" data-action="delete-balancer" data-lb-id="${lb.id}">Eliminar balanceador</button>
        </div>
      </td>
    `;
    tbody.appendChild(tr);

    if (state.expanded.has(lb.id)) {
      const expandedTr = document.createElement("tr");
      expandedTr.innerHTML = `<td colspan="6">${renderExpandedBalancer(lb)}</td>`;
      tbody.appendChild(expandedTr);
    }
  });
}

function renderExpandedBalancer(lb) {
  const rows = (lb.servers || [])
    .map((srv) => {
      const cpu = Number(srv.cpuAverage || 0);
      const cpuClass = getCPUColor(cpu);
      return `
        <tr>
          <td>${escapeHTML(srv.name)}</td>
          <td>${escapeHTML(srv.ip || "-")}</td>
          <td>
            <div class="cpu-wrap">
              <div class="cpu-bar-bg">
                <div class="cpu-bar ${cpuClass}" style="width:${Math.max(0, Math.min(cpu, 100))}%;"></div>
              </div>
              <span class="cpu-label">${cpu.toFixed(2)}%</span>
            </div>
          </td>
          <td>${renderStatusBadge(srv.status)}</td>
          <td>
            <div class="actions-row">
              <button class="btn btn-danger" data-action="delete-server" data-server-id="${srv.id}">Eliminar servidor</button>
              <button class="btn" data-action="simulate" data-server-id="${srv.id}">Simular carga</button>
              <button class="btn" data-action="simulate-stop" data-server-id="${srv.id}">Detener simulacion</button>
            </div>
          </td>
        </tr>
      `;
    })
    .join("");

  const cfg = state.haproxyCache[lb.id] || "Cargando haproxy.cfg...";

  return `
    <div class="expanded-content">
      <div class="table-wrap">
        <table class="inner-table">
          <thead>
            <tr>
              <th>Nombre</th>
              <th>IP</th>
              <th>CPU%</th>
              <th>Estado</th>
              <th>Acciones</th>
            </tr>
          </thead>
          <tbody>${rows || '<tr><td colspan="5">Sin servidores</td></tr>'}</tbody>
        </table>
      </div>

      <div class="haproxy-block">
        <strong>haproxy.cfg</strong>
        <pre>${escapeHTML(cfg)}</pre>
      </div>
    </div>
  `;
}

function renderAutoscaler(autoscaler, scalingInProgress) {
  const enabled = !!autoscaler.enabled;
  document.getElementById("autoscaler-enabled").checked = enabled;
  document.getElementById("autoscaler-state-text").textContent = enabled ? "Activo" : "Pausado";

  document.getElementById("upper-threshold").value = valueOrEmpty(autoscaler.upperThreshold);
  document.getElementById("lower-threshold").value = valueOrEmpty(autoscaler.lowerThreshold);
  document.getElementById("sample-interval").value = valueOrEmpty(autoscaler.sampleIntervalSeconds);
  document.getElementById("evaluation-interval").value = valueOrEmpty(autoscaler.evaluationIntervalSeconds);

  document.getElementById("scaling-indicator").textContent = scalingInProgress ? "Escalando ahora..." : "";
}

function seedEventLog(logEntries) {
  if (state.events.length > 0 || !Array.isArray(logEntries)) {
    return;
  }
  state.events = logEntries.slice(-50);
  renderEventLog();
}

function addEvent(evt) {
  state.events.push(evt);
  if (state.events.length > 50) {
    state.events = state.events.slice(-50);
  }
  renderEventLog();
}

function renderEventLog() {
  const container = document.getElementById("event-log");
  container.innerHTML = state.events
    .map((evt) => {
      const level = String(evt.level || "INFO").toUpperCase();
      let cls = "event-info";
      if (level === "WARN") cls = "event-warn";
      if (level === "ERROR") cls = "event-error";
      const ts = evt.timestamp ? new Date(evt.timestamp).toLocaleString() : "-";
      return `<div class="event-line ${cls}">[${escapeHTML(ts)}] [${escapeHTML(level)}] ${escapeHTML(evt.message || "")}</div>`;
    })
    .join("");

  container.scrollTop = container.scrollHeight;
}

async function onBalancerTableClick(event) {
  const btn = event.target.closest("button, span");
  if (!btn) {
    return;
  }

  const action = btn.dataset.action;
  if (!action) {
    return;
  }

  try {
    if (action === "toggle-expand") {
      const lbID = btn.dataset.lbId;
      await expandBalancer(lbID);
      return;
    }
    if (action === "add-server") {
      const lbID = btn.dataset.lbId;
      if (!confirm("Agregar un nuevo servidor a este balanceador?")) return;
      await apiJSON("POST", `/api/balancer/${encodeURIComponent(lbID)}/server`);
      await refreshStatus();
      return;
    }
    if (action === "delete-balancer") {
      const lbID = btn.dataset.lbId;
      if (!confirm("Eliminar este balanceador y todos sus servidores?")) return;
      await apiJSON("DELETE", `/api/balancer/${encodeURIComponent(lbID)}`);
      state.expanded.delete(lbID);
      delete state.haproxyCache[lbID];
      await refreshStatus();
      return;
    }
    if (action === "delete-server") {
      const serverID = btn.dataset.serverId;
      if (!confirm("Eliminar este servidor?")) return;
      await apiJSON("DELETE", `/api/server/${encodeURIComponent(serverID)}`);
      await refreshStatus();
      return;
    }
    if (action === "simulate") {
      const serverID = btn.dataset.serverId;
      if (!confirm("Iniciar simulacion de carga en este servidor?")) return;
      await apiJSON("POST", `/api/server/${encodeURIComponent(serverID)}/simulate`);
      await refreshStatus();
      return;
    }
    if (action === "simulate-stop") {
      const serverID = btn.dataset.serverId;
      if (!confirm("Detener simulacion de carga en este servidor?")) return;
      await apiJSON("POST", `/api/server/${encodeURIComponent(serverID)}/simulate/stop`);
      await refreshStatus();
      return;
    }
  } catch (err) {
    alert(err.message || "Error ejecutando accion");
  }
}

async function expandBalancer(lbID) {
  if (!lbID) return;

  if (state.expanded.has(lbID)) {
    state.expanded.delete(lbID);
    renderBalancers(state.status?.loadbalancers || []);
    return;
  }

  state.expanded.add(lbID);
  renderBalancers(state.status?.loadbalancers || []);

  if (!state.haproxyCache[lbID]) {
    try {
      const response = await apiJSON("GET", `/api/balancer/${encodeURIComponent(lbID)}/haproxy`);
      state.haproxyCache[lbID] = response.config || "";
    } catch (err) {
      state.haproxyCache[lbID] = `Error cargando haproxy.cfg: ${err.message || err}`;
    }
    renderBalancers(state.status?.loadbalancers || []);
  }
}

function openModal() {
  document.getElementById("binary-file").value = "";
  document.getElementById("modal-progress").textContent = "";
  document.getElementById("modal-overlay").classList.remove("hidden");
}

function closeModal() {
  document.getElementById("modal-overlay").classList.add("hidden");
}

async function createBalancerFlow() {
  const fileInput = document.getElementById("binary-file");
  const progress = document.getElementById("modal-progress");

  if (!fileInput.files || fileInput.files.length === 0) {
    alert("Debes seleccionar un ejecutable.");
    return;
  }

  try {
    progress.textContent = "Subiendo binario...";
    const formData = new FormData();
    formData.append("file", fileInput.files[0]);

    const binaryData = await apiJSON("POST", "/api/binary", formData, true);

    progress.textContent = "Creando balanceador...";
    await apiJSON("POST", "/api/balancer", {
      binaryOriginalName: binaryData.binaryOriginalName,
      localBinaryPath: binaryData.localBinaryPath,
      servicePort: binaryData.servicePort
    });

    progress.textContent = "Balanceador en creacion.";
    closeModal();
    await refreshStatus();
  } catch (err) {
    progress.textContent = "";
    alert(err.message || "Error creando balanceador");
  }
}

async function saveAutoscalerConfig() {
  const upper = Number(document.getElementById("upper-threshold").value);
  const lower = Number(document.getElementById("lower-threshold").value);
  const sample = Number(document.getElementById("sample-interval").value);
  const evalInt = Number(document.getElementById("evaluation-interval").value);

  const payload = {};
  if (!Number.isNaN(upper)) payload.upperThreshold = upper;
  if (!Number.isNaN(lower)) payload.lowerThreshold = lower;
  if (Number.isInteger(sample) && sample > 0) payload.sampleIntervalSeconds = sample;
  if (Number.isInteger(evalInt) && evalInt > 0) payload.evaluationIntervalSeconds = evalInt;

  try {
    await apiJSON("PUT", "/api/autoscaler/config", payload);
    await refreshStatus();
  } catch (err) {
    alert(err.message || "Error guardando configuracion de autoscaler");
  }
}

async function toggleAutoscaler() {
  try {
    await apiJSON("POST", "/api/autoscaler/toggle", {});
    await refreshStatus();
  } catch (err) {
    alert(err.message || "Error cambiando estado del autoscaler");
  }
}

function renderStatusBadge(status) {
  const normalized = String(status || "").toUpperCase();
  if (normalized === "READY") {
    return `<span class="badge badge-ready">${escapeHTML(normalized)}</span>`;
  }
  if (normalized === "ERROR" || normalized === "UNREACHABLE") {
    return `<span class="badge badge-error">${escapeHTML(normalized)}</span>`;
  }
  return `<span class="badge badge-progress">${escapeHTML(normalized || "UNKNOWN")}</span>`;
}

function getCPUColor(percentage) {
  if (percentage < 50) return "cpu-low";
  if (percentage <= 80) return "cpu-mid";
  return "cpu-high";
}

function valueOrEmpty(v) {
  return v === undefined || v === null ? "" : String(v);
}

function escapeHTML(value) {
  return String(value)
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;")
    .replaceAll("'", "&#39;");
}

async function apiJSON(method, url, body, isFormData = false) {
  const options = { method, headers: {} };

  if (body !== undefined) {
    if (isFormData) {
      options.body = body;
    } else {
      options.headers["Content-Type"] = "application/json";
      options.body = JSON.stringify(body);
    }
  }

  const response = await fetch(url, options);
  const text = await response.text();

  let json = {};
  if (text) {
    try {
      json = JSON.parse(text);
    } catch (err) {
      json = { raw: text };
    }
  }

  if (!response.ok) {
    throw new Error(json.error || `HTTP ${response.status}`);
  }

  return json;
}
