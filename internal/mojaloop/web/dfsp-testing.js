const endpoint = "/api/dfsp-testing";
const form = document.querySelector("#test-form");
const payer = document.querySelector("#payer");
const payee = document.querySelector("#payee");
const payerPhone = document.querySelector("#payer-phone");
const payeePhone = document.querySelector("#payee-phone");
const collectionName = document.querySelector("#collection-name");
const customCollectionName = document.querySelector("#custom-collection-name");
const bothDirections = document.querySelector("#both-directions");
const swap = document.querySelector("#swap");
const status = document.querySelector("#test-status");
const confirmTransfer = document.querySelector("#confirm-transfer");
const transferStatus = document.querySelector("#transfer-status");
const downloadLog = document.querySelector("#download-log");
const runInfo = document.querySelector("#run-info");
const setupLog = document.querySelector("#setup-log");
const actions = document.querySelectorAll("[data-action]");
const historyKey = "rasul-latest-dfsp-test";
let busy = false;
let ready = false;
let run = null;
const trace = [];

async function api(path, body) {
  const options = { headers: { Accept: "application/json" } };
  if (body) {
    options.method = "POST";
    options.headers["Content-Type"] = "application/json";
    options.body = JSON.stringify(body);
  }
  const response = await fetch(path, options);
  if (!response.headers.get("content-type")?.includes("json")) {
    throw new Error(`Rasul returned HTTP ${response.status}. Check your dashboard sign-in and connection.`);
  }
  const result = await response.json();
  if (!response.ok) throw new Error(result.error || `Rasul returned HTTP ${response.status}.`);
  return result;
}

function setStatus(message, state = "") {
  status.textContent = message;
  status.dataset.state = state;
}

function updateActions() {
  const pair = ready && payer.value && payee.value && payer.value !== payee.value;
  for (const action of actions) action.disabled = busy || !pair;
  for (const input of form.querySelectorAll("input, select")) input.disabled = busy;
  swap.disabled = busy || !pair;
  confirmTransfer.disabled = busy || run?.status !== "QUOTED";
  transferStatus.disabled = busy || !run || ["QUOTED", "EXPIRED"].includes(run.status);
  downloadLog.disabled = !trace.length && setupLog.hidden;
  updateCollectionNames(pair);
}

function updateCollectionNames(pair) {
  const currency = form.elements.currency.value.trim().toLowerCase();
  const base = pair && /^[a-z]{3}$/.test(currency) ?
    `${payer.value}-${payee.value}-${currency}${bothDirections.checked ? "-both" : ""}` : "";
  collectionName.options[0].text = base ? `${base}-smoke` : "Smoke test";
  collectionName.options[1].text = base ? `${base}-transfer` : "Transfer test";
  collectionName.disabled = busy || !pair;
  bothDirections.disabled = busy || !pair;
  const custom = collectionName.value === "custom";
  document.querySelector("#custom-collection").hidden = !custom;
  customCollectionName.disabled = collectionName.disabled || !custom;
}

function showRun(result) {
  run = result;
  try { sessionStorage.setItem(historyKey, JSON.stringify(result)); } catch {}
  runInfo.replaceChildren();
  if (run) {
    const expiry = new Date(run.expiresAt);
    const fields = [["Route", `${run.payer} → ${run.payee}`], ["Quoted total", `${run.amount} ${run.currency}`],
      ["Transfer ID", run.id], ["State", run.status]];
    if (run.status === "QUOTED" && !Number.isNaN(expiry.valueOf())) fields.push(["Quote expires", expiry.toLocaleString()]);
    for (const [label, value] of fields) {
      const term = document.createElement("dt");
      const detail = document.createElement("dd");
      term.textContent = label;
      detail.textContent = value;
      runInfo.append(term, detail);
    }
  }
  runInfo.hidden = !run;
  updateActions();
}

function showAccounts(rows) {
  const body = document.querySelector("#account-rows");
  body.replaceChildren();
  for (const account of rows) {
    const row = body.insertRow();
    for (const value of [account.dfsp, account.currency, account.settlement, account.position, account.debitCap]) {
      row.insertCell().textContent = value;
    }
  }
  document.querySelector("#accounts").hidden = !rows.length;
}

