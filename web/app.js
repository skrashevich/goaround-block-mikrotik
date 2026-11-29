"use strict";

const byID = (id) => document.getElementById(id);
const nav = [...document.querySelectorAll("[data-page]")];
const settingsForm = byID("settings-form");
const gatewaySelect = byID("settings-gateway");
const manualGateway = byID("manual-gateway-value");
const domainForm = byID("domain-form");
const domainInput = byID("domain-input");
const search = byID("route-search");
const removeDialog = byID("remove-dialog");
const routeRows = byID("route-rows");
const collator = new Intl.Collator("ru", { numeric: true });
const plural = new Intl.PluralRules("ru");
const statusLabels = { active: "Активен", inactive: "Неактивен", disabled: "Отключён" };
const pageSizeSelect = byID("page-size");

let settings;
let gatewayOptions = [];
let gatewaysChecked = false;
let groups = [];
let pageIndex = 0;
let pageSize = Number(pageSizeSelect.value);
let routePhase = "loading";
let routeReadError = "";
let listRequest = 0;
let preview;
let removeTarget;
let previewBusy = false;
let routeBusy = false;
let settingsBusy = false;

function node(tag, text, className) {
  const element = document.createElement(tag);
  if (text) element.textContent = text;
  if (className) element.className = className;
  return element;
}

function feedback(id, text, state = "") {
  const element = byID(id);
  element.textContent = text;
  element.dataset.state = state;
  element.hidden = !text;
}

function connection(state, text) {
  byID("connection").dataset.state = state;
  byID("connection-label").textContent = text;
}

function ready() {
  return Boolean(settings?.address && settings.username && settings.gateway);
}

function showPage(page) {
  for (const button of nav) {
    const active = button.dataset.page === page;
    button.setAttribute("aria-pressed", String(active));
    byID(button.getAttribute("aria-controls")).hidden = !active;
  }
  window.history.replaceState(null, "", `#${page}`);
  if (page === "settings" && !gatewaysChecked && byID("settings-address").value.trim() && byID("settings-username").value.trim()) {
    void submitSettings(false);
  }
}

async function request(path, data) {
  const options = data === undefined ? {} : {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(data),
  };
  let response;
  try {
    response = await fetch(path, options);
  } catch {
    throw new Error("Панель недоступна. Проверьте, запущена ли утилита.");
  }
  const result = await response.json().catch(() => ({}));
  if (!response.ok) throw new Error(result.error || `Ошибка запроса (${response.status}).`);
  return result;
}

function setSettings(value) {
  settings = value;
  for (const field of ["address", "username"]) {
    settingsForm.elements.namedItem(field).value = value[field];
  }
  setGatewayOptions(value.gateway);
  settingsForm.elements.namedItem("password").value = "";
  byID("current-gateway").textContent = value.gateway || "—";
  byID("connection-address").textContent = value.address;
}

function usesManualGateway() {
  return gatewaySelect.selectedOptions[0]?.hasAttribute("data-manual");
}

function updateGatewayInput() {
  const manual = usesManualGateway();
  byID("manual-gateway").hidden = !manual;
  manualGateway.required = manual;
  gatewaySelect.required = !manual;
}

function setGatewayOptions(selected, manual = false) {
  const names = gatewayOptions.includes(selected) || !selected || manual ? gatewayOptions : [selected, ...gatewayOptions];
  const custom = new Option("Указать шлюз вручную…", "");
  custom.dataset.manual = "";
  gatewaySelect.replaceChildren(new Option("Выберите шлюз", ""), ...names.map((name) => new Option(name, name)), custom);
  if (manual) {
    gatewaySelect.selectedIndex = gatewaySelect.options.length - 1;
    manualGateway.value = selected;
  } else {
    gatewaySelect.value = selected;
    manualGateway.value = "";
  }
  byID("gateway-hint").textContent = gatewayOptions.length ? "Интерфейсы загружены с MikroTik." :
    "Проверьте подключение, чтобы загрузить интерфейсы MikroTik.";
  updateGatewayInput();
}

function resetGatewayOptions() {
  gatewayOptions = [];
  gatewaysChecked = false;
  const savedRouter = byID("settings-address").value.trim() === settings?.address &&
    byID("settings-username").value.trim() === settings?.username;
  setGatewayOptions(savedRouter ? settings.gateway : "");
  feedback("settings-feedback", "");
}

