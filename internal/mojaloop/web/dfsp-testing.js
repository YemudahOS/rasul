const endpoint = "/api/dfsp-testing";
const form = document.querySelector("#test-form");
const payer = form.elements.payer;
const payee = form.elements.payee;
const payerPhone = form.elements.payerPhone;
const payeePhone = form.elements.payeePhone;
const collectionName = document.querySelector("#collection-name");
const customCollectionName = document.querySelector("#custom-collection-name");
const ttkForm = document.querySelector("#ttk-form");
const ttkDownload = document.querySelector("#ttk-download");
const templateHelp = {
  "party-lookup": "GET /parties checks which DFSP owns the recipient's test number.",
  quote: "Looks up the recipient, then POST /quotes checks the quote callback.",
  transfer: "Looks up the recipient, requests a quote, then POST /transfers checks for COMMITTED. Fund the Toolkit sender before running."
};
const swap = document.querySelector("#swap");
const mtnOrange = document.querySelector("#mtn-orange");
const orangeMtn = document.querySelector("#orange-mtn");
const status = document.querySelector("#test-status");
const setupLog = document.querySelector("#setup-log");
const actions = document.querySelectorAll("[data-action]");
let busy = false;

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
  const pair = payer.value && payee.value && payer.value !== payee.value;
  const available = [...payer.options].filter(option => option.value && !option.disabled);
  const hasKnownPair = ["mtn", "orange"].every(id => available.some(option => option.value === id));
  for (const action of actions) action.disabled = busy || !pair;
  for (const input of form.querySelectorAll("input, select")) input.disabled = busy;
  swap.disabled = busy || !pair;
  mtnOrange.disabled = orangeMtn.disabled = busy || !hasKnownPair;
}

function formValues() {
  const values = Object.fromEntries(new FormData(form));
  values.currency = values.currency.trim().toUpperCase();
  return values;
}

async function watchOracle() {
  for (;;) {
    const operation = await api("/api/operation");
    if (operation.component !== "dfsp-testing-oracle") throw new Error("The Oracle operation log is unavailable.");
    setupLog.hidden = false;
    setupLog.textContent = operation.log || operation.message;
    setStatus(operation.message, operation.state);
    if (operation.state !== "running") return;
    await new Promise(resolve => setTimeout(resolve, 2000));
  }
}

async function prepareSandbox(action) {
  if (busy || !form.elements.currency.reportValidity()) return;
  if (action === "prepare" && !(payerPhone.reportValidity() && payeePhone.reportValidity())) return;
  const values = formValues();
  const funding = document.querySelector("#funding").value.trim();
  const messages = {
    "install-oracle": `Set up a private sandbox MSISDN oracle for ${values.currency}?`,
    prepare: `Register ${values.payerPhone} for ${values.payer} and ${values.payeePhone} for ${values.payee}?`,
    fund: `Prepare sandbox liquidity and debit cap of at least ${funding} ${values.currency} for ${values.payer}?`
  };
  if (!window.confirm(messages[action])) return;
  if (action === "fund") values.amount = funding;
  busy = true;
  updateActions();
  setupLog.hidden = true;
  setStatus("Preparing sandbox test data…");
  try {
    const result = await api(endpoint, { ...values, action, confirmed: true });
    if (action === "install-oracle") await watchOracle();
    else setStatus(result.error || result.message, result.error ? "failed" : "succeeded");
  } catch (error) {
    setStatus(error.message, "failed");
  } finally {
    busy = false;
    updateActions();
  }
}

function updateCollectionForm() {
  const { template, payer, payee } = ttkForm.elements;
  const payment = template.value !== "party-lookup";
  const transfer = template.value === "transfer";
  document.querySelector("#ttk-template-help").textContent = templateHelp[template.value];
  document.querySelector("#ttk-payment-fields").hidden = !payment;
  document.querySelector("#ttk-quote-origin").hidden = !payment;
  document.querySelector("#ttk-transfer-origin").hidden = !transfer;
  for (const field of ["payerPhone", "currency", "amount", "quoteURL"]) ttkForm.elements[field].disabled = !payment;
  ttkForm.elements.transferURL.disabled = !transfer;
  const custom = collectionName.value === "custom";
  document.querySelector("#custom-collection").hidden = !custom;
  customCollectionName.disabled = !custom;
  collectionName.options[0].text = payer.value.trim() && payee.value.trim() ?
    `${payer.value.trim()}-${payee.value.trim()}-${template.value}` : "Use the suggested name";
}

let exporting = false;
async function downloadTTKCollection(event) {
  event.preventDefault();
  if (exporting) return;
  const message = document.querySelector("#ttk-export-status");
  const values = Object.fromEntries(new FormData(ttkForm));
  for (const key of Object.keys(values)) values[key] = values[key].trim();
  if (values.currency) values.currency = values.currency.toUpperCase();
  exporting = true;
  ttkDownload.disabled = true;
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
    exporting = false;
    ttkDownload.disabled = false;
  }
}

ttkForm.addEventListener("submit", downloadTTKCollection);
ttkForm.addEventListener("input", updateCollectionForm);
ttkForm.addEventListener("change", updateCollectionForm);
updateCollectionForm();

form.addEventListener("submit", event => event.preventDefault());
for (const button of actions) button.addEventListener("click", () => prepareSandbox(button.dataset.action));
form.addEventListener("change", updateActions);
swap.addEventListener("click", () => {
  [payer.value, payee.value] = [payee.value, payer.value];
  [payerPhone.value, payeePhone.value] = [payeePhone.value, payerPhone.value];
  updateActions();
});
function selectDirection(from, to) {
  payer.value = from;
  payee.value = to;
  payerPhone.value = from === "mtn" ? "12025550141" : "12025550142";
  payeePhone.value = to === "mtn" ? "12025550141" : "12025550142";
  updateActions();
}
mtnOrange.addEventListener("click", () => selectDirection("mtn", "orange"));
orangeMtn.addEventListener("click", () => selectDirection("orange", "mtn"));

async function loadSimulators() {
  const help = document.querySelector("#pair-help");
  try {
    const { adapters, toolkitURL, serviceURLs } = await api(endpoint);
    for (const [field, address] of Object.entries(serviceURLs || {})) ttkForm.elements[field].placeholder = address;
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
    const recipient = ttkForm.elements.payee;
    const recipients = document.querySelector("#ttk-recipients");
    for (const option of available) recipients.append(new Option(option.value, option.value));
    if (!recipient.value && available.some(option => option.value === "orange")) {
      recipient.value = "orange";
      ttkForm.elements.payeePhone.value ||= "12025550142";
    }
    updateCollectionForm();
    if (available.length >= 2) {
      payer.value = available[0].value;
      payee.value = available[1].value;
      if (["mtn", "orange"].every(id => available.some(option => option.value === id))) selectDirection("mtn", "orange");
      help.textContent = "Choose the simulators and test numbers to provision.";
    } else help.textContent = "Deploy and connect two ready sandbox simulators to use these setup actions.";
    if (toolkitURL) {
      const toolkit = document.querySelector("#ttk-link");
      toolkit.href = toolkitURL;
      toolkit.hidden = false;
    }
  } catch (error) {
    help.textContent = error.message;
  } finally {
    updateActions();
  }
}

updateActions();
loadSimulators();