function addTrace(rows) {
  const container = document.querySelector("#traces");
  for (const row of rows) {
    trace.push(row);
    const details = document.createElement("details");
    details.className = "test-trace";
    const title = document.createElement("summary");
    const json = document.createElement("pre");
    json.className = "test-json";
    title.textContent = `${row.name} · ${row.method} ${row.path} · ${row.status ? `HTTP ${row.status}` : "No response"} · ${row.milliseconds} ms`;
    json.textContent = JSON.stringify({ request: row.request ?? null, response: row.response ?? null }, null, 2);
    details.append(title, json);
    container.prepend(details);
  }
  while (trace.length > 100) {
    trace.shift();
    container.lastElementChild.remove();
  }
  document.querySelector("#no-trace").hidden = trace.length > 0 || !setupLog.hidden;
}

async function watchOracle() {
  for (;;) {
    const operation = await api("/api/operation");
    if (operation.component !== "dfsp-testing-oracle") throw new Error("The Oracle operation log is unavailable.");
    setupLog.hidden = false;
    setupLog.textContent = operation.log || operation.message;
    document.querySelector("#no-trace").hidden = true;
    setStatus(operation.message, operation.state);
    if (operation.state !== "running") return;
    await new Promise(resolve => setTimeout(resolve, 2000));
  }
}

async function perform(action) {
  if (busy) return;
  if (action === "export-ttk") {
    await downloadTTKCollection();
    return;
  }
  const payload = Object.fromEntries(new FormData(form));
  if (["prepare", "lookup", "quote"].includes(action) && !(payerPhone.reportValidity() && payeePhone.reportValidity())) return;
  if (action === "quote" && !document.querySelector("#test-amount").reportValidity()) return;
  payload.action = action;
  payload.currency = payload.currency.trim().toUpperCase();
  if (["install-oracle", "prepare", "fund", "confirm"].includes(action)) {
    const prompts = {
      "install-oracle": `Set up a private sandbox MSISDN oracle for ${payload.currency}?`,
      prepare: `Register ${payload.payerPhone} for ${payload.payer} and ${payload.payeePhone} for ${payload.payee}?`,
      fund: `Prepare sandbox liquidity and debit cap of at least ${document.querySelector("#funding").value} ${payload.currency} for ${payload.payer}?`,
      confirm: run && `Confirm the ${run.amount} ${run.currency} sandbox test transfer from ${run.payer} to ${run.payee}?`
    };
    if (!prompts[action] || !window.confirm(prompts[action])) return;
    payload.confirmed = true;
  }
  if (action === "fund") payload.amount = document.querySelector("#funding").value.trim();
  if (action === "confirm" || action === "transfer-status") payload.runId = run?.id;
  busy = true;
  updateActions();
  setStatus("Running the selected action…");
  try {
    const result = await api(endpoint, payload);
    if (action === "install-oracle") await watchOracle();
    else {
      addTrace(result.trace || []);
      if (result.accounts) showAccounts(result.accounts);
      if (result.run) {
        showRun(result.run);
        await loadTestHistory();
      }
      setStatus(result.error || result.message, result.error ? "failed" : "succeeded");
    }
  } catch (error) {
    setStatus(error.message, "failed");
  } finally {
    busy = false;
    updateActions();
  }
}

async function downloadTTKCollection() {
  const message = document.querySelector("#ttk-export-status");
  if (!form.reportValidity() || !customCollectionName.reportValidity()) return;
  const values = Object.fromEntries(new FormData(form));
  values.currency = values.currency.trim().toUpperCase();
  values.collectionName = collectionName.value === "custom" ?
    customCollectionName.value.trim() : collectionName.selectedOptions[0].text;
  values.bothDirections = bothDirections.checked;
  busy = true;
  updateActions();
  message.textContent = "Preparing the Testing Toolkit collection…";
  try {
    const collection = await api(`${endpoint}/collections`, values);
    const content = JSON.stringify(collection, null, 2) + "\n";
    const url = URL.createObjectURL(new Blob([content], { type: "application/json" }));
    const link = document.createElement("a");
    link.href = url;
    link.download = `${collection.name.replaceAll(" ", "-")}.json`;
    link.click();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
    message.textContent = `Downloaded ${link.download}. Import it in Testing Toolkit → Test Runner → Collection Manager.`;
  } catch (error) {
    message.textContent = error.message;
  } finally {
    busy = false;
    updateActions();
  }
}

