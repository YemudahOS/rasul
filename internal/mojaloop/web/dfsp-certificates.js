{
  const form = document.querySelector("#dfsp-certificates");
  const dfsp = form.querySelector("#certificate-dfsp");
  const mode = form.querySelector("#certificate-mode");
  const mcmToken = form.querySelector("#certificate-mcm-token");
  const issuer = form.querySelector("#certificate-issuer");
  const vaultToken = form.querySelector("#certificate-vault-token");
  const simulatorConfirmed = form.querySelector("#certificate-confirm-simulator");
  const caConfirmed = form.querySelector("#certificate-confirm-ca");
  const realIssuer = form.querySelector("#certificate-real-issuer");
  const commonName = form.querySelector("#certificate-common-name");
  const downloadVaultCA = form.querySelector("#certificate-download-vault-ca");
  const downloads = form.querySelector("#certificate-download-pems");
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
    const useRealVault = real && realIssuer.value === "vault";
    form.querySelector("#certificate-simulator").hidden = !simulator;
    form.querySelector("#certificate-real").hidden = !real;
    form.querySelector("#certificate-real-vault").hidden = !useRealVault;
    form.querySelector("#certificate-real-upload").hidden = !real || useRealVault;
    form.querySelector("#certificate-common-name-field").hidden = Boolean(enrollment?.csrCommonName);
    downloadVaultCA.disabled = blocked || !enrollment?.vaultConfigured;
    downloads.hidden = !enrollment?.ready;
    for (const button of downloads.querySelectorAll("[data-pem]")) {
      button.disabled = blocked || !enrollment?.[button.dataset.pem];
      button.hidden = !enrollment?.[button.dataset.pem];
    }
    form.querySelector("#certificate-vault-credentials").hidden = !useVault || Boolean(enrollment?.sandboxID);
    dfsp.disabled = blocked || dfsp.options.length < 2;
    refresh.disabled = blocked;
    createCSR.hidden = !real;
    createCSR.disabled = blocked || !enrollment || Boolean(enrollment.enrollment);
    downloadCSR.hidden = !real;
    downloadCSR.disabled = blocked || !enrollment?.csr;
    onboard.hidden = !real;
    onboard.disabled = blocked || !enrollment?.ready;
    setupSimulator.hidden = !simulator;
    const currency = dfsp.selectedOptions[0]?.dataset.currency || "";
    onboard.disabled = onboard.disabled || (real && !/^[A-Z]{3}$/.test(currency));
    const readyToSetup = /^[A-Z]{3}$/.test(currency) && Boolean(enrollment) &&
      (Boolean(enrollment.sandboxID) || (!enrollment.ready && (!useVault || Boolean(vaultToken.value.trim()))));
    setupSimulator.disabled = blocked || !simulator || !simulatorConfirmed.checked || !readyToSetup;
    setupHelp.textContent = enrollment?.ready && !enrollment.sandboxID ?
      "The existing certificate was issued for a different enrollment path." :
      currency ? `Set up its certificate and ${currency} ledger accounts, deploy the simulator, and connect Hub callbacks.` :
      "Set this DFSP’s currency in Connection Manager to continue.";
    submit.hidden = !real;
    submit.textContent = useRealVault ? "Sign and validate with Vault" : "Upload and validate certificate";
    const readyToSignReal = useRealVault && caConfirmed.checked && enrollment?.vaultConfigured &&
      (enrollment.csrCommonName || commonName.value.trim());
    const readyToUpload = real && !useRealVault && caConfirmed.checked && leaf.files.length &&
      (root.files.length || (enrollment?.caRegistered && !chain.files.length));
    submit.disabled = blocked || !real || !enrollment || enrollment.ready ||
      !(enrollment.csr && (readyToSignReal || readyToUpload));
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
  window.addEventListener("rasul:select-simulator", event => {
    const choice = [...dfsp.options].find(option => option.value.toLowerCase() === event.detail);
    if (choice) {
      dfsp.value = choice.value;
      dfsp.dispatchEvent(new Event("change"));
      mode.value = "sign";
      updateButtons();
    }
    dfsp.focus({ preventScroll: true });
  });
  refresh.addEventListener("click", loadDFSPs);
  dfsp.addEventListener("change", () => {
    mode.value = "";
    vaultToken.value = "";
    simulatorConfirmed.checked = false;
    caConfirmed.checked = false;
    commonName.value = "";
    for (const input of [leaf, root, chain]) input.value = "";
    loadStatus();
  });
  form.addEventListener("input", updateButtons);
  form.addEventListener("change", updateButtons);
  issuer.addEventListener("change", () => { vaultToken.value = ""; });
  realIssuer.addEventListener("change", () => { caConfirmed.checked = false; updateButtons(); });
  createCSR.addEventListener("click", () => runCertificateAction("csr"));
  function download(content, filename, type = "application/x-pem-file") {
    const url = URL.createObjectURL(new Blob([content], { type }));
    const link = document.createElement("a");
    link.href = url;
    link.download = filename;
    link.click();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
  }
  downloadCSR.addEventListener("click", () => download(enrollment.csr, `${dfsp.value}.csr`, "application/pkcs10"));
  downloadVaultCA.addEventListener("click", async () => {
    try {
      const ca = await read("vault-ca");
      const pem = [ca.intermediateChain, ca.rootCertificate].filter(Boolean).map(value => value.trim()).join("\n");
      download(pem + "\n", "hub-vault-trust-chain.pem");
    } catch (error) {
      status.textContent = error.message;
    }
  });
  const filenames = { certificate: "client-certificate", rootCertificate: "root-ca", intermediateChain: "intermediate-chain" };
  for (const button of downloads.querySelectorAll("[data-pem]")) {
    const field = button.dataset.pem;
    button.addEventListener("click", () => download(enrollment[field], `${dfsp.value}-${filenames[field]}.pem`));
  }
  onboard.addEventListener("click", () => {
    const currency = dfsp.selectedOptions[0]?.dataset.currency;
    if (window.confirm(`Onboard ${dfsp.value} in ${currency}? AMDTK will publish its certificates and register its Hub ledger accounts with zero opening position and zero debit cap.`)) {
      runCertificateAction("onboard-real", { confirmed: true, currency });
    }
  });
  setupSimulator.addEventListener("click", () => {
    const currency = dfsp.selectedOptions[0]?.dataset.currency;
    if (window.confirm(`Set up ${dfsp.value} as a sandbox simulator in ${currency}? New ledger accounts start with zero position and zero debit cap.`)) {
      const token = issuer.value === "vault" ? vaultToken.value.trim() : "";
      vaultToken.value = "";
      runCertificateAction("setup-simulator", { confirmed: true, currency, issuer: issuer.value, vaultToken: token });
    }
  });
  form.addEventListener("submit", async event => {
    event.preventDefault();
    if (submit.disabled) return;
    if (realIssuer.value === "vault") {
      await runCertificateAction("sign-real", {
        commonName: enrollment.csrCommonName ? "" : commonName.value.trim().toLowerCase(),
        confirmed: caConfirmed.checked
      });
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
