// Show/hide password: the eye button inside a password field. It stays
// hidden without JavaScript.
document.querySelectorAll("[data-reveal-btn]").forEach((btn) => {
  const input = btn.parentElement.querySelector("input[data-secret]");
  btn.hidden = false;
  btn.addEventListener("click", () => {
    const show = input.type === "password";
    input.type = show ? "text" : "password";
    btn.setAttribute("aria-pressed", String(show));
    btn.setAttribute("aria-label", show ? btn.dataset.hide : btn.dataset.show);
    input.focus();
  });
  // Never submit or leave the page with the password visible in the field.
  input.form.addEventListener("submit", () => {
    input.type = "password";
    btn.setAttribute("aria-pressed", "false");
  });
});

// Authenticator code boxes: typing moves to the next box, Backspace on an
// empty box goes back, and a pasted or autofilled code fills them all.
document.querySelectorAll("[data-digits]").forEach((group) => {
  const boxes = [...group.querySelectorAll("input")];
  const fill = (from, text) => {
    const digits = text.replace(/\D/g, "").slice(0, boxes.length - from);
    [...digits].forEach((d, i) => { boxes[from + i].value = d; });
    const next = Math.min(from + digits.length, boxes.length - 1);
    boxes[next].focus();
  };
  boxes.forEach((box, i) => {
    box.addEventListener("input", () => {
      const text = box.value;
      if (text.replace(/\D/g, "").length > 1) { fill(i, text); return; }
      box.value = text.replace(/\D/g, "");
      if (box.value && i < boxes.length - 1) boxes[i + 1].focus();
    });
    box.addEventListener("keydown", (e) => {
      if (e.key === "Backspace" && !box.value && i > 0) { boxes[i - 1].value = ""; boxes[i - 1].focus(); e.preventDefault(); }
      if (e.key === "ArrowLeft" && i > 0) boxes[i - 1].focus();
      if (e.key === "ArrowRight" && i < boxes.length - 1) boxes[i + 1].focus();
    });
    box.addEventListener("paste", (e) => {
      e.preventDefault();
      fill(i, (e.clipboardData || window.clipboardData).getData("text"));
    });
    box.addEventListener("focus", () => box.select());
  });
});

// Toasts leave after 5 seconds.
document.querySelectorAll("[data-toast]").forEach((layer) => {
  setTimeout(() => layer.remove(), 5000);
  // Drop the toast from the address so a reload does not show it again.
  const url = new URL(location.href);
  url.searchParams.delete("toast");
  url.searchParams.delete("undo");
  history.replaceState(null, "", url);
});

// Desktop keyboard: N new transaction, / search, Esc close the form.
document.addEventListener("keydown", (e) => {
  if (e.ctrlKey || e.metaKey || e.altKey) return;
  const typing = e.target.closest("input, select, textarea, [contenteditable]");
  if (e.key === "Escape") {
    const close = document.querySelector("[data-close]");
    if (close) close.click();
    return;
  }
  if (typing) return;
  if (e.key === "n" || e.key === "N") {
    const add = document.querySelector("[data-add]");
    if (add) { e.preventDefault(); add.click(); }
  } else if (e.key === "/") {
    const search = document.querySelector("[data-search]");
    if (search) { e.preventDefault(); search.focus(); }
  }
});