form.addEventListener("submit", event => {
  event.preventDefault();
  perform("quote");
});
for (const button of actions) {
  if (button.type !== "submit") button.addEventListener("click", () => perform(button.dataset.action));
}
for (const input of [payer, payee]) input.addEventListener("change", () => { showAccounts([]); updateActions(); });
form.elements.currency.addEventListener("input", updateActions);
collectionName.addEventListener("change", updateActions);
bothDirections.addEventListener("change", updateActions);
swap.addEventListener("click", () => {
  [payer.value, payee.value] = [payee.value, payer.value];
  [payerPhone.value, payeePhone.value] = [payeePhone.value, payerPhone.value];
  showAccounts([]);
  updateActions();
});
confirmTransfer.addEventListener("click", () => perform("confirm"));
transferStatus.addEventListener("click", () => perform("transfer-status"));
downloadLog.addEventListener("click", () => {
  const json = JSON.stringify({ run, trace, oracleLog: setupLog.hidden ? undefined : setupLog.textContent }, null, 2);
  const url = URL.createObjectURL(new Blob([json], { type: "application/json" }));
  const link = document.createElement("a");
  link.href = url;
  link.download = `rasul-dfsp-test-${run?.id || new Date().toISOString().slice(0, 10)}.json`;
  link.click();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
});

async function loadTestHistory() {
  const help = document.querySelector("#test-history-help");
  const table = document.querySelector("#test-history");
  const rows = document.querySelector("#test-history-rows");
  try {
    const history = await api(`${endpoint}/runs`);
    rows.replaceChildren();
    for (const saved of history) {
      const row = rows.insertRow();
      for (const value of [`${saved.payer} → ${saved.payee}`, `${saved.amount} ${saved.currency}`, saved.status,
        new Date(saved.updatedAt).toLocaleString()]) {
        row.insertCell().textContent = value;
      }
      const view = document.createElement("button");
      view.type = "button";
      view.className = "secondary small";
      view.textContent = saved.id;
      view.addEventListener("click", () => {
        if (busy) return;
        showRun(saved);
        setStatus("Opened saved test run.");
        document.querySelector("#test-run-title").scrollIntoView({ block: "start" });
      });
      row.insertCell().append(view);
    }
    table.hidden = !history.length;
    help.hidden = history.length > 0;
    help.textContent = "No test runs have been saved yet.";
  } catch (error) {
    help.hidden = false;
    help.textContent = error.message;
  }
}

async function loadSimulators() {
  const help = document.querySelector("#pair-help");
  try {
    const { adapters, toolkitURL } = await api(endpoint);
    for (const select of [payer, payee]) {
      select.replaceChildren(new Option("Select a simulator", ""));
      for (const adapter of adapters || []) {
        const active = adapter.desired > 0 && adapter.ready === adapter.desired;
        const option = new Option(active ? adapter.dfsp : `${adapter.dfsp} (unavailable)`, adapter.dfsp);
        option.disabled = !active;
        select.add(option);
      }
    }
    const available = [...payer.options].filter(option => option.value && !option.disabled);
    ready = available.length >= 2;
    if (ready) {
      payer.value = available[0].value;
      payee.value = available[1].value;
      help.textContent = "The test follows the direction selected above. Reverse it to test the other payer.";
    } else help.textContent = "Deploy and connect two ready sandbox simulators to start testing.";
    if (toolkitURL) {
      const toolkit = document.querySelector("#ttk-link");
      toolkit.href = toolkitURL;
      toolkit.hidden = false;
    }
  } catch (error) { help.textContent = error.message; }
  finally { updateActions(); }
}

try { if (sessionStorage.getItem(historyKey)) showRun(JSON.parse(sessionStorage.getItem(historyKey))); } catch {}
updateActions();
loadSimulators();
loadTestHistory();