function updateControls() {
  const busy = routeBusy || settingsBusy;
  const routesLocked = busy || routePhase === "loading" || !ready();
  const routeActionsLocked = routesLocked || previewBusy;
  byID("reload-routes").disabled = routesLocked;
  byID("preview-dns").disabled = !ready() || busy || previewBusy;
  byID("preview-dns").textContent = previewBusy ? "Проверяем DNS…" : "Проверить DNS";
  domainInput.disabled = busy || previewBusy;
  byID("apply-routes").disabled = routeActionsLocked || !preview;
  byID("save-settings").disabled = busy || !settings;
  byID("check-settings").disabled = busy || !settings;
  for (const field of settingsForm.querySelectorAll("input, select")) field.disabled = settingsBusy;
  for (const button of routeRows.querySelectorAll("button")) button.disabled = routeActionsLocked;
}

function groupRoutes(routes) {
  const byDomain = new Map();
  for (const route of routes) {
    if (!byDomain.has(route.domain)) byDomain.set(route.domain, []);
    byDomain.get(route.domain).push(route);
  }
  for (const entries of byDomain.values()) entries.sort((a, b) => collator.compare(a.destination, b.destination));
  return [...byDomain.entries()].sort(([domainA], [domainB]) => collator.compare(domainA, domainB));
}

function countLabel(count, [one, few, many]) {
  return `${count} ${{ one, few, many }[plural.select(count)]}`;
}

function button(text, action, handler, className = "button subtle") {
  const element = node("button", text, className);
  element.type = "button";
  element.setAttribute("aria-label", action);
  element.addEventListener("click", handler);
  return element;
}

function routeRow(domain, entries, filter) {
  const row = document.createElement("tr");
  const domainCell = document.createElement("td");
  const active = entries.filter(({ status }) => status === "active").length;
  domainCell.append(node("strong", domain, "domain-name"), node("span", `Активных ${active} из ${entries.length}`, "row-caption"));

  const addressCell = document.createElement("td");
  const details = node("details", "", "addresses");
  details.open = Boolean(filter && !domain.toLowerCase().includes(filter));
  const summary = document.createElement("summary");
  summary.append(node("code", entries[0].destination));
  if (entries.length > 1) summary.append(node("span", `+${entries.length - 1}`, "address-extra"));
  const list = document.createElement("ul");
  for (const entry of entries) {
    const item = document.createElement("li");
    const status = node("span", statusLabels[entry.status], "route-state");
    status.dataset.state = entry.status;
    item.append(node("code", entry.destination), status,
      button("Удалить", `Удалить ${entry.destination} для ${domain}`, () => confirmRemove(domain, entry), "remove-ip"));
    list.append(item);
  }
  details.append(summary, list);
  addressCell.append(details);

  const actionCell = document.createElement("td");
  const actions = node("div", "", "row-buttons");
  actions.append(
    button("Обновить DNS", `Обновить DNS для ${domain}`, () => {
      domainInput.value = domain;
      domainInput.focus();
      void previewDNS();
    }),
    button("Удалить", `Удалить маршруты ${domain}`, () => confirmRemove(domain)),
  );
  actionCell.append(actions);
  row.append(domainCell, addressCell, actionCell);
  return row;
}

function renderRoutes() {
  const filter = search.value.trim().toLowerCase();
  const matches = groups.filter(([domain, entries]) => domain.toLowerCase().includes(filter) ||
    entries.some(({ destination }) => destination.includes(filter)));
  const pages = Math.max(1, Math.ceil(matches.length / pageSize));
  pageIndex = Math.min(pageIndex, pages - 1);
  const start = pageIndex * pageSize;
  const rows = matches.slice(start, start + pageSize);
  routeRows.replaceChildren(...rows.map(([domain, entries]) => routeRow(domain, entries, filter)));
  byID("route-table").hidden = matches.length === 0;
  byID("route-table").setAttribute("aria-busy", String(routePhase === "loading"));
  byID("route-loading").hidden = routePhase !== "loading";
  byID("route-empty").hidden = matches.length > 0 || routePhase === "loading";
  byID("open-settings").hidden = !["setup", "error"].includes(routePhase);
  renderPagination(pages, start, rows.length, matches.length);

  let title = "Маршрутов пока нет";
  let detail = "Проверьте DNS домена и примените найденные адреса.";
  switch (routePhase) {
    case "setup":
      title = "Сначала настройте подключение";
      detail = "Укажите адрес MikroTik, пользователя и шлюз.";
      break;
    case "error":
      title = "Не удалось загрузить маршруты";
      detail = routeReadError;
      break;
    default:
      if (filter && groups.length > 0) {
        title = "Совпадений нет";
        detail = "Измените домен или IP в строке поиска.";
      }
  }
  byID("empty-title").textContent = title;
  byID("empty-detail").textContent = detail;
  byID("route-count").textContent = routePhase === "ready" ?
    `${countLabel(matches.length, ["домен", "домена", "доменов"])} · ${countLabel(matches.reduce((sum, [, entries]) => sum + entries.length, 0), ["маршрут", "маршрута", "маршрутов"])}` :
    { setup: "Нужны настройки", loading: "Загрузка…", error: "Ошибка чтения" }[routePhase];
  updateControls();
}