// The entry form: type switch, templates, and the converted-amount preview.
document.querySelectorAll("form[data-txform]").forEach((form) => {
  const preview = JSON.parse(form.dataset.preview || "{}");
  const el = (name) => form.elements[name];
  const kind = () => form.querySelector("input[name=kind]:checked").value;
  const code = (select) => (select.selectedOptions[0] || {}).dataset?.code || "";
  let currencyTouched = false;

  const parse = (text, decimals) => {
    let t = text.trim().replace(/\s/g, "");
    if (!t) return NaN;
    const last = Math.max(t.lastIndexOf(","), t.lastIndexOf("."));
    let frac = "";
    if (last >= 0 && decimals > 0 && t.length - last - 1 >= 1 && t.length - last - 1 <= decimals) {
      frac = t.slice(last + 1);
      t = t.slice(0, last);
    }
    t = t.replace(/[.,]/g, "");
    return /^\d+$/.test(t + (frac || "0")) ? Number(t + "." + (frac || "0")) : NaN;
  };
  const format = (value, decimals) => {
    const [whole, frac] = value.toFixed(decimals).split(".");
    return whole.replace(/\B(?=(\d{3})+(?!\d))/g, ".") + (frac ? "," + frac : "");
  };

  const refresh = () => {
    const k = kind();
    form.querySelectorAll("[data-kinds]").forEach((node) => { node.hidden = !node.dataset.kinds.split(" ").includes(k); });
    // "Amount received" only matters when the two accounts use different currencies.
    const fx = form.querySelector("[data-fx]");
    if (fx && k === "transfer") fx.hidden = !code(el("to_account")) || code(el("to_account")) === code(el("account"));
    form.querySelectorAll("[data-title], [data-save], [data-label]").forEach((node) => { node.textContent = node.dataset[k]; });
    document.title = document.title.replace(/^[^·]*/, form.querySelector("[data-title]").dataset[k] + " ");
    if (!currencyTouched || k === "transfer") {
      const want = el("account").selectedOptions[0]?.dataset.currency;
      if (want) el("currency").value = want;
    }
    const out = form.querySelector("[data-converted]");
    const from = code(el("currency")), to = code(el("account"));
    const rates = preview.rates || {}, decimals = preview.decimals || {};
    const amount = parse(el("amount").value, decimals[from] ?? 0);
    if (k !== "transfer" && from && to && from !== to && rates[from] && rates[to] && amount > 0) {
      out.textContent = "≈ " + to + " " + format(amount * rates[from] / rates[to], decimals[to] ?? 0);
      out.hidden = false;
    } else {
      out.hidden = true;
    }
  };

  // Split with others: who owes what, worked out as you type.
  const split = form.querySelector("[data-split]");
  const refreshSplit = () => {
    if (!split) return;
    const on = el("split").checked && kind() === "expense";
    split.querySelector("[data-split-body]").hidden = !el("split").checked;
    const sum = form.querySelector("[data-split-sum]");
    sum.hidden = !on;
    const custom = form.querySelector("input[name=split_mode]:checked").value === "custom";
    const decimals = (preview.decimals || {})[preview.base] ?? 0;
    const total = parse(el("amount").value, decimals) || 0;
    const rows = [...split.querySelectorAll("[data-person]")];
    const named = rows.filter((row) => row.querySelector("input[name=person]").value.trim());
    let owed = 0;
    const each = named.length ? Math.floor(total / (named.length + 1) * 10 ** decimals) / 10 ** decimals : 0;
    rows.forEach((row) => {
      const name = row.querySelector("input[name=person]").value.trim();
      row.querySelector("[data-initial]").textContent = name ? name[0].toUpperCase() : "?";
      row.querySelector("[data-custom]").hidden = !custom;
      const out = row.querySelector("[data-each]");
      out.hidden = custom;
      out.textContent = name && total ? "$" + format(each, decimals) : "";
      if (name) owed += custom ? (parse(row.querySelector("input[name=share]").value, decimals) || 0) : each;
    });
    const mine = total - owed;
    split.querySelector("[data-mine]").textContent = total ? "$" + format(Math.max(mine, 0), decimals) : "";
    form.querySelector("[data-sum-mine]").textContent = "$" + format(Math.max(mine, 0), decimals);
    form.querySelector("[data-sum-owed]").textContent = "$" + format(owed, decimals);
    sum.classList.toggle("is-over", mine < 0);
  };
  if (split) {
    const list = split.querySelector("[data-people]");
    const blank = list.querySelector("[data-person]").cloneNode(true);
    blank.querySelectorAll("input").forEach((input) => { input.value = ""; });
    split.querySelector("[data-add-person]").addEventListener("click", () => {
      const row = blank.cloneNode(true);
      list.append(row);
      row.querySelector("input[name=person]").focus();
      refreshSplit();
    });
    list.addEventListener("click", (e) => {
      const remove = e.target.closest("[data-remove]");
      if (!remove) return;
      const row = remove.closest("[data-person]");
      if (list.querySelectorAll("[data-person]").length > 1) row.remove();
      else row.querySelectorAll("input").forEach((input) => { input.value = ""; });
      refreshSplit();
    });
    split.addEventListener("input", refreshSplit);
  }

  form.addEventListener("change", (e) => {
    if (e.target === el("currency")) currencyTouched = true;
    if (e.target === el("account")) currencyTouched = false;
    refresh();
    refreshSplit();
  });
  el("amount").addEventListener("input", () => { refresh(); refreshSplit(); });

  const chips = form.querySelector("[data-chips]");
  if (chips) {
    chips.hidden = false;
    chips.addEventListener("click", (e) => {
      const chip = e.target.closest("[data-template]");
      if (!chip) return;
      chips.querySelectorAll("[data-template]").forEach((c) => c.setAttribute("aria-pressed", c === chip ? "true" : "false"));
      form.querySelector(`input[name=kind][value=${chip.dataset.kind}]`).checked = true;
      el("account").value = chip.dataset.account;
      const other = { expense: "cat_expense", income: "cat_income", transfer: "to_account" }[chip.dataset.kind];
      el(other).value = chip.dataset.other;
      el("payee").value = chip.dataset.payee;
      el("template_id").value = chip.dataset.template;
      currencyTouched = false;
      refresh();
      el("amount").focus();
    });
  }
  refresh();
  refreshSplit();
});

// Repayment sheet: show which items the typed amount settles, oldest first.
document.querySelectorAll("form[data-payform]").forEach((form) => {
  const amount = form.elements.amount;
  if (!amount) return;
  const decimals = Number(form.dataset.decimals || 0);
  const scale = 10 ** decimals;
  const toMinor = (text) => {
    let t = text.trim().replace(/\s/g, "");
    const last = Math.max(t.lastIndexOf(","), t.lastIndexOf("."));
    let frac = "";
    if (last >= 0 && decimals > 0 && t.length - last - 1 <= decimals) { frac = t.slice(last + 1); t = t.slice(0, last); }
    t = t.replace(/[.,]/g, "");
    if (!/^\d+$/.test(t)) return 0;
    return Number(t) * scale + Number((frac + "0".repeat(decimals)).slice(0, decimals) || 0);
  };
  const show = (minor) => {
    const [whole, frac] = (minor / scale).toFixed(decimals).split(".");
    return "$" + whole.replace(/\B(?=(\d{3})+(?!\d))/g, ".") + (frac ? "," + frac : "");
  };
  const refresh = () => {
    let left = toMinor(amount.value);
    form.querySelectorAll("[data-alloc]").forEach((row) => {
      const take = Math.min(Number(row.dataset.alloc), left);
      left -= take;
      row.querySelector("[data-alloc-amount]").textContent = take > 0 ? show(take) : "—";
      row.classList.toggle("is-skipped", take === 0);
    });
  };
  amount.addEventListener("input", refresh);
  refresh();
});
