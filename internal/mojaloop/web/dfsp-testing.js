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
const preset = document.querySelector("#test-preset");
const runPreset = document.querySelector("#run-api-test");
const paymentFlow = document.querySelector("#run-payment-flow");
const unknownPhone = document.querySelector("#unknown-phone");
const mtnOrange = document.querySelector("#mtn-orange");
const orangeMtn = document.querySelector("#orange-mtn");
const historyKey = "rasul-latest-dfsp-test";
let busy = false;
let ready = false;
let run = null;
let features = null;
const trace = [];

const catalog = {
  "adapter-health": ["Connectivity", "Adapter health", "Checks whether both participants’ SDK Scheme Adapters respond.",
    "Both DFSP adapters", "GET /", "Each adapter returns HTTP 200."],
  "callbacks": ["Connectivity", "Hub callback registration", "Checks where the Hub sends party, quote, and transfer callbacks for each DFSP.",
    "Central Ledger Admin", "GET /participants/{id}/endpoints", "Both DFSPs have the expected sandbox callback addresses."],
  "accounts": ["Ledger and settlement", "Ledger accounts and debit cap", "Reads the settlement and position accounts and net debit cap for each DFSP.",
    "Central Ledger Admin", "GET /participants/{id}/accounts and /limits", "Each DFSP has active accounts and a debit cap in the selected currency."],
  "settlement-windows": ["Ledger and settlement", "Settlement windows", "Lists settlement windows for the selected currency.",
    "Central Settlement", "GET /v2/settlementWindows?currency={currency}", "The service returns a list of windows."],
  "lookup": ["Party discovery", "Find the payee", "Looks up the test MSISDN through the Hub to identify the receiving DFSP.",
    "Payer adapter → Account Lookup Service", "GET /parties/MSISDN/{payeeNumber}", "The returned MSISDN and DFSP match your selection."],
  "unknown-party": ["Party discovery", "Reject an unknown payee", "Looks up a reserved test number that should have no registered owner.",
    "Payer adapter → Account Lookup Service", "GET /parties/MSISDN/{unknownNumber}", "Mojaloop returns Party not found (3204)."],
  "quote": ["Quotes and transfers", "Request a quote", "Resolves the payee and obtains a price for the selected amount.",
    "Payer adapter → Hub and payee adapter", "POST /transfers, then PUT /transfers/{id} if party acceptance is required",
    "The adapter returns a quote for review without moving funds."],
  "confirm": ["Quotes and transfers", "Submit the reviewed transfer", "Accepts the saved quote and submits the payment after confirmation.",
    "Payer adapter → Hub and payee adapter", "PUT /transfers/{id}", "The payee fulfils the transfer and the result is COMMITTED."],
  "transfer-status": ["Quotes and transfers", "Read transfer status", "Checks the current state of an existing sandbox transfer.",
    "Payer adapter", "GET /transfers/{id}", "The adapter returns the recorded state for this transfer ID."],
  "bulk-quote": ["Optional Hub APIs", "Request a bulk quote", "Requests prices for two test payments in one batch.",
    "Payer adapter → Bulk API adapter", "POST /bulkQuotes", "Both quote results return with their original quote IDs."],
  "request-to-pay": ["Optional Hub APIs", "Request to pay", "The payee asks the payer to make a payment. This test checks the payer’s response.",
    "Payee adapter → Transaction Requests Service", "POST /requestToPay, then PUT /requestToPay/{id} if party acceptance is required",
    "The payer returns a RECEIVED, PENDING, or ACCEPTED callback."]
};

const optionalTests = {
  "settlement-windows": "Central Settlement",
  "bulk-quote": "the Bulk API adapter",
  "request-to-pay": "the Transaction Requests service"
};

const groups = new Map();
for (const [id, [group, label]] of Object.entries(catalog)) {
  if (!groups.has(group)) {
    const options = document.createElement("optgroup");
    options.label = group;
    groups.set(group, options);
    preset.append(options);
  }
  groups.get(group).append(new Option(label, id));
}

function prefilledBody(action) {
  const from = { idType: "MSISDN", idValue: payerPhone.value, fspId: payer.value || "<payer DFSP>" };
  const to = { idType: "MSISDN", idValue: payeePhone.value };
  const money = { amountType: "SEND", amount: form.elements.amount.value, currency: form.elements.currency.value.trim().toUpperCase() };
  switch (action) {
    case "quote":
      return { from, to, ...money, transactionType: "TRANSFER", initiatorType: "CONSUMER",
        homeTransactionId: "<generated UUID>", note: "AMDTK DFSP sandbox transfer" };
    case "confirm":
      return { acceptQuote: true };
    case "bulk-quote":
      return { homeTransactionId: "<generated UUID>", from,
        individualQuotes: [1, 2].map(n => ({ quoteId: `<generated UUID ${n}>`, to: { ...to, fspId: payee.value || "<payee DFSP>" },
          ...money, transactionType: "TRANSFER" })) };
    case "request-to-pay":
      return { homeTransactionId: "<generated UUID>", from: { ...to, fspId: payee.value || "<payee DFSP>" },
        to: { idType: "MSISDN", idValue: payerPhone.value }, ...money, scenario: "PAYMENT", initiator: "PAYEE", initiatorType: "CONSUMER" };
    default:
      return null;
  }
}

