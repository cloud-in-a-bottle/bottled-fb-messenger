// The "Import encrypted chat history" section of settings: upload a secure storage export in chunks (the OpenHost
// router buffers whole request bodies), review where each chat goes, then import.
const CHUNK = 8 * 1024 * 1024;

function el(tag, attrs = {}, ...children) {
  const node = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (v === undefined || v === null || v === false) continue;
    if (k === "class") node.className = v;
    else if (k.startsWith("on")) node.addEventListener(k.slice(2), v);
    else node.setAttribute(k, v === true ? "" : v);
  }
  node.append(...children.flat().filter((c) => c !== null && c !== undefined && c !== false));
  return node;
}

function formatDate(ms) {
  return new Date(ms).toLocaleDateString([], { year: "numeric", month: "short", day: "numeric" });
}

function progressBar(done, total) {
  const pct = total ? Math.min(100, (done / total) * 100) : 0;
  return el("div", { class: "progress" }, el("div", { style: `width:${pct}%` }));
}

// The settings section, for bottled-bridge-core's UI (web.Extension).
export function settingsSection({ api, conversations, on }) {
  const box = el("div");
  const section = el("section", {},
    el("h3", {}, "Import encrypted chat history"),
    el("p", { class: "hint" }, "End-to-end encrypted chats only arrive here from when this server logged in. To bring in "
      + "their earlier history: on messenger.com, open Privacy & safety › End-to-end encrypted chats › Message storage › ",
    el("em", {}, "Download secure storage data"), ", and upload the zip here. You can review where each chat goes before "
      + "anything is imported. Messages already here aren't duplicated, so importing again later is safe."),
    box);
  openImport(box, api, conversations, on);
  return section;
}

