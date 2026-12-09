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
