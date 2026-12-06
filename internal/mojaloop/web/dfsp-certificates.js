{
  const form = document.querySelector("#dfsp-certificates");
  const dfsp = form.querySelector("#certificate-dfsp");
  const mode = form.querySelector("#certificate-mode");
  const mcmToken = form.querySelector("#certificate-mcm-token");
  const issuer = form.querySelector("#certificate-issuer");
  const vaultToken = form.querySelector("#certificate-vault-token");
  const simulatorConfirmed = form.querySelector("#certificate-confirm-simulator");
  const caConfirmed = form.querySelector("#certificate-confirm-ca");
  const leaf = form.querySelector("#certificate-leaf-file");
  const root = form.querySelector("#certificate-root-file");
  const chain = form.querySelector("#certificate-chain-file");
  const refresh = form.querySelector("#certificate-refresh");
  const createCSR = form.querySelector("#certificate-create-csr");
  const downloadCSR = form.querySelector("#certificate-download-csr");
  const submit = form.querySelector("#certificate-apply");
  const onboard = form.querySelector("#certificate-onboard");
  const setupSimulator = form.querySelector("#certificate-setup-simulator");
  const setupHelp = form.querySelector("#certificate-setup-help");
  const status = form.querySelector("#certificate-status");
  const endpoint = "/api/dfsps/certificates";
  let loading = false;
  let enrollment;

  function updateButtons() {
    const blocked = loading || running;
    const simulator = mode.value === "sign";
    const real = mode.value === "upload";
    const useVault = issuer.value === "vault";
    form.querySelector("#certificate-simulator").hidden = !simulator;
    form.querySelector("#certificate-real").hidden = !real;
    form.querySelector("#certificate-vault-credentials").hidden = !useVault;
    dfsp.disabled = blocked || dfsp.options.length < 2;
    refresh.disabled = blocked;
    createCSR.disabled = blocked || !enrollment || Boolean(enrollment.enrollment);
    downloadCSR.disabled = blocked || !enrollment?.csr;
    onboard.disabled = blocked || !enrollment?.ready;
    setupSimulator.hidden = !simulator;
    const currency = dfsp.selectedOptions[0]?.dataset.currency || "";
    const readyToSetup = Boolean(enrollment?.sandboxID) && /^[A-Z]{3}$/.test(currency);
    setupSimulator.disabled = blocked || !simulator || !simulatorConfirmed.checked || !readyToSetup;
    setupHelp.textContent = readyToSetup ?
      `Prepare ${enrollment.sandboxID} in ${currency}, deploy its adapter and simulator, and connect Hub callbacks.` :
      "Sign and validate the simulator certificate and set its currency in Connection Manager to enable setup.";
    submit.hidden = !mode.value;
    submit.textContent = simulator ? "Sign simulator certificate" : "Upload and validate certificate";
    const readyToSign = simulator && simulatorConfirmed.checked && (!useVault || vaultToken.value.trim());
    const readyToUpload = real && caConfirmed.checked && leaf.files.length && (root.files.length || (enrollment?.caRegistered && !chain.files.length));
    submit.disabled = blocked || !enrollment || enrollment.ready || (!readyToSign && !(enrollment.csr && readyToUpload));
  }

  function read(action) {
    return request(endpoint, {
      method: "POST", headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ action, dfsp: dfsp.value, mcmToken: mcmToken.value.trim() })
    });
  }

  async function loadStatus() {
    enrollment = undefined;
    if (!dfsp.value) {
      status.textContent = "Select a DFSP to check its certificate status.";
      updateButtons();
      return;
    }
    loading = true;
    status.textContent = "Checking the current outbound enrollment…";
    updateButtons();
    try {
      enrollment = await read("status");
      const stages = [enrollment.caRegistered ? "CA registered" : "CA missing"];
      stages.push(enrollment.ready ? "Certificate validated" : enrollment.state === "CERT_SIGNED" ? "Certificate needs validation" : enrollment.csr ? "CSR awaiting signature" : "CSR missing");
      if (enrollment.ledger) stages.push(enrollment.ledger);
      status.textContent = stages.join(" · ");
    } catch (error) {
      status.textContent = error.message;
    } finally {
      loading = false;
      updateButtons();
    }
  }

  async function loadDFSPs() {
    const selected = dfsp.value;
    enrollment = undefined;
    loading = true;
    status.textContent = "Loading DFSPs from Connection Manager…";
    updateButtons();
    try {
      const rows = await read("list");
      dfsp.replaceChildren(new Option("Select a DFSP", ""));
      for (const { id, name, monetaryZoneId } of rows) {
        const option = new Option(name && name !== id ? `${id} · ${name}` : id, id);
        option.dataset.currency = monetaryZoneId || "";
        dfsp.add(option);
      }
      if (rows.some(row => row.id === selected)) dfsp.value = selected;
      if (dfsp.value) await loadStatus();
      else status.textContent = rows.length ? "Select a DFSP to check its certificate status." : "Create a DFSP in Connection Manager first.";
    } catch (error) {
      dfsp.replaceChildren(new Option("Select a DFSP", ""));
      status.textContent = error.message;
    } finally {
      loading = false;
      updateButtons();
    }
  }

  async function runCertificateAction(action, values = {}) {
    await submitOperation(endpoint, {
      action, dfsp: dfsp.value, enrollment: enrollment?.enrollment || "", mcmToken: mcmToken.value.trim(), ...values
    });
    await loadStatus();
  }

  window.addEventListener("rasul:busy", updateButtons);
  refresh.addEventListener("click", loadDFSPs);
  dfsp.addEventListener("change", () => {
    mode.value = "";
    vaultToken.value = "";
    simulatorConfirmed.checked = false;
    caConfirmed.checked = false;
    for (const input of [leaf, root, chain]) input.value = "";
    loadStatus();
  });
  form.addEventListener("input", updateButtons);
  form.addEventListener("change", updateButtons);
  issuer.addEventListener("change", () => { vaultToken.value = ""; });
  createCSR.addEventListener("click", () => runCertificateAction("csr"));
  downloadCSR.addEventListener("click", () => {
    const url = URL.createObjectURL(new Blob([enrollment.csr], { type: "application/pkcs10" }));
    const link = document.createElement("a");
    link.href = url;
    link.download = `${dfsp.value}.csr`;
    link.click();
    URL.revokeObjectURL(url);
  });
  onboard.addEventListener("click", () => {
    if (window.confirm(`Publish ${dfsp.value}'s certificate bundle and refresh the IP whitelist in Connection Manager?`)) {
      runCertificateAction("onboard", { confirmed: true });
    }
  });
  setupSimulator.addEventListener("click", () => {
    const currency = dfsp.selectedOptions[0]?.dataset.currency;
    if (window.confirm(`Set up ${enrollment.sandboxID} as a sandbox simulator in ${currency}? New ledger accounts start with zero position and zero debit cap.`)) {
      runCertificateAction("setup-simulator", { confirmed: true, currency });
    }
  });
  form.addEventListener("submit", async event => {
    event.preventDefault();
    if (submit.disabled) return;
    if (mode.value === "sign") {
      const token = issuer.value === "vault" ? vaultToken.value.trim() : "";
      vaultToken.value = "";
      await runCertificateAction("sign", { issuer: issuer.value, vaultToken: token, confirmed: simulatorConfirmed.checked });
    } else {
      const files = [leaf.files[0], root.files[0], chain.files[0]];
      if (files.reduce((total, file) => total + (file?.size || 0), 0) > 96 * 1024) {
        status.textContent = "Choose PEM files totaling 96 KiB or less.";
        return;
      }
      loading = true;
      updateButtons();
      try {
        const [certificate, rootCertificate, intermediateChain] = await Promise.all(files.map(file => file ? file.text() : ""));
        await runCertificateAction("upload", { certificate, rootCertificate, intermediateChain, confirmed: caConfirmed.checked });
      } catch (error) {
        status.textContent = error.message;
      } finally {
        loading = false;
        updateButtons();
      }
    }
  });

  loadDFSPs();
}
