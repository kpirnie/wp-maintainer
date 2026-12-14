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