function updatePreset(pair) {
  const action = preset.value;
  const [, title, description, target, path, expected] = catalog[action];
  const id = ["confirm", "transfer-status"].includes(action) ? (run?.id || "{id}") : "{id}";
  document.querySelector("#preset-title").textContent = title;
  document.querySelector("#preset-description").textContent = description;
  document.querySelector("#preset-target").textContent = target;
  document.querySelector("#preset-path").textContent = path
    .replace("{payeeNumber}", payeePhone.value).replace("{unknownNumber}", unknownPhone.value)
    .replace("{currency}", form.elements.currency.value.trim().toUpperCase()).replace("{id}", id);
  document.querySelector("#preset-expected").textContent = expected;
  const body = prefilledBody(action);
  document.querySelector("#preset-request-details").hidden = !body;
  document.querySelector("#preset-request").textContent = body ? JSON.stringify(body, null, 2) : "";
  document.querySelector("#unknown-party-fields").hidden = action !== "unknown-party";
  let unavailable = "";
  if (optionalTests[action] && !features?.[action]) {
    unavailable = features ? `This test requires ${optionalTests[action]} on the Hub.` : "Hub service availability could not be verified.";
  } else if (action === "confirm" && run?.status !== "QUOTED") {
    unavailable = "Request a quote before submitting this test.";
  } else if (action === "transfer-status" && (!run || ["QUOTED", "EXPIRED"].includes(run.status))) {
    unavailable = "Submit or open a previously submitted test transfer.";
  } else if (!["settlement-windows", "confirm", "transfer-status"].includes(action) && !pair) {
    unavailable = "Select two different ready sandbox simulators.";
  }
  document.querySelector("#preset-availability").textContent = unavailable;
  runPreset.disabled = busy || Boolean(unavailable);
  paymentFlow.disabled = busy || !pair;
  unknownPhone.disabled = busy;
  preset.disabled = busy;
}

async function api(path, body) {
  const options = { headers: { Accept: "application/json" } };
  if (body) {
    options.method = "POST";
    options.headers["Content-Type"] = "application/json";
    options.body = JSON.stringify(body);
  }
  const response = await fetch(path, options);
  if (!response.headers.get("content-type")?.includes("json")) {
    throw new Error(`AMDTK returned HTTP ${response.status}. Check your dashboard sign-in and connection.`);
  }
  const result = await response.json();
  if (!response.ok) throw new Error(result.error || `AMDTK returned HTTP ${response.status}.`);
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
  updatePreset(pair);
  const hasKnownPair = ["mtn", "orange"].every(id => [...payer.options].some(option => option.value === id && !option.disabled));
  mtnOrange.disabled = orangeMtn.disabled = busy || !hasKnownPair;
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
    if (run.fee) fields.push(["Payee DFSP fee", `${run.fee.amount} ${run.fee.currency}`]);
    if (run.receive) fields.push(["Payee receives", `${run.receive.amount} ${run.receive.currency}`]);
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
  const hasAmount = ["quote", "payment-flow", "bulk-quote", "request-to-pay"].includes(action);
  if (!["confirm", "transfer-status"].includes(action) && !form.elements.currency.reportValidity()) return;
  if ((["prepare", "lookup"].includes(action) || hasAmount) && !(payerPhone.reportValidity() && payeePhone.reportValidity())) return;
  if (hasAmount && !form.elements.amount.reportValidity()) return;
  if (action === "unknown-party") {
    if (!unknownPhone.reportValidity()) return;
    if ([payload.payerPhone, payload.payeePhone].includes(unknownPhone.value)) {
      setStatus("Choose an unregistered number different from both participant test numbers.", "failed");
      return;
    }
    payload.unknownPhone = unknownPhone.value;
  }
  payload.action = action;
  payload.currency = payload.currency.trim().toUpperCase();
  if (["install-oracle", "prepare", "fund", "confirm", "request-to-pay"].includes(action)) {
    const prompts = {
      "install-oracle": `Set up a private sandbox MSISDN oracle for ${payload.currency}?`,
      prepare: `Register ${payload.payerPhone} for ${payload.payer} and ${payload.payeePhone} for ${payload.payee}?`,
      fund: `Prepare sandbox liquidity and debit cap of at least ${document.querySelector("#funding").value} ${payload.currency} for ${payload.payer}?`,
      confirm: run && `Confirm the ${run.amount} ${run.currency} sandbox test transfer from ${run.payer} to ${run.payee}?`,
      "request-to-pay": `Send a sandbox payment request from ${payload.payee} to ${payload.payer}?`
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
      const message = result.error || result.message;
      setStatus(result.correlationId ? `${message} Reference ${result.correlationId}` : message, result.error ? "failed" : "succeeded");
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
});
for (const button of actions) {
  if (button.type !== "submit") button.addEventListener("click", () => perform(button.dataset.action));
}
for (const input of [payer, payee]) input.addEventListener("change", () => { showAccounts([]); updateActions(); });
form.addEventListener("input", updateActions);
preset.addEventListener("change", updateActions);
unknownPhone.addEventListener("input", updateActions);
runPreset.addEventListener("click", () => perform(preset.value));
paymentFlow.addEventListener("click", () => perform("payment-flow"));
collectionName.addEventListener("change", updateActions);
bothDirections.addEventListener("change", updateActions);
swap.addEventListener("click", () => {
  [payer.value, payee.value] = [payee.value, payer.value];
  [payerPhone.value, payeePhone.value] = [payeePhone.value, payerPhone.value];
  showAccounts([]);
  updateActions();
});
function selectDirection(from, to) {
  payer.value = from;
  payee.value = to;
  payerPhone.value = from === "mtn" ? "12025550141" : "12025550142";
  payeePhone.value = to === "mtn" ? "12025550141" : "12025550142";
  showAccounts([]);
  updateActions();
}
mtnOrange.addEventListener("click", () => selectDirection("mtn", "orange"));
orangeMtn.addEventListener("click", () => selectDirection("orange", "mtn"));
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
    const inventory = await api(endpoint);
    const { adapters, toolkitURL } = inventory;
    features = inventory.features;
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
      if (["mtn", "orange"].every(id => available.some(option => option.value === id))) selectDirection("mtn", "orange");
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