function renderPagination(pages, start, visible, total) {
  byID("pagination").hidden = pages < 2;
  byID("page-range").textContent = visible ? `Домены ${start + 1}–${start + visible} из ${total}` : "";
  byID("prev-page").disabled = pageIndex === 0;
  byID("next-page").disabled = pageIndex === pages - 1;
  const first = Math.max(0, Math.min(pageIndex - 1, pages - 5));
  const last = Math.min(pages - 1, Math.max(pageIndex + 1, 4));
  const pagesToShow = new Set([0]);
  for (let index = first; index <= last; index++) pagesToShow.add(index);
  pagesToShow.add(pages - 1);

  const controls = [];
  let previous = -1;
  for (const index of pagesToShow) {
    if (index - previous > 1) {
      const gap = node("span", "…", "page-gap");
      gap.setAttribute("aria-hidden", "true");
      controls.push(gap);
    }
    const number = button(String(index + 1), `Страница ${index + 1}`, () => goToPage(index));
    if (index === pageIndex) number.setAttribute("aria-current", "page");
    controls.push(number);
    previous = index;
  }
  byID("page-numbers").replaceChildren(...controls);
}

function goToPage(index) {
  if (index === pageIndex) return;
  pageIndex = index;
  renderRoutes();
  const heading = byID("route-list-title");
  heading.focus({ preventScroll: true });
  heading.scrollIntoView({ block: "start" });
}

async function refreshRoutes() {
  const sequence = ++listRequest;
  if (!ready()) {
    groups = [];
    routePhase = "setup";
    connection("idle", "Нужна настройка");
    renderRoutes();
    return;
  }
  routePhase = "loading";
  connection("loading", "Подключаемся");
  renderRoutes();
  try {
    const result = await request("/api/routes");
    if (sequence !== listRequest) return;
    if (result.revision !== settings.revision) throw new Error("Настройки изменились. Обновите страницу.");
    groups = groupRoutes(result.routes);
    routePhase = "ready";
    connection("online", "Подключено");
  } catch (error) {
    if (sequence !== listRequest) return;
    groups = [];
    routePhase = "error";
    routeReadError = error.message;
    connection("error", "Ошибка подключения");
  }
  renderRoutes();
}

function clearPreview() {
  preview = undefined;
  byID("dns-preview").hidden = true;
  feedback("dns-feedback", "");
}

async function previewDNS() {
  if (!ready() || previewBusy || routeBusy || settingsBusy || !domainForm.reportValidity()) return;
  clearPreview();
  const revision = settings.revision;
  const domain = domainInput.value.trim();
  previewBusy = true;
  updateControls();
  try {
    const result = await request("/api/routes/preview", { domain });
    if (revision !== settings.revision) return;
    result.ips.sort(collator.compare);
    preview = { revision, domain: result.domain, ips: result.ips };
    const ips = result.ips.map((address) => {
      const item = document.createElement("li");
      item.append(node("code", address));
      return item;
    });
    byID("preview-ips").replaceChildren(...ips);
    byID("dns-preview").hidden = false;
  } catch (error) {
    if (revision === settings.revision) feedback("dns-feedback", error.message, "error");
  } finally {
    previewBusy = false;
    updateControls();
  }
}

