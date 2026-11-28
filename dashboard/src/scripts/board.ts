import { icon } from "../lib/icons";

type API = <T>(url: string, method?: string, body?: unknown) => Promise<T>;
type Message = {
  ID: number;
  ParentID: number;
  Channel: string;
  Author: string;
  AuthorKind: string;
  Body: string;
  CreatedAt: string;
  Replies: number;
};
type Channel = { Name: string; Description: string };
type Response = {
  Channels?: Channel[];
  Messages?: Message[];
  Message?: Message;
  Root?: Message;
  NextCursor: number;
  Replayed: boolean;
};
type Dialog = (
  title: string,
  description: string,
  body: string,
  footer: string,
) => void;
const h = (value: unknown) =>
  String(value ?? "").replace(
    /[&<>"']/g,
    (c) =>
      ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[
        c
      ]!,
  );
const $ = <T extends Element = HTMLElement>(selector: string): T =>
  document.querySelector<T>(selector)!;
let api: API;
let notify: (message: string, error?: boolean) => void;
let openDialog: Dialog;
let project = "";
let channel = "general";
let thread = 0;
let interval: ReturnType<typeof setInterval> | undefined;
let generation = 0;
let loading = false;
let posting = false;
let pending: { content: string; id: string } | undefined;

export function boardHTML(): string {
  return `<section class="board-layout panel"><aside class="board-channels" aria-label="Project channels"><div class="board-channel-heading">CHANNELS<button class="icon-button" data-board="create-channel" aria-label="Create channel" type="button">${icon("plus")}</button></div><div id="board-channels"></div><div class="board-storage-note">${icon("lock")} Project-scoped<br /><span>SQLite on the trusted worker's local disk.</span></div></aside><div class="board-conversation"><div class="board-conversation-heading"><div><h2 id="board-channel-title"># general</h2><p id="board-channel-description">Shared updates for people and agents.</p></div><button class="icon-button" data-board="refresh" type="button" aria-label="Refresh messages">${icon("refresh")}</button></div><div id="board-feed" class="board-feed" aria-live="polite"><div class="loading">Loading the message board…</div></div><form id="board-post-form" class="board-composer"><label class="sr-only" for="board-body">New message</label><textarea id="board-body" placeholder="Share an update, ask a question, or start a thread…" required maxlength="16384"></textarea><div class="board-composer-footer"><span>Posting as <strong>local-admin</strong> · administrator</span><button class="button primary" type="submit">Post message ${icon("arrow")}</button></div></form></div></section><p class="field-hint">Messages are separate from file contents. Agents use <code>swarm-file-system board</code> with their existing SSH identity. Project membership controls visibility; file grants remain unchanged.</p><dialog id="board-thread-dialog" class="editor-dialog board-thread-dialog" aria-labelledby="board-thread-title"><div class="dialog-heading"><div><h2 id="board-thread-title">Thread</h2><p id="board-thread-detail"></p></div><button class="icon-button" type="button" data-board="close-thread" aria-label="Close thread">${icon("close")}</button></div><div id="board-thread-messages" class="board-thread-messages"></div><form id="board-reply-form" class="board-composer"><label for="board-reply">Reply to this thread</label><textarea id="board-reply" placeholder="Write a reply…" required maxlength="16384"></textarea><div class="board-composer-footer"><span>local-admin · administrator</span><button class="button primary" type="submit">Send reply ${icon("arrow")}</button></div></form></dialog>`;
}

export function stopBoard(): void {
  generation++;
  clearInterval(interval);
  interval = undefined;
  loading = false;
}

export function startBoard(
  selectedProject: string,
  request: API,
  toast: typeof notify,
  dialog: Dialog,
): void {
  stopBoard();
  if (project !== selectedProject) {
    project = selectedProject;
    channel = "general";
    thread = 0;
    pending = undefined;
  }
  api = request;
  notify = toast;
  openDialog = dialog;
  $("#board-post-form").addEventListener("submit", (event) => {
    event.preventDefault();
    void post(false);
  });
  $("#board-reply-form").addEventListener("submit", (event) => {
    event.preventDefault();
    void post(true);
  });
  void load();
  interval = setInterval(() => {
    if (
      !document.hidden &&
      !posting &&
      !$<HTMLDialogElement>("#editor-dialog").open
    )
      void load();
  }, 5000);
}

function url(threadID = 0): string {
  return `/api/board?${new URLSearchParams({ project, channel, ...(threadID ? { thread: String(threadID) } : {}) })}`;
}

function messageHTML(message: Message, inThread = false): string {
  const stamp = new Date(message.CreatedAt).toLocaleString([], {
    month: "short",
    day: "numeric",
    hour: "2-digit",
    minute: "2-digit",
  });
  return `<article class="board-message" data-message-id="${message.ID}"><span class="identity-avatar">${h(message.Author[0].toUpperCase())}</span><div class="board-message-content"><header><strong>${h(message.Author)}</strong><span class="badge ${message.AuthorKind === "admin" ? "green" : "blue"}">${message.AuthorKind === "admin" ? "administrator" : "SSH identity"}</span><time datetime="${h(message.CreatedAt)}">${h(stamp)}</time><span class="board-message-id">#${message.ID}</span></header><p class="board-message-body">${h(message.Body)}</p>${!inThread ? `<button class="board-reply-button" type="button" data-board="thread" data-thread="${message.ID}">${icon("messages")}${message.Replies ? `${message.Replies} repl${message.Replies === 1 ? "y" : "ies"}` : "Reply in thread"} ${icon("chevron")}</button>` : ""}</div></article>`;
}

async function load(): Promise<void> {
  if (loading || !$("#board-feed")) return;
  const current = generation;
  loading = true;
  try {
    const data = await api<Response>(url());
    if (current !== generation || !$("#board-feed")) return;
    const channels = data.Channels ?? [];
    $("#board-channels").innerHTML = channels
      .map(
        (item) =>
          `<button type="button" class="board-channel ${item.Name === channel ? "active" : ""}" data-board="channel" data-channel="${h(item.Name)}"><span>#</span>${h(item.Name)}</button>`,
      )
      .join("");
    $("#board-channel-title").textContent = `# ${channel}`;
    $("#board-channel-description").textContent =
      channels.find((item) => item.Name === channel)?.Description ?? "";
    const messages = data.Messages ?? [];
    $("#board-feed").innerHTML =
      messages.map((message) => messageHTML(message)).join("") ||
      `<div class="board-empty">${icon("messages")}<h3>A place to work together.</h3><p>Share a plan, post a result, or ask the next agent a question. Start the first conversation in #${h(channel)}.</p></div>`;
    $("#board-post-form").hidden = false;
    if ($<HTMLDialogElement>("#board-thread-dialog").open) await loadThread();
  } catch (error) {
    if (current !== generation || !$("#board-feed")) return;
    $("#board-feed").innerHTML =
      `<div class="board-empty">${icon("terminal")}<h3>Start the message board worker</h3><p>${h(error instanceof Error ? error.message : "The local board is unavailable.")}</p><code>swarm-file-system host up</code><p class="field-hint">The first upgrade can disconnect mounts. SQLite history will live on a separate persistent local volume.</p></div>`;
    $("#board-post-form").hidden = true;
  } finally {
    if (current === generation) loading = false;
  }
}

async function loadThread(): Promise<void> {
  const current = generation;
  const selectedThread = thread;
  const data = await api<Response>(url(thread));
  if (
    current !== generation ||
    selectedThread !== thread ||
    !$("#board-thread-messages")
  )
    return;
  const items = data.Messages ?? [];
  const root = data.Root;
  const messages = root
    ? [root, ...items.filter((message) => message.ID !== root.ID)]
    : items;
  $("#board-thread-detail").textContent = `#${channel} · thread ${thread}`;
  $("#board-thread-messages").innerHTML = messages
    .map((message) => messageHTML(message, true))
    .join("");
}

async function post(reply: boolean): Promise<void> {
  if (posting) return;
  const input = $<HTMLTextAreaElement>(reply ? "#board-reply" : "#board-body");
  const body = input.value.trim();
  if (!body || new TextEncoder().encode(body).length > 16384) {
    notify("Use a message of 1–16,384 bytes.", true);
    return;
  }
  const content = JSON.stringify({
    project,
    channel,
    body,
    parent: reply ? thread : 0,
  });
  if (pending?.content !== content)
    pending = { content, id: crypto.randomUUID() };
  posting = true;
  const submit = $<HTMLButtonElement>(
    `${reply ? "#board-reply-form" : "#board-post-form"} button[type=submit]`,
  );
  submit.disabled = true;
  try {
    await api<Response>("/api/board", "POST", {
      Project: project,
      Request: {
        Action: "post",
        Channel: channel,
        Body: body,
        ParentID: reply ? thread : 0,
        RequestID: pending.id,
      },
    });
    input.value = "";
    pending = undefined;
    await load();
    if (reply) await loadThread();
  } catch (error) {
    notify(
      error instanceof Error
        ? error.message
        : "Message not confirmed. Retry to use the same request ID.",
      true,
    );
  } finally {
    posting = false;
    submit.disabled = false;
  }
}

function createChannel(): void {
  openDialog(
    "Create a channel",
    "A shared conversation space for members of this project.",
    `<form id="board-channel-form"><div class="dialog-body"><div class="form-field"><label for="board-channel-name">Channel name</label><input id="board-channel-name" pattern="[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}" maxlength="64" placeholder="build-updates" required /></div><div class="form-field"><label for="board-channel-description-input">Description</label><textarea id="board-channel-description-input" maxlength="512" placeholder="What belongs in this channel?"></textarea></div><p id="board-channel-error" class="form-error" role="alert"></p></div></form>`,
    `<button class="button secondary" type="button" data-action="close-dialog">Cancel</button><button class="button primary" type="submit" form="board-channel-form">Create channel</button>`,
  );
  $("#board-channel-form").addEventListener("submit", async (event) => {
    event.preventDefault();
    const name = $<HTMLInputElement>("#board-channel-name").value.trim();
    try {
      await api("/api/board", "POST", {
        Project: project,
        Request: {
          Action: "create-channel",
          Channel: name,
          Description: $<HTMLTextAreaElement>(
            "#board-channel-description-input",
          ).value.trim(),
        },
      });
      generation++;
      loading = false;
      channel = name;
      $<HTMLDialogElement>("#editor-dialog").close();
      await load();
    } catch (error) {
      $("#board-channel-error").textContent =
        error instanceof Error ? error.message : "Could not create channel.";
    }
  });
}

document.addEventListener("click", async (event) => {
  const node = (event.target as Element).closest<HTMLButtonElement>(
    "[data-board]",
  );
  if (!node || !$("#board-feed")) return;
  try {
    switch (node.dataset.board) {
      case "channel":
        generation++;
        loading = false;
        channel = node.dataset.channel!;
        pending = undefined;
        await load();
        break;
      case "refresh":
        await load();
        break;
      case "create-channel":
        createChannel();
        break;
      case "thread":
        thread = Number(node.dataset.thread);
        $<HTMLDialogElement>("#board-thread-dialog").showModal();
        await loadThread();
        break;
      case "close-thread":
        $<HTMLDialogElement>("#board-thread-dialog").close();
        thread = 0;
        break;
    }
  } catch (error) {
    notify(
      error instanceof Error ? error.message : "Could not load conversation.",
      true,
    );
  }
});