function openImport(box, api, getConversations, on) {
  const show = (...children) => box.replaceChildren(...children.filter((c) => c !== null && c !== undefined));
  let file = null;
  let uploading = false;

  const render = (status) => {
    if (!box.isConnected) return;
    if (status.state === "uploading") return renderUploading(status);
    if (status.state === "ready") return renderReview(status);
    if (status.state === "importing") return renderImporting(status);
    renderIdle(status);
  };

  const off = on("import", render);
  const observer = new MutationObserver(() => {
    if (!box.isConnected) {
      off();
      observer.disconnect();
    }
  });
  observer.observe(document.body, { childList: true, subtree: true });

  const filePicker = (label) => el("label", { class: "button" }, label,
    el("input", { type: "file", accept: ".zip,application/zip", hidden: true, onchange: (e) => {
      if (e.target.files[0]) upload(e.target.files[0], true);
    } }));

  function renderIdle(status) {
    const c = status.counts || {};
    show(
      status.state === "done" ? el("p", {}, `Imported ${c.imported} messages from ${c.threads_done} chats`
        + (c.duplicates ? ` (${c.duplicates} were already here)` : "") + ".") : null,
      status.state === "failed" ? el("p", { class: "error" }, `Import failed: ${status.error}`) : null,
      el("div", { class: "link-options" }, filePicker("Choose export .zip")),
    );
  }

  function renderUploading(status) {
    const resumable = !uploading;
    show(
      el("p", {}, `Uploading… ${Math.round(status.received / 1048576)} of ${Math.round(status.total / 1048576)} MB`),
      progressBar(status.received, status.total),
      resumable ? el("p", { class: "hint" }, "The upload was interrupted. Choose the same file to continue it.") : null,
      el("div", { class: "link-options" },
        resumable ? filePicker("Continue with file") : null,
        el("button", { type: "button", class: "link", onclick: discard }, "Cancel")),
    );
  }

  function renderImporting(status) {
    const c = status.counts || {};
    show(
      el("p", {}, `Importing chat ${Math.min(c.threads_done + 1, c.threads_total)} of ${c.threads_total}… `
        + `${c.imported} messages, ${c.media} media files so far.`),
      progressBar(c.threads_done, c.threads_total),
    );
  }

  function renderReview(status) {
    const plan = status.plan;
    const conversations = getConversations().filter((c) => !c.read_only);
    const selects = new Map();
    const rows = plan.threads.map((t) => {
      const people = t.people || [];
      const ambiguous = people.length > 1;
      const select = el("select", {},
        t.match_id ? el("option", { value: `match:${t.match_id}` }, `→ ${t.match_name}`) : null,
        people.map((p) => el("option", { value: `start:${p.remote_id}`, selected: t.suggested_remote_id === p.remote_id },
          `→ open the Messenger chat with ${p.name}`
          + (p.source === "contact" ? " (from your group chats)"
            : p.has_chat ? " (your existing chat)"
              : p.is_contact ? " (connected to you)"
                : ` (not connected to you${p.context ? `: ${p.context}` : ""})`)
          + (ambiguous ? ` · ID ${p.remote_id}` : ""))),
        el("option", { value: "skip", selected: !t.match_id && t.suggested !== "start" }, "Skip"),
        el("option", { value: "new" }, "→ a separate read-only chat with just this history"),
        el("optgroup", { label: "Other chats" }, conversations
          .filter((c) => c.kind === t.kind && c.id !== t.match_id)
          .map((c) => el("option", { value: `match:${c.id}` }, `→ ${c.name}`))));
      selects.set(t.file, select);
      const who = t.kind === "group" ? `${t.name} (${t.others.length} others)` : t.others[0];
      return el("tr", {},
        el("td", {}, who, el("small", { class: "hint" },
          ` ${t.messages} message${t.messages === 1 ? "" : "s"}, ${formatDate(t.first_at)}–${formatDate(t.last_at)}`)),
        el("td", {}, select));
    });
    const unrecognized = plan.unrecognized || [];
    const accept = el("input", { type: "checkbox", onchange: () => { go.disabled = !accept.checked; } });
    const warning = unrecognized.length ? el("div", { class: "import-warning" },
      el("strong", {}, "This export has data the importer doesn't recognize."),
      el("p", {}, "It won't be imported, or only partly, and importing again later won't add it to messages already "
        + "imported. Report it (this list is enough) so support can be added before you import."),
      el("ul", {}, unrecognized.map((u) => el("li", {}, `${u.count} × ${u.what}`,
        u.chats.length ? el("small", { class: "hint" }, ` (in ${u.chats.join(", ")}${u.count > u.chats.length ? ", …" : ""})`) : null))),
      el("label", { class: "check" }, accept, "Import anyway, without this data")) : null;
    const go = el("button", { type: "button", disabled: unrecognized.length > 0, onclick: async () => {
      go.disabled = true;
      const selections = plan.threads.map((t) => {
        const v = selects.get(t.file).value;
        if (v.startsWith("match:")) return { file: t.file, action: "match", conversation_id: Number(v.slice(6)) };
        if (v.startsWith("start:")) return { file: t.file, action: "start", remote_id: v.slice(6) };
        return { file: t.file, action: v };
      });
      try {
        await api("POST", "/api/import/run", { selections, accept_unrecognized: accept.checked });
        // A small import can finish (and its "done" event arrive) before this response, so re-read the status.
        render(await api("GET", "/api/import"));
      } catch (err) { alert(err.message); go.disabled = unrecognized.length > 0 && !accept.checked; }
    } }, "Import");
    show(
      el("p", {}, `${plan.threads.length} chats with messages, from your account “${plan.self_name}”.`
        + (plan.empty_threads ? ` ${plan.empty_threads} empty chats are left out.` : "")),
      el("p", { class: "hint" }, "Chats are matched by name, since the export has no IDs, so check the matches. "
        + "For a chat that isn't here yet, the importer looks the person up and can open your Messenger chat with them "
        + "(this doesn't send them anything); where that's ambiguous or nobody was found, the chat is skipped unless you choose. "
        + "Skipped chats can be imported later by importing the same export again."),
      el("table", { class: "import-plan" }, el("tbody", {}, rows)),
      warning,
      el("div", { class: "link-options" }, go,
        el("button", { type: "button", class: "link", onclick: discard }, "Cancel")),
    );
  }

  async function discard() {
    try {
      await api("DELETE", "/api/import");
      file = null;
      render({ state: "idle" });
    } catch (err) { alert(err.message); }
  }

  async function upload(chosen, fromPicker) {
    file = chosen;
    uploading = true;
    try {
      let status = await api("GET", "/api/import");
      // Resume an interrupted upload of the same-sized file; otherwise start over.
      if (!(fromPicker && status.state === "uploading" && status.total === file.size)) {
        status = await api("POST", "/api/import", { size: file.size });
      }
      let offset = status.received;
      let failures = 0;
      while (offset < file.size) {
        render({ state: "uploading", received: offset, total: file.size });
        const res = await fetch(`/api/import/chunk?offset=${offset}`, {
          method: "PUT", body: file.slice(offset, offset + CHUNK),
        }).catch(() => null);
        if (res && (res.ok || res.status === 409)) {
          offset = (await res.json()).received;
          failures = 0;
        } else if (res && res.status < 500 && res.status !== 409) {
          throw new Error((await res.json().catch(() => ({}))).detail || res.statusText);
        } else if (++failures > 8) {
          throw new Error("the upload keeps failing; try again later");
        } else {
          await new Promise((r) => setTimeout(r, 1000 * 2 ** failures));
        }
      }
      show(el("p", {}, "Reading the export…"));
      render(await api("POST", "/api/import/analyze"));
    } catch (err) {
      show(el("p", { class: "error" }, err.message));
      box.append(el("div", { class: "link-options" }, filePicker("Choose export .zip")));
    } finally {
      uploading = false;
    }
  }

  api("GET", "/api/import").then(render, (err) => {
    show(el("p", { class: "error" }, err.message));
  });
}