function confirmRemove(domain, entry) {
  removeTarget = { revision: settings.revision, domain, id: entry?.id };
  byID("remove-title").textContent = entry ? "Удалить маршрут?" : "Удалить маршруты домена?";
  byID("remove-detail").textContent = entry ?
    `Маршрут ${entry.destination} для ${domain} будет удалён со шлюза ${settings.gateway}.` :
    `Все показанные маршруты ${domain} будут удалены со шлюза ${settings.gateway}.`;
  removeDialog.returnValue = "";
  removeDialog.showModal();
}

async function mutateRoutes(path, payload) {
  if (routeBusy || settingsBusy) return;
  routeBusy = true;
  updateControls();
  feedback("route-feedback", `Обновляем маршруты ${payload.domain}…`);
  try {
    const change = await request(path, payload);
    const message = change.added || change.removed ?
      `Добавлено ${change.added}, удалено ${change.removed}.` : "Маршруты уже в нужном состоянии.";
    feedback("route-feedback", `${payload.domain}. ${message}`, "success");
    clearPreview();
  } catch (error) {
    feedback("route-feedback", error.message, "error");
  } finally {
    routeBusy = false;
    await refreshRoutes();
  }
}

async function submitSettings(save) {
  if (!settings || routeBusy || settingsBusy) return;
  for (const field of ["address", "username"]) {
    if (!settingsForm.elements.namedItem(field).reportValidity()) return;
  }
  const manual = usesManualGateway();
  const pickedGateway = manual ? manualGateway : gatewaySelect;
  if (save && !pickedGateway.reportValidity()) return;
  const payload = { ...Object.fromEntries(new FormData(settingsForm)), gateway: pickedGateway.value.trim(), revision: settings.revision };
  if (!save) gatewaysChecked = true;
  settingsBusy = true;
  updateControls();
  feedback("settings-feedback", "Проверяем подключение к RouterOS…");
  try {
    const result = await request(save ? "/api/settings" : "/api/settings/check", payload);
    if (save) {
      setSettings(result);
      clearPreview();
      feedback("route-feedback", "");
      groups = [];
      pageIndex = 0;
      void refreshRoutes();
    } else {
      gatewayOptions = result.gateways.sort(collator.compare);
      setGatewayOptions(payload.gateway, manual);
    }
    feedback("settings-feedback", save ? "Настройки сохранены." : "Подключение проверено.", "success");
  } catch (error) {
    feedback("settings-feedback", error.message, "error");
  } finally {
    settingsBusy = false;
    updateControls();
  }
}

for (const element of nav) element.addEventListener("click", () => showPage(element.dataset.page));
byID("open-settings").addEventListener("click", () => {
  showPage("settings");
  byID("settings-address").focus();
});
byID("reload-routes").addEventListener("click", refreshRoutes);
byID("prev-page").addEventListener("click", () => goToPage(pageIndex - 1));
byID("next-page").addEventListener("click", () => goToPage(pageIndex + 1));
pageSizeSelect.addEventListener("change", () => {
  const first = pageIndex * pageSize;
  pageSize = Number(pageSizeSelect.value);
  pageIndex = Math.floor(first / pageSize);
  renderRoutes();
});
search.addEventListener("input", () => { pageIndex = 0; renderRoutes(); });
domainInput.addEventListener("input", () => { clearPreview(); updateControls(); });
domainForm.addEventListener("submit", (event) => { event.preventDefault(); void previewDNS(); });
byID("apply-routes").addEventListener("click", () => {
  if (preview) void mutateRoutes("/api/routes/apply", preview);
});
removeDialog.addEventListener("close", () => {
  if (removeDialog.returnValue === "remove") void mutateRoutes("/api/routes/remove", removeTarget);
  removeTarget = undefined;
});
settingsForm.addEventListener("submit", (event) => { event.preventDefault(); void submitSettings(true); });
byID("check-settings").addEventListener("click", () => void submitSettings(false));
gatewaySelect.addEventListener("change", () => {
  updateGatewayInput();
  if (usesManualGateway()) manualGateway.focus();
});
byID("settings-address").addEventListener("input", resetGatewayOptions);
byID("settings-username").addEventListener("input", resetGatewayOptions);

async function start() {
  try {
    setSettings(await request("/api/settings"));
    showPage(!ready() || window.location.hash === "#settings" ? "settings" : "routes");
    await refreshRoutes();
  } catch (error) {
    routePhase = "error";
    routeReadError = error.message;
    connection("error", "Панель недоступна");
    renderRoutes();
  }
}

void start();
