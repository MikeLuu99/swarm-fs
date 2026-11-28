import { icon } from "../lib/icons";
import {boardHTML,startBoard,stopBoard} from './board';

type Grant = { Path: string; Target: string; Writable: boolean };
type Identity = { PublicKeys: string[]; Projects: Record<string, string[]> };
type Policy = {
  Users: Record<string, Identity>;
  Projects: Record<string, Record<string, Grant[]>>;
};
type Snapshot = {
  Revision: string;
  Policy: Policy;
  Fingerprints: Record<string, string[]>;
  MaxSessionSeconds: number;
  MaxConnections: number;
  GatewayAddress: string;
  Activity: { Time: string; Action: string; Summary: string }[];
  Delivery: "unverified" | "pending" | "delivered" | "standalone";
  BoardEnabled: boolean;
};
type Change = { label: string; detail: string; kind: string };

const $ = <T extends Element = HTMLElement>(
  selector: string,
  root: ParentNode = document,
): T => {
  const element = root.querySelector<T>(selector);
  if (!element) throw new Error(`Missing UI element: ${selector}`);
  return element;
};
const h = (value: unknown): string =>
  String(value ?? "").replace(
    /[&<>"']/g,
    (character) =>
      ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[
        character
      ]!,
  );
const names = <T>(items: Record<string, T>): string[] =>
  Object.keys(items).sort();
const clone = <T>(value: T): T => structuredClone(value);
const badge = (label: string, color = "neutral"): string =>
  `<span class="badge ${color}">${h(label)}</span>`;
const button = (
  label: string,
  action: string,
  symbol = "",
  style = "secondary",
  attrs = "",
): string =>
  `<button type="button" class="button ${style}" data-action="${action}" ${attrs}>${symbol ? icon(symbol) : ""}${h(label)}</button>`;
const editButton = (action: string, name: string, project = ""): string =>
  `<button type="button" class="icon-button" data-action="${action}" data-name="${h(name)}" data-project="${h(project)}" aria-label="Edit ${h(name)}">${icon("edit")}</button>`;
const deleteButton = (action: string, name: string, project = ""): string =>
  `<button type="button" class="icon-button danger-text" data-action="${action}" data-name="${h(name)}" data-project="${h(project)}" aria-label="Delete ${h(name)}">${icon("trash")}</button>`;

let snapshot: Snapshot;
let draft: Policy;
let page = "overview";
let project = "";
let toastTimer: ReturnType<typeof setTimeout>;
let busy = false;
const dialog = $<HTMLDialogElement>("#editor-dialog");

class APIError extends Error {
  constructor(
    message: string,
    readonly status: number,
  ) {
    super(message);
  }
}
async function api<T>(url: string, method = "GET", body?: unknown): Promise<T> {
  const response = await fetch(url, {
    method,
    credentials: "same-origin",
    headers: { "Content-Type": "application/json", "X-Anton-Admin": "1" },
    ...(body !== undefined ? { body: JSON.stringify(body) } : {}),
  });
  const data = await response.json();
  if (!response.ok) {
    if (response.status === 401 && url !== "/api/login") showLogin();
    throw new APIError(
      data.Error || "The request could not be completed.",
      response.status,
    );
  }
  return data as T;
}

function toast(message: string, error = false): void {
  clearTimeout(toastTimer);
  const node = $("#toast");
  node.textContent = message;
  node.classList.toggle("error", error);
  node.hidden = false;
  toastTimer = setTimeout(
    () => {
      node.hidden = true;
    },
    error ? 12000 : 8000,
  );
}

function showLogin(): void {
  stopBoard();
  $("#app").hidden = true;
  $("#login-screen").hidden = false;
  dialog.close();
}

async function load(): Promise<void> {
  snapshot = await api<Snapshot>("/api/state");
  draft = clone(snapshot.Policy);
  if (!draft.Projects[project]) project = names(draft.Projects)[0] ?? "";
  $("#login-screen").hidden = true;
  $("#app").hidden = false;
  $("#sidebar-address").textContent =
    snapshot.GatewayAddress || "standalone policy";
  render();
}

function changes(): Change[] {
  if (!snapshot) return [];
  const result: Change[] = [];
  const old = snapshot.Policy;
  for (const name of [
    ...new Set([...names(old.Users), ...names(draft.Users)]),
  ].sort()) {
    if (JSON.stringify(old.Users[name]) === JSON.stringify(draft.Users[name]))
      continue;
    result.push({
      label: name,
      detail: !old.Users[name]
        ? "New identity and approved public keys"
        : !draft.Users[name]
          ? "Revoke all keys and project memberships"
          : "Update public keys or project memberships",
      kind: !old.Users[name]
        ? "Add identity"
        : !draft.Users[name]
          ? "Remove identity"
          : "Update identity",
    });
  }
  for (const projectName of names(draft.Projects)) {
    for (const role of [
      ...new Set([
        ...names(old.Projects[projectName]),
        ...names(draft.Projects[projectName]),
      ]),
    ].sort()) {
      if (
        JSON.stringify(old.Projects[projectName][role]) ===
        JSON.stringify(draft.Projects[projectName][role])
      )
        continue;
      result.push({
        label: role,
        detail: `Directory permissions in ${projectName}`,
        kind: !old.Projects[projectName][role]
          ? "Add role"
          : !draft.Projects[projectName][role]
            ? "Remove role"
            : "Update role",
      });
    }
  }
  return result;
}

function render(): void {
  stopBoard();
  const titles: Record<string, string> = {
    overview: "Overview",
    identities: "Identities",
    roles: "Roles & permissions",
    explorer: "Access explorer",
    authentication: "Authentication",
    board: "Message board",
  };
  $("#breadcrumb-title").textContent = titles[page];
  document.title = `${titles[page]} · Swarm`;
  document
    .querySelectorAll<HTMLButtonElement>("[data-page]")
    .forEach((node) => {
      const active = node.dataset.page === page;
      node.classList.toggle("active", active);
      if (active) node.setAttribute("aria-current", "page");
      else node.removeAttribute("aria-current");
    });
  $("#nav-identity-count").textContent = String(names(draft.Users).length);
  const renderers: Record<string, () => string> = {
    overview: overview,
    identities,
    roles,
    explorer,
    authentication,
    board:()=>heading('Message board','A shared place for people and agents to plan, ask, and report back.')+projectPicker()+boardHTML(),
  };
  $("#page-content").innerHTML =
    renderers[page]() + '<div class="page-spacer"></div>';
  const count = changes().length;
  $("#app").classList.toggle("has-draft", count > 0);
  $("#draft-bar").hidden = count === 0;
  $("#draft-count").textContent =
    `${count} unpublished change${count === 1 ? "" : "s"}`;
  if (page === "explorer")
    $("#check-form").addEventListener("submit", checkAccess);
  if(page==='board')startBoard(project,api,toast,openDialog);
}

function heading(
  title: string,
  description: string,
  action = "",
  label = "",
): string {
  return `<div class="page-kicker"><span class="status-dot"></span> LOCAL CONTROL PLANE</div><div class="page-heading"><div><h1>${h(title)}</h1><p>${h(description)}</p></div><div class="heading-actions">${button("Refresh", "refresh", "refresh")}${action ? button(label, action, "plus", "primary") : ""}</div></div>${deliveryNote()}`;
}

function deliveryNote(): string {
  const descriptions = {
    unverified:
      "Saved policy view · gateway delivery has not been checked in this dashboard session.",
    pending:
      "Saved locally · gateway delivery is not confirmed. Do not rely on the new permissions yet.",
    delivered:
      "Latest dashboard save delivered to the gateway. Affected sessions reload within 2 seconds.",
    standalone:
      "Standalone policy file · gateway delivery is managed outside this dashboard.",
  };
  return `<div class="delivery-note ${snapshot.Delivery === "pending" ? "pending" : ""}">${icon(snapshot.Delivery === "delivered" ? "check" : "info")}<span>${descriptions[snapshot.Delivery]}</span>${snapshot.Delivery === "pending" || snapshot.Delivery === "unverified" ? button("Deliver saved policy", "retry-delivery", "refresh", "ghost", changes().length ? "disabled" : "") : ""}</div>`;
}

function reviewDelivery(): void {
  if (changes().length) {
    toast("Apply or discard your draft first.", true);
    return;
  }
  openDialog(
    "Deliver saved policy?",
    "Update the running local gateway using the policy currently saved in this deployment.",
    `<div class="dialog-body"><p class="auth-copy">This can disconnect sessions whose access differs from the saved policy. The dashboard will report whether delivery succeeds.</p><p id="apply-error" class="form-error" role="alert"></p></div>`,
    `${button("Cancel", "close-dialog")}${button("Apply changes", "apply", "check", "primary")}`,
  );
}

function projectPicker(): string {
  return `<label class="project-picker">${icon("folder")} Project <select data-project-picker aria-label="Select project">${names(
    draft.Projects,
  )
    .map(
      (name) =>
        `<option ${name === project ? "selected" : ""}>${h(name)}</option>`,
    )
    .join("")}</select></label>`;
}

function overview(): string {
  const roleCount = Object.values(draft.Projects).reduce(
    (total, roles) => total + names(roles).length,
    0,
  );
  const keyCount = Object.values(draft.Users).reduce(
    (total, user) => total + user.PublicKeys.length,
    0,
  );
  const stats = [
    [
      "Identities",
      names(draft.Users).length,
      "People and agents with approved keys",
      "users",
    ],
    ["Access roles", roleCount, "Scoped directory permission sets", "shield"],
    [
      "Projects",
      names(draft.Projects).length,
      "Existing filesystem workspaces",
      "folder",
    ],
    [
      "SSH public keys",
      keyCount,
      "Explicitly approved for authentication",
      "key",
    ],
  ];
  return `${heading("Access, under control.", "Manage who can connect, what they can see, and where they can write.", "add-identity", "Add identity")}
    <div class="stats-grid">${stats.map(([label, value, detail, symbol]) => `<article class="stat-card"><div class="stat-top"><span>${h(label)}</span>${icon(String(symbol))}</div><div class="stat-value">${value}</div><div class="stat-foot"><span class="mini-dot"></span>${h(detail)}</div></article>`).join("")}</div>
    <div class="content-grid"><div><section class="panel"><div class="panel-heading"><div><h2>Directory access</h2><p>A clear view of the permissions in your workspace.</p></div><select class="small-select" data-project-picker aria-label="Project for directory access">${names(
      draft.Projects,
    )
      .map(
        (name) =>
          `<option ${name === project ? "selected" : ""}>${h(name)}</option>`,
      )
      .join(
        "",
      )}</select></div>${matrix()}<div class="panel-note">${icon("info")} Ungranted directories are hidden. The worker enforces each access mode.</div></section>
    <section class="panel"><div class="panel-heading"><div><h2>Identities <span class="list-count">${names(draft.Users).length}</span></h2><p>People and agents that can authenticate to Swarm.</p></div><button class="text-button" data-page="identities" type="button">View all ${icon("arrow")}</button></div>${identityTable(names(draft.Users).slice(0, 4))}<div class="identity-footer"><span>${names(draft.Users).length} approved identities</span><span>SSH key authentication</span></div></section></div>
    <div class="posture-column"><section class="panel posture-panel"><h2 class="posture-title">${icon("shield")} Boundaries by design</h2><p>Your configured access model, from identity to directory.</p>${[
      [
        "key",
        "Explicit authentication",
        "Only administrator-approved SSH public keys can connect.",
      ],
      [
        "folder",
        "Directory-scoped access",
        "Each role sees its granted directories and access modes.",
      ],
      [
        "shield",
        "Isolated file sessions",
        "The worker enforces Bubblewrap and cgroup v2 limits.",
      ],
      [
        "globe",
        "Task networking disabled",
        "Storage connections stay in the trusted worker.",
      ],
    ]
      .map(
        ([symbol, title, detail]) =>
          `<div class="posture-item">${icon(symbol)}<div><strong>${title}</strong><p>${detail}</p></div></div>`,
      )
      .join(
        "",
      )}<div class="posture-bottom">Changes to keys, membership, or role grants revoke affected sessions after gateway delivery.</div></section>
    <section class="panel"><div class="panel-heading"><div><h2>Recent changes</h2><p>This dashboard process only</p></div>${icon("clock")}</div>${activity()}</section></div></div>`;
}

function matrix(): string {
  const roles = draft.Projects[project] ?? {};
  const targets = [
    ...new Set(
      Object.values(roles)
        .flat()
        .filter(
          (grant) =>
            grant.Target === "/project" || grant.Target.startsWith("/project/"),
        )
        .map((grant) => grant.Target),
    ),
  ].sort();
  if (!names(roles).length || !targets.length)
    return '<div class="empty-state"><h3>No directory roles yet</h3><p>Create a role to define scoped access to existing project directories.</p></div>';
  return `<div class="table-wrap"><table class="matrix-table"><caption class="sr-only">Directory grants by role in ${h(project)}</caption><thead><tr><th scope="col">ROLE</th>${targets.map((target) => `<th scope="col" class="directory-col">${icon("folder")}${h(mounted(target))}</th>`).join("")}</tr></thead><tbody>${names(
    roles,
  )
    .map(
      (role) =>
        `<tr><td class="role-name">${icon("shield")} ${h(role)}</td>${targets
          .map((target) => {
            const grants = roles[role].filter(
              (grant) =>
                grant.Target === target ||
                (target.startsWith(grant.Target + "/") &&
                  grant.Target.startsWith("/project")),
            );
            return `<td>${grants.length ? badge(grants.some((grant) => grant.Writable) ? "Read & write" : "Read only", grants.some((grant) => grant.Writable) ? "green" : "blue") : '<span class="no-access" aria-label="No access">—</span>'}</td>`;
          })
          .join("")}</tr>`,
    )
    .join("")}</tbody></table></div>`;
}

function identityTable(list: string[]): string {
  if (!list.length)
    return `<div class="empty-state">${icon("users")}<h3>No identities to show</h3><p>Add an identity and its SSH public key to get started.</p></div>`;
  return `<div class="table-wrap"><table><caption class="sr-only">Approved identities and project roles</caption><thead><tr><th scope="col">IDENTITY</th><th scope="col">PROJECT ACCESS</th><th scope="col">KEYS</th><th scope="col"><span class="sr-only">Actions</span></th></tr></thead><tbody>${list
    .map((name) => {
      const user = draft.Users[name];
      return `<tr data-identity-row="${h(name.toLowerCase())}"><td><div class="identity-cell"><span class="identity-avatar">${h(name[0].toUpperCase())}</span><div><strong>${h(name)}</strong><small>${names(user.Projects).length} project${names(user.Projects).length === 1 ? "" : "s"}</small></div></div></td><td><div class="pill-list">${
        names(user.Projects)
          .flatMap((projectName) =>
            user.Projects[projectName].map(
              (role) =>
                `<span class="badge neutral" title="${h(projectName)}">${h(role)}</span>`,
            ),
          )
          .join("") || badge("No project access")
      }</div></td><td><span class="key-count">${icon("key")}${user.PublicKeys.length} key${user.PublicKeys.length === 1 ? "" : "s"}</span></td><td class="row-actions">${editButton("edit-identity", name)}${deleteButton("delete-identity", name)}</td></tr>`;
    })
    .join("")}</tbody></table></div>`;
}

function identities(): string {
  return `${heading("Identities", "Approve a public key, assign a role, and give access a clear boundary.", "add-identity", "Add identity")}<div class="toolbar"><div class="search-field">${icon("search")}<input id="identity-search" type="search" placeholder="Search identities…" aria-label="Search identities" /></div><span class="search-summary">${names(draft.Users).length} identities in this filesystem</span></div><section class="panel">${identityTable(names(draft.Users))}</section><div class="callout">${icon("info")}<div><strong>One identity, one set of boundaries.</strong><br />People and agents use the same SSH-key identity model. An identity without project membership cannot access project files.</div></div>`;
}

function roles(): string {
  const list = draft.Projects[project] ?? {};
  return `${heading("Roles & permissions", "Define directory access once, then assign it to the right identities.", "add-role", "Create role")}${projectPicker()}<div class="roles-grid">${
    names(list)
      .map(
        (role) =>
          `<section class="panel role-card"><div class="panel-heading"><div class="role-heading-main"><span class="role-symbol">${icon("shield")}</span><div><h2 class="role-title">${h(role)}</h2><p>${list[role].length} directory grant${list[role].length === 1 ? "" : "s"}</p></div></div><div>${editButton("edit-role", role, project)}${deleteButton("delete-role", role, project)}</div></div><div class="table-wrap"><table><thead><tr><th scope="col">DIRECTORY</th><th scope="col">ACCESS</th></tr></thead><tbody>${list[role].map((grant) => `<tr><td><span class="mono">${h(mounted(grant.Target))}</span><small class="source-note">Source: ${h(grant.Path)}${grant.Target.startsWith("/project") ? "" : " · task only"}</small></td><td>${badge(grant.Writable ? "Read & write" : "Read only", grant.Writable ? "green" : "blue")}</td></tr>`).join("") || '<tr><td colspan="2">No directory access.</td></tr>'}</tbody></table></div><div class="role-footer"><span>${icon("users")} ${members(project, role).length} assigned identities</span><span>Project: ${h(project)}</span></div></section>`,
      )
      .join("") ||
    '<section class="panel empty-state"><h3>No roles in this project</h3><p>Create a directory-scoped role to start assigning access.</p></section>'
  }</div><div class="callout">${icon("lock")}<div><strong>Existing directories, explicit permissions.</strong><br />Grants reference directories relative to the project root. Storage roots, credentials, runtime images, and resource limits are managed by the trusted controller.</div></div>`;
}

function activity(): string {
  return snapshot.Activity.length
    ? snapshot.Activity.slice(0, 5)
        .map(
          (event) =>
            `<div class="activity-row">${icon("shield")}<div><strong>${h(event.Action)}</strong><small>${h(event.Summary)}</small></div><span class="activity-time">${h(new Date(event.Time).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" }))}</span></div>`,
        )
        .join("")
    : `<div class="activity-empty"><span>${icon("check")}</span><div><strong>A clean slate.</strong><p>Policy saves made in this dashboard session will appear here.</p></div></div>`;
}

function explorer(): string {
  return `${heading("Access explorer", "Check what the saved policy permits before connecting a person or agent.")}<div class="explorer-grid"><section class="panel padded-panel"><h2>Check a permission</h2><p>Preview a directory rule using an identity, project, and mounted path.</p><form id="check-form"><div class="form-grid"><div class="form-field"><label for="check-user">Identity</label><select id="check-user" required>${names(
    draft.Users,
  )
    .map((name) => `<option>${h(name)}</option>`)
    .join(
      "",
    )}</select></div><div class="form-field"><label for="check-project">Project</label><select id="check-project" required>${names(
    draft.Projects,
  )
    .map(
      (name) =>
        `<option ${name === project ? "selected" : ""}>${h(name)}</option>`,
    )
    .join(
      "",
    )}</select></div></div><div class="form-field"><label for="check-path">Mounted path</label><input id="check-path" placeholder="/frontend/src" value="/frontend" required /><p class="field-hint">Use the path inside a user's mount, such as <code>/frontend</code>.</p></div><div class="form-field"><label for="check-operation">Operation</label><select id="check-operation"><option value="read">Read / list files</option><option value="write">Write files</option></select></div>${changes().length ? '<p class="form-error">Apply or discard your draft before checking the saved policy.</p>' : ""}<button type="submit" class="button primary full" ${changes().length ? "disabled" : ""}>${icon("search")} Check access</button></form></section><section id="check-result" class="panel explorer-result" aria-live="polite">${icon("shield")}<h3>See the boundary.</h3><p>Choose an identity and operation to see which directory rules apply.</p><small>This checks policy only. Directory existence, symlinks, and sandbox isolation are enforced by the worker.</small></section></div>`;
}

async function checkAccess(event: Event): Promise<void> {
  event.preventDefault();
  const submit = $<HTMLButtonElement>("button[type=submit]", $("#check-form"));
  submit.disabled = true;
  try {
    const result = await api<{
      Allowed: boolean;
      Reason: string;
      Note: string;
    }>("/api/check", "POST", {
      User: $<HTMLSelectElement>("#check-user").value,
      Project: $<HTMLSelectElement>("#check-project").value,
      Path: $<HTMLInputElement>("#check-path").value.trim(),
      Operation: $<HTMLSelectElement>("#check-operation").value,
    });
    const node = $("#check-result");
    node.classList.toggle("denied", !result.Allowed);
    node.innerHTML = `${icon(result.Allowed ? "check" : "lock")}<h3>${result.Allowed ? "Access permitted" : "Access denied"}</h3><p>${h(result.Reason)}</p><small>${h(result.Note)}</small>`;
  } catch (error) {
    toast(errorText(error), true);
  } finally {
    submit.disabled = false;
  }
}

function authentication(): string {
  return `${heading("Authentication", "Explicit identities. Pinned server keys. Credentials kept on the right side of the boundary.")}<div class="settings-grid"><section class="panel padded-panel"><h2>Filesystem authentication</h2><p>How people and agents connect to the gateway.</p><div class="setting-row"><span>Authentication method</span>${badge("SSH public keys", "green")}</div><div class="setting-row"><span>Server identity</span><strong>Pinned SSH host key</strong></div><div class="setting-row"><span>Gateway address</span><strong class="mono">${h(snapshot.GatewayAddress || "Standalone policy")}</strong></div><div class="setting-row"><span>Maximum session duration</span><strong>${Math.round(snapshot.MaxSessionSeconds / 60)} minutes</strong></div><div class="setting-row"><span>Maximum connections</span><strong>${snapshot.MaxConnections}</strong></div><div class="setting-row"><span>Key & role revocation</span><strong>Within 2 seconds of delivery</strong></div></section><section class="panel padded-panel"><h2>Dashboard authentication</h2><p>A separate local administrator session for this control plane.</p><div class="setting-row"><span>Access</span>${badge("Loopback only", "green")}</div><div class="setting-row"><span>Sign-in method</span><strong>Per-launch terminal access code</strong></div><div class="setting-row"><span>Session lifetime</span><strong>8 hours, or until server restart</strong></div><div class="setting-row"><span>Session storage</span><strong>HTTP-only, same-site cookie</strong></div><div class="setting-row"><span>Browser SSO</span><strong>Not configured</strong></div><p class="field-hint">The dashboard code administers this local deployment. It does not grant SSH access or replace an identity's public key.</p></section></div><section class="panel"><div class="panel-heading"><div><h2>Approved public keys</h2><p>Manage keys by editing an identity. Private keys never belong here.</p></div>${button("Manage identities", "show-identities", "users")}</div><div class="table-wrap"><table class="key-table"><thead><tr><th scope="col">IDENTITY</th><th scope="col">KEY FINGERPRINT</th><th scope="col">STATUS</th><th scope="col"><span class="sr-only">Actions</span></th></tr></thead><tbody>${
    names(draft.Users)
      .flatMap((name) =>
        draft.Users[name].PublicKeys.map((key) => {
          const index =
            snapshot.Policy.Users[name]?.PublicKeys.indexOf(key) ?? -1;
          const fingerprint =
            index < 0
              ? "Validated when you apply this draft"
              : snapshot.Fingerprints[name]?.[index];
          return `<tr><td class="role-name">${h(name)}</td><td><span class="fingerprint">${h(fingerprint)}</span></td><td>${badge(index < 0 ? "Pending" : "Approved", index < 0 ? "amber" : "green")}</td><td class="row-actions">${editButton("edit-identity", name)}</td></tr>`;
        }),
      )
      .join("") || '<tr><td colspan="4">No approved keys.</td></tr>'
  }</tbody></table></div></section>`;
}

function members(projectName: string, role: string): string[] {
  return names(draft.Users).filter((name) =>
    draft.Users[name].Projects[projectName]?.includes(role),
  );
}

function mounted(target: string): string {
  return target === "/project"
    ? "/"
    : target.startsWith("/project/")
      ? target.slice("/project".length)
      : target;
}
function errorText(error: unknown): string {
  return error instanceof Error
    ? error.message
    : "Something went wrong. Please try again.";
}
function openDialog(
  title: string,
  description: string,
  body: string,
  footer: string,
): void {
  $("#dialog-content").innerHTML =
    `<div class="dialog-heading"><div><h2 id="dialog-title">${h(title)}</h2><p>${h(description)}</p></div><button class="icon-button" type="button" data-action="close-dialog" aria-label="Close dialog">${icon("close")}</button></div>${body}<div class="dialog-footer">${footer}</div>`;
  dialog.setAttribute("aria-labelledby", "dialog-title");
  if (!dialog.open) dialog.showModal();
}

function identityEditor(name = ""): void {
  const user = draft.Users[name] ?? { PublicKeys: [], Projects: {} };
  const body = `<form id="identity-form"><div class="dialog-body"><div class="form-field"><label for="identity-name">Identity name</label><input id="identity-name" value="${h(name)}" pattern="[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}" maxlength="64" placeholder="frontend-agent" required ${name ? "readonly" : ""} /><p class="field-hint">A person or agent. Use letters, numbers, hyphens, or underscores.</p></div><div class="form-field"><label for="identity-keys">SSH public keys</label><textarea id="identity-keys" placeholder="ssh-ed25519 AAAA… developer@laptop" required spellcheck="false">${h(user.PublicKeys.join("\n"))}</textarea><p class="field-hint">One public key per line. Never paste a private key.</p></div><div class="form-field"><span class="field-label">Project memberships</span>${names(
    draft.Projects,
  )
    .map(
      (projectName) =>
        `<fieldset class="membership-group"><legend>${h(projectName)}</legend>${
          names(draft.Projects[projectName])
            .map(
              (role) =>
                `<label class="checkbox-label"><input type="checkbox" data-membership-project="${h(projectName)}" value="${h(role)}" ${user.Projects[projectName]?.includes(role) ? "checked" : ""} />${h(role)}</label>`,
            )
            .join("") ||
          '<p class="field-hint">Create a role in this project first.</p>'
        }</fieldset>`,
    )
    .join(
      "",
    )}</div><p id="identity-error" class="form-error" role="alert"></p></div></form>`;
  openDialog(
    name ? "Edit identity" : "Add an identity",
    "Approve authentication keys and assign directory-scoped project roles.",
    body,
    `${button("Cancel", "close-dialog")}<button type="submit" form="identity-form" class="button primary">${name ? "Save to draft" : "Add to draft"} ${icon("arrow")}</button>`,
  );
  $("#identity-form").addEventListener("submit", (event) => {
    event.preventDefault();
    const nextName = $<HTMLInputElement>("#identity-name").value.trim();
    const keys = $<HTMLTextAreaElement>("#identity-keys")
      .value.split("\n")
      .map((key) => key.trim())
      .filter(Boolean);
    if (
      (!name && draft.Users[nextName]) ||
      !keys.length ||
      keys.some((key) => key.includes("PRIVATE KEY"))
    ) {
      $("#identity-error").textContent =
        !name && draft.Users[nextName]
          ? "That identity already exists."
          : "Add valid SSH public keys. Private keys must stay on the client.";
      return;
    }
    const projects: Record<string, string[]> = {};
    document
      .querySelectorAll<HTMLInputElement>("[data-membership-project]:checked")
      .forEach((input) => {
        const projectName = input.dataset.membershipProject!;
        (projects[projectName] ??= []).push(input.value);
      });
    draft.Users[nextName] = { PublicKeys: keys, Projects: projects };
    dialog.close();
    render();
  });
}

function grantEditor(grant: Grant, index: number): string {
  return `<div class="grant-editor" data-grant><div class="grant-editor-heading"><span>DIRECTORY GRANT ${index + 1}</span><button type="button" class="icon-button danger-text" data-action="remove-grant" aria-label="Remove directory grant">${icon("close")}</button></div><div class="form-grid"><div><label>Source directory<input data-source value="${h(grant.Path)}" placeholder="project/frontend" required /></label></div><div><label>Target inside sandbox<input data-target value="${h(grant.Target)}" placeholder="/project/frontend" required /></label></div></div><label class="access-select">Access<select data-mode><option value="read" ${grant.Writable ? "" : "selected"}>Read only</option><option value="write" ${grant.Writable ? "selected" : ""}>Read & write</option></select></label></div>`;
}

function roleEditor(name = "", projectName = project): void {
  if (!projectName) {
    toast("Provision a project before creating a role.", true);
    return;
  }
  const grants = draft.Projects[projectName][name] ?? [
    { Path: "", Target: "", Writable: false },
  ];
  const body = `<form id="role-form"><div class="dialog-body"><div class="form-grid"><div class="form-field"><label for="role-name">Role name</label><input id="role-name" value="${h(name)}" pattern="[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}" maxlength="64" placeholder="frontend-developer" required ${name ? "readonly" : ""} /></div><div class="form-field"><label for="role-project">Project</label><input id="role-project" value="${h(projectName)}" readonly /></div></div><p class="field-hint">Source paths are relative to the existing project root. Mount targets use <code>/project</code>, <code>/memory</code>, or <code>/inputs</code>. Only project grants can be writable.</p><div id="grant-list">${grants.map(grantEditor).join("")}</div>${button("Add directory grant", "add-grant", "plus")}<p id="role-error" class="form-error" role="alert"></p></div></form>`;
  openDialog(
    name ? "Edit role permissions" : "Create a role",
    "Grant the smallest set of directories this role needs. Directories must already exist.",
    body,
    `${button("Cancel", "close-dialog")}<button type="submit" form="role-form" class="button primary">Save to draft ${icon("arrow")}</button>`,
  );
  $("#role-form").addEventListener("submit", (event) => {
    event.preventDefault();
    const nextName = $<HTMLInputElement>("#role-name").value.trim();
    if (!name && draft.Projects[projectName][nextName]) {
      $("#role-error").textContent =
        "That role already exists in this project.";
      return;
    }
    const nextGrants = [
      ...document.querySelectorAll<HTMLElement>("[data-grant]"),
    ].map((node) => ({
      Path: $<HTMLInputElement>("[data-source]", node).value.trim(),
      Target: $<HTMLInputElement>("[data-target]", node).value.trim(),
      Writable: $<HTMLSelectElement>("[data-mode]", node).value === "write",
    }));
    const invalid = nextGrants.find(
      (grant) =>
        !grant.Path ||
        grant.Path === "." ||
        grant.Path === ".." ||
        grant.Path.startsWith("/") ||
        grant.Path.split("/").some(
          (segment) => segment === ".." || segment === "." || segment === "",
        ) ||
        !/^\/(project|memory|inputs)(\/[^/]+)*$/.test(grant.Target) ||
        grant.Target.split("/").some(
          (segment) => segment === ".." || segment === ".",
        ) ||
        (grant.Writable &&
          grant.Target !== "/project" &&
          !grant.Target.startsWith("/project/")),
    );
    if (invalid) {
      $("#role-error").textContent =
        "Use clean relative source paths and permitted sandbox targets. Memory and inputs must be read-only.";
      return;
    }
    draft.Projects[projectName][nextName] = nextGrants;
    dialog.close();
    render();
  });
}

function confirmDelete(
  kind: "identity" | "role",
  name: string,
  projectName: string,
): void {
  const assigned = kind === "role" ? members(projectName, name) : [];
  if (assigned.length) {
    toast(`Reassign ${assigned.join(", ")} before deleting this role.`, true);
    return;
  }
  openDialog(
    `Remove ${kind}?`,
    kind === "identity"
      ? `Removing ${name} revokes all of its approved keys and project access after the draft is applied.`
      : `Remove the ${name} role from ${projectName}.`,
    `<div class="dialog-body"><p class="auth-copy">This change is added to your draft. Review and apply it to update the saved policy.</p></div>`,
    `${button("Cancel", "close-dialog")}${button(`Remove ${kind}`, "confirm-delete", "trash", "danger", `data-kind="${kind}" data-name="${h(name)}" data-project="${h(projectName)}"`)}`,
  );
}

function review(): void {
  const list = changes();
  if (!list.length) return;
  const body = `<div class="dialog-body">${list.map((change) => `<div class="review-item">${icon(change.kind.startsWith("Remove") ? "trash" : "shield")}<div><strong>${h(change.label)}</strong><p class="field-hint">${h(change.detail)}</p></div>${badge(change.kind, change.kind.startsWith("Remove") ? "amber" : "green")}</div>`).join("")}<div class="review-notice">${icon("info")} Key, membership, and permission changes can disconnect affected filesystem sessions. File contents and storage settings are not edited by this action.</div><p class="field-hint">Based on policy revision <code>${h(snapshot.Revision.slice(0, 12))}</code>. Concurrent edits are checked before saving.</p><p id="apply-error" class="form-error" role="alert"></p></div>`;
  openDialog(
    "Review access changes",
    `${list.length} change${list.length === 1 ? "" : "s"} ready to save and deliver to the local gateway.`,
    body,
    `${button("Keep editing", "close-dialog")}${button("Apply changes", "apply", "check", "primary")}`,
  );
}

async function apply(): Promise<void> {
  if (busy) return;
  busy = true;
  const node = $<HTMLButtonElement>("[data-action=apply]");
  node.disabled = true;
  node.textContent = "Saving…";
  try {
    const result = await api<{
      State: Snapshot;
      Applied: boolean;
      Message: string;
    }>("/api/policy", "PUT", { Revision: snapshot.Revision, Policy: draft });
    snapshot = result.State;
    draft = clone(snapshot.Policy);
    dialog.close();
    render();
    toast(
      result.Message,
      !result.Applied && snapshot.Delivery !== "standalone",
    );
  } catch (error) {
    if (dialog.open) $("#apply-error").textContent = errorText(error);
    else toast(errorText(error), true);
  } finally {
    busy = false;
    node.disabled = false;
    node.innerHTML = `${icon("check")} Apply changes`;
  }
}

document.addEventListener("click", async (event) => {
  const node = (event.target as Element).closest<HTMLButtonElement>("button");
  if (!node) return;
  try {
    if (node.dataset.page) {
      page = node.dataset.page;
      render();
      return;
    }
    switch (node.dataset.action) {
      case "add-identity":
        identityEditor();
        break;
      case "edit-identity":
        identityEditor(node.dataset.name);
        break;
      case "delete-identity":
        confirmDelete("identity", node.dataset.name!, "");
        break;
      case "add-role":
        roleEditor();
        break;
      case "edit-role":
        roleEditor(node.dataset.name, node.dataset.project);
        break;
      case "delete-role":
        confirmDelete("role", node.dataset.name!, node.dataset.project!);
        break;
      case "confirm-delete":
        if (node.dataset.kind === "identity")
          delete draft.Users[node.dataset.name!];
        else delete draft.Projects[node.dataset.project!][node.dataset.name!];
        dialog.close();
        render();
        break;
      case "close-dialog":
        if (!busy) dialog.close();
        break;
      case "add-grant":
        $("#grant-list").insertAdjacentHTML(
          "beforeend",
          grantEditor(
            { Path: "", Target: "", Writable: false },
            document.querySelectorAll("[data-grant]").length,
          ),
        );
        break;
      case "remove-grant":
        node.closest("[data-grant]")?.remove();
        break;
      case "show-identities":
        page = "identities";
        render();
        break;
      case "refresh":
        if (
          !changes().length ||
          confirm("Discard the unpublished draft and reload the saved policy?")
        )
          await load();
        break;
      case "apply":
        await apply();
        break;
      case "retry-delivery":
        reviewDelivery();
        break;
    }
  } catch (error) {
    toast(errorText(error), true);
  }
});

document.addEventListener("change", (event) => {
  const node = event.target as HTMLSelectElement;
  if (node.matches("[data-project-picker]")) {
    project = node.value;
    render();
  }
});

document.addEventListener("input", (event) => {
  const node = event.target as HTMLInputElement;
  if (node.id === "identity-search") {
    document
      .querySelectorAll<HTMLElement>("[data-identity-row]")
      .forEach((row) => {
        row.hidden = !row.dataset.identityRow!.includes(
          node.value.toLowerCase(),
        );
      });
  }
});

$("#review-draft").addEventListener("click", review);
$("#discard-draft").addEventListener("click", () => {
  if (confirm("Discard all unpublished permission changes?")) {
    draft = clone(snapshot.Policy);
    render();
  }
});
$("#sign-out").addEventListener("click", async () => {
  if (
    changes().length &&
    !confirm("Discard your unpublished changes and sign out?")
  )
    return;
  try {
    await api("/api/logout", "POST", {});
    showLogin();
  } catch (error) {
    toast(errorText(error), true);
  }
});
$("#mobile-sign-out").addEventListener("click", () => $("#sign-out").click());
dialog.addEventListener("cancel", (event) => {
  if (busy) event.preventDefault();
});
window.addEventListener("beforeunload", (event) => {
  if (snapshot && changes().length) event.preventDefault();
});

$("#login-form").addEventListener("submit", async (event) => {
  event.preventDefault();
  const submit = $<HTMLButtonElement>("button[type=submit]", $("#login-form"));
  submit.disabled = true;
  $("#login-error").textContent = "";
  try {
    await api("/api/login", "POST", {
      Code: $<HTMLInputElement>("#access-code").value.trim(),
    });
    $<HTMLInputElement>("#access-code").value = "";
    await load();
  } catch (error) {
    $("#login-error").textContent = errorText(error);
  } finally {
    submit.disabled = false;
  }
});

load().catch((error) => {
  showLogin();
  if (!(error instanceof APIError && error.status === 401))
    $("#login-error").textContent = errorText(error);
});
