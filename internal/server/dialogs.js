document.addEventListener("click", (event) => {
  const trigger = event.target.closest("[data-dialog]");
  if (!trigger) return;
  const dialog = document.getElementById(trigger.dataset.dialog);
  if (dialog instanceof HTMLDialogElement && !dialog.open) dialog.showModal();
});

document.querySelectorAll("dialog[data-reopen]").forEach((dialog) => dialog.showModal());

document.querySelectorAll("[data-nav-search]").forEach((input) => {
  const sidebar = input.closest("aside");
  input.addEventListener("input", () => {
    const query = input.value.trim().toLocaleLowerCase();
    sidebar.querySelectorAll("[data-nav-item]").forEach((item) => {
      item.hidden = !item.textContent.toLocaleLowerCase().includes(query);
    });
  });
});

document.querySelectorAll("[data-print-report]").forEach((button) => {
  button.addEventListener("click", () => window.print());
});

document.querySelectorAll("[data-request-template-preview]").forEach((preview) => {
  const form = preview.closest("form");
  const title = form.elements.namedItem("title");
  const description = form.elements.namedItem("description");
  const previewTitle = preview.querySelector("[data-request-preview-title]");
  const previewDescription = preview.querySelector("[data-request-preview-description]");
  const sample = {
    site: "Example Site",
    source_branch: "maintenance/review",
    target_branch: "main",
    approved_commit: "a".repeat(40),
    target_commit: "b".repeat(40),
  };
  const render = (text) => text.replace(
    /\{(site|source_branch|target_branch|approved_commit|target_commit)\}/g,
    (placeholder, key) => sample[key],
  );
  const update = () => {
    previewTitle.textContent = render(title.value);
    previewDescription.textContent = render(description.value);
  };
  form.addEventListener("input", update);
  update();
  preview.hidden = false;
});

document.querySelectorAll("[data-run-status-url]").forEach((panel) => {
  const state = panel.querySelector("[data-run-state]");
  const stage = panel.querySelector("[data-run-stage]");
  const stageLabel = panel.querySelector("[data-run-stage-label]");
  const outcome = panel.querySelector("[data-run-outcome]");
  const outcomeLabel = panel.querySelector("[data-run-outcome-label]");
  const message = panel.querySelector("[data-run-status-message]");
  let timer;
  let loading = false;
  let stopped = false;
  const updateStatus = (run) => {
    const label = run?.state || "No maintenance runs recorded";
    if (state.textContent !== label) state.textContent = label;
    state.dataset.state = run?.state || "";
    stage.textContent = run?.stage || "";
    stage.hidden = stageLabel.hidden = !run?.stage;
    outcome.textContent = run?.outcome || "";
    outcome.hidden = outcomeLabel.hidden = !run?.outcome;
  };
  const showMessage = (text) => {
    if (message.textContent !== text) message.textContent = text;
    message.hidden = !text;
  };
  const refresh = async () => {
    if (document.hidden || loading || stopped) return;
    loading = true;
    try {
      const response = await fetch(panel.dataset.runStatusUrl, { cache: "no-store", credentials: "same-origin" });
      if (response.status === 401 || response.status === 404) {
        stopped = true;
        updateStatus({ state: "Unavailable" });
        showMessage(response.status === 401 ? "Sign in to refresh status." : "This site’s status is no longer available.");
      } else if (response.ok) {
        updateStatus(await response.json());
        showMessage("");
      } else {
        showMessage("Could not refresh status.");
      }
    } catch {
      showMessage("Could not refresh status.");
    } finally {
      loading = false;
      if (!document.hidden && !stopped) timer = window.setTimeout(refresh, 5000);
    }
  };
  document.addEventListener("visibilitychange", () => {
    window.clearTimeout(timer);
    if (!document.hidden) void refresh();
  });
  if (!document.hidden) timer = window.setTimeout(refresh, 5000);
});
