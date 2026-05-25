// Thin JS frontend for Oklavier Desktop.
// All privileged work lives in src-tauri (auth, API, RDP spawn). This file
// just renders three screens (loading / login / workspaces) and dispatches
// to the Rust commands via @tauri-apps/api.

import { invoke } from "@tauri-apps/api/core";
import { onOpenUrl } from "@tauri-apps/plugin-deep-link";
import { openUrl } from "@tauri-apps/plugin-opener";

interface AppConfig {
  api_base: string;
  oidc_issuer: string;
  oidc_client_id: string;
  oidc_redirect_uri: string;
}

interface Workspace {
  image_id: string;
  name: string;
  friendly_name?: string;
  image_src?: string;
  categories?: string[];
  default_category?: string;
}

interface Session {
  session_id: string;
  operational_status: string;
  image?: { image_id?: string; friendly_name?: string; image_src?: string };
}

const app = document.getElementById("app")!;
let pendingState: string | null = null;
let currentEmail: string | null = null;
let favoriteIds = new Set<string>();

function render(html: string) {
  app.innerHTML = html;
}

function escape(s: string) {
  return s.replace(/[&<>"]/g, c => ({
    "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;",
  } as any)[c]);
}

function toast(msg: string) {
  const el = document.createElement("div");
  el.className = "toast";
  el.textContent = msg;
  document.body.appendChild(el);
  setTimeout(() => el.remove(), 4000);
}

// Resolve workspace icons. Absolute URLs are returned untouched; relative
// paths are proxied through the operator's dashboard so they don't need to
// be public (same trick the web /workspaces page uses).
function imgSrc(src?: string | null): string | null {
  if (!src) return null;
  if (/^https?:\/\//.test(src)) return src;
  const base = (window as any).__OKLAVIER_BASE__ as string | undefined;
  if (!base) return null;
  return `${base.replace(/\/$/, "")}/api/proxy-img/${src}`;
}

function initials(email: string | null): string {
  if (!email) return "?";
  const local = email.split("@")[0] || email;
  return local.slice(0, 2).toUpperCase();
}

function topbar() {
  return `
    <div class="topbar">
      <img class="topbar-klogo" src="/img/klogo.svg" alt="Oklavier" />
      <div class="topbar-actions">
        <button class="avatar-btn" id="avatar" title="${escape(currentEmail || "")}">
          ${escape(initials(currentEmail))}
        </button>
      </div>
    </div>
  `;
}

function wireUserMenu() {
  const avatar = document.getElementById("avatar");
  if (!avatar) return;
  avatar.addEventListener("click", e => {
    e.stopPropagation();
    if (document.querySelector(".user-menu")) {
      document.querySelector(".user-menu")!.remove();
      return;
    }
    const menu = document.createElement("div");
    menu.className = "user-menu";
    menu.innerHTML = `
      <div class="user-menu-header">
        <p>${escape(currentEmail || "")}</p>
      </div>
      <button id="logout-btn" class="danger">Déconnexion</button>
    `;
    document.body.appendChild(menu);
    setTimeout(() => {
      document.addEventListener("click", function close() {
        menu.remove();
        document.removeEventListener("click", close);
      }, { once: true });
    }, 0);
    document.getElementById("logout-btn")!.addEventListener("click", async () => {
      await invoke("logout");
      currentEmail = null;
      favoriteIds.clear();
      showLogin();
    });
  });
}

async function showSetup() {
  render(`
    <div class="login">
      <div class="login-card">
        <img class="login-klogo" src="/img/klogo.svg" alt="Oklavier" />
        <h2>Configurer Oklavier Desktop</h2>
        <p>Indiquez l'adresse de votre instance Oklavier. Vous la retrouverez sur la page de connexion de votre dashboard.</p>
        <form id="setup-form" class="setup-form" autocomplete="off">
          <input
            id="setup-input"
            type="url"
            placeholder="https://oklavier.example.com"
            required
            autocomplete="off"
            autocapitalize="none"
            spellcheck="false"
          />
          <button type="submit" class="btn-primary">Continuer</button>
        </form>
        <p id="setup-error" class="setup-error" hidden></p>
      </div>
    </div>
  `);
  const form = document.getElementById("setup-form") as HTMLFormElement;
  const input = document.getElementById("setup-input") as HTMLInputElement;
  const errEl = document.getElementById("setup-error") as HTMLParagraphElement;
  input.focus();
  form.addEventListener("submit", async e => {
    e.preventDefault();
    errEl.hidden = true;
    try {
      const cfg = await invoke<AppConfig>("setup_base", { base: input.value });
      (window as any).__OKLAVIER_BASE__ = cfg.api_base;
      // After setup the user might already have tokens (env-var bootstrap)
      // but the common case is fresh install → go straight to login.
      const token = await invoke<string | null>("current_token");
      if (token) { await loadIdentity(); showWorkspaces(); }
      else showLogin();
    } catch (err) {
      errEl.textContent = String(err);
      errEl.hidden = false;
    }
  });
}

async function showLogin() {
  render(`
    <div class="login">
      <div class="login-card">
        <img class="login-klogo" src="/img/klogo.svg" alt="Oklavier" />
        <h2>Bienvenue sur Oklavier Desktop</h2>
        <p>Connectez-vous pour ouvrir vos workspaces avec redirection complète des périphériques (smart cards, USB, multi-écran).</p>
        <button class="btn-primary" id="login">Se connecter via SSO</button>
      </div>
    </div>
  `);
  document.getElementById("login")!.addEventListener("click", async () => {
    await invoke("client_log", { level: "info", msg: "login button clicked" });
    try {
      const { state, auth_url } = await invoke<{ state: string; auth_url: string }>(
        "login_start",
      );
      pendingState = state;
      try {
        await openUrl(auth_url);
      } catch (oe) {
        toast("Impossible d'ouvrir le navigateur : " + oe);
      }
    } catch (e) {
      toast("Échec login : " + e);
    }
  });
}

interface RdpCreds { username: string; password: string; domain: string; }

function askCredentials(workspaceName: string): Promise<RdpCreds | null> {
  return new Promise(resolve => {
    const modal = document.createElement("div");
    modal.className = "creds-modal";
    modal.innerHTML = `
      <div class="creds-modal-backdrop"></div>
      <form class="creds-modal-card" autocomplete="off">
        <h3>Connexion à ${escape(workspaceName)}</h3>
        <p class="hint">Identifiants Windows de la VM. Le mot de passe n'est jamais persisté.</p>
        <label>Utilisateur
          <input name="username" type="text" required autofocus
                 autocomplete="off" autocapitalize="none" spellcheck="false" />
        </label>
        <label>Mot de passe
          <input name="password" type="password" required autocomplete="off" />
        </label>
        <label>Domaine <span class="opt">(optionnel)</span>
          <input name="domain" type="text" autocomplete="off"
                 autocapitalize="none" spellcheck="false" />
        </label>
        <div class="creds-modal-actions">
          <button type="button" class="btn-secondary" data-action="cancel">Annuler</button>
          <button type="submit" class="btn-primary">Se connecter</button>
        </div>
      </form>
    `;
    document.body.appendChild(modal);
    const form = modal.querySelector<HTMLFormElement>("form")!;
    const close = (result: RdpCreds | null) => { modal.remove(); resolve(result); };
    modal.querySelector('[data-action="cancel"]')!.addEventListener("click", () => close(null));
    modal.querySelector(".creds-modal-backdrop")!.addEventListener("click", () => close(null));
    form.addEventListener("submit", e => {
      e.preventDefault();
      const fd = new FormData(form);
      close({
        username: String(fd.get("username") || "").trim(),
        password: String(fd.get("password") || ""),
        domain: String(fd.get("domain") || "").trim(),
      });
    });
  });
}

// ─── Draggable session card ─────────────────────────────────────────
// Mirrors the dashboard's ActiveSessionStack: when the user has running
// sessions, each one shows up as a floating card the user can drag
// around. Position is persisted per-session in localStorage so it sits
// where the user last put it across launches. Simplified vs the web
// version: no progress ring, no minimize toggle — desktop already has
// the full RDP window for that.

type CardState = { x: number; y: number };
const SESSION_CARD_STORAGE = "oklavier-desktop-session-cards";
const SESSION_CARD_WIDTH = 220;
const SESSION_CARD_HEIGHT = 96;
const SNAP_MARGIN = 16;

function loadCardStates(): Record<string, CardState> {
  try { return JSON.parse(localStorage.getItem(SESSION_CARD_STORAGE) || "{}"); }
  catch { return {}; }
}
function saveCardState(id: string, st: CardState) {
  const all = loadCardStates();
  all[id] = st;
  localStorage.setItem(SESSION_CARD_STORAGE, JSON.stringify(all));
}

function renderSessionStack(sessions: Session[], reopen: (s: Session) => void, destroy: (s: Session) => void) {
  document.querySelectorAll(".session-card").forEach(el => el.remove());
  const states = loadCardStates();
  sessions.forEach((s, i) => {
    const persisted = states[s.session_id];
    // Default: stack along the right edge.
    const defaultY = SNAP_MARGIN + i * (SESSION_CARD_HEIGHT + 12);
    const defaultX = window.innerWidth - SESSION_CARD_WIDTH - SNAP_MARGIN;
    const x = persisted?.x ?? defaultX;
    const y = persisted?.y ?? defaultY;
    const card = document.createElement("div");
    card.className = "session-card";
    card.style.left = `${x}px`;
    card.style.top = `${y}px`;
    const name = s.image?.friendly_name || "Session";
    const src = imgSrc(s.image?.image_src);
    card.innerHTML = `
      <div class="session-card-drag" title="Glisser"></div>
      <div class="session-card-body">
        ${src ? `<img class="session-card-icon" src="${escape(src)}" alt="" />` : `<div class="session-card-icon-fallback"></div>`}
        <div class="session-card-info">
          <p class="session-card-name">${escape(name)}</p>
          <p class="session-card-status">En cours</p>
        </div>
      </div>
      <div class="session-card-actions">
        <button class="session-card-btn session-card-open" title="Ouvrir">Ouvrir</button>
        <button class="session-card-btn session-card-destroy" title="Détruire la session">Stop</button>
      </div>
    `;
    document.body.appendChild(card);
    card.querySelector(".session-card-open")!.addEventListener("click", e => {
      e.stopPropagation();
      reopen(s);
    });
    card.querySelector(".session-card-destroy")!.addEventListener("click", e => {
      e.stopPropagation();
      destroy(s);
    });
    // Drag-to-move on the dedicated handle so clicks on buttons still work.
    const handle = card.querySelector<HTMLElement>(".session-card-drag")!;
    let startX = 0, startY = 0, origX = 0, origY = 0;
    handle.addEventListener("mousedown", e => {
      e.preventDefault();
      startX = e.clientX; startY = e.clientY;
      origX = parseInt(card.style.left); origY = parseInt(card.style.top);
      const move = (ev: MouseEvent) => {
        const nx = Math.max(0, Math.min(window.innerWidth - SESSION_CARD_WIDTH, origX + ev.clientX - startX));
        const ny = Math.max(0, Math.min(window.innerHeight - SESSION_CARD_HEIGHT, origY + ev.clientY - startY));
        card.style.left = `${nx}px`;
        card.style.top = `${ny}px`;
      };
      const up = () => {
        document.removeEventListener("mousemove", move);
        document.removeEventListener("mouseup", up);
        // Snap to whichever edge (left/right) the card is closer to.
        let nx = parseInt(card.style.left);
        const ny = parseInt(card.style.top);
        const centerX = nx + SESSION_CARD_WIDTH / 2;
        if (centerX < window.innerWidth / 2) nx = SNAP_MARGIN;
        else nx = window.innerWidth - SESSION_CARD_WIDTH - SNAP_MARGIN;
        card.style.left = `${nx}px`;
        saveCardState(s.session_id, { x: nx, y: ny });
      };
      document.addEventListener("mousemove", move);
      document.addEventListener("mouseup", up);
    });
  });
}

// ─── Workspaces screen ─────────────────────────────────────────────

async function showWorkspaces() {
  let workspaces: Workspace[] = [];
  let sessions: Session[] = [];
  let favs: string[] = [];
  try {
    [workspaces, sessions, favs] = await Promise.all([
      invoke<Workspace[]>("list_workspaces"),
      invoke<Session[]>("list_sessions"),
      invoke<string[]>("list_favorites").catch(() => [] as string[]),
    ]);
  } catch (e) {
    toast("Erreur : " + e);
  }
  favoriteIds = new Set(favs);

  // Sort favorites first, then alphabetical by friendly_name.
  workspaces.sort((a, b) => {
    const af = favoriteIds.has(a.image_id) ? 0 : 1;
    const bf = favoriteIds.has(b.image_id) ? 0 : 1;
    if (af !== bf) return af - bf;
    return (a.friendly_name || a.name).localeCompare(b.friendly_name || b.name);
  });

  const sessionsByWs = new Map<string, Session>();
  for (const s of sessions) {
    const wsId = s.image?.image_id;
    if (wsId) sessionsByWs.set(wsId, s);
  }

  const tiles = workspaces.length
    ? `<div class="app-dock-tiles">
        ${workspaces.map(ws => {
          const name = ws.friendly_name || ws.name || ws.image_id;
          const subtitle = ws.default_category || ws.categories?.[0] || "";
          const src = imgSrc(ws.image_src);
          const running = sessionsByWs.has(ws.image_id);
          const isFav = favoriteIds.has(ws.image_id);
          return `
            <button class="ws-tile" data-ws="${escape(ws.image_id)}">
              <span class="ws-fav ${isFav ? "active" : ""}" data-fav="${escape(ws.image_id)}" title="${isFav ? "Retirer des favoris" : "Ajouter aux favoris"}">
                <svg viewBox="0 0 24 24" width="14" height="14" fill="${isFav ? "currentColor" : "none"}" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
                  <polygon points="12 2 15.09 8.26 22 9.27 17 14.14 18.18 21.02 12 17.77 5.82 21.02 7 14.14 2 9.27 8.91 8.26 12 2"/>
                </svg>
              </span>
              ${running ? `<span class="ws-running-dot" title="Session active"></span>` : ""}
              ${src ? `<img class="ws-icon" src="${escape(src)}" alt="${escape(name)}" />` : ""}
              <div class="ws-info">
                <p class="ws-name">${escape(name)}</p>
                <p class="ws-sub">${escape(subtitle)}</p>
              </div>
            </button>
          `;
        }).join("")}
      </div>`
    : `<div class="empty-dock">Aucun workspace disponible.</div>`;

  render(`
    ${topbar()}
    <div class="app-dock">${tiles}</div>
  `);

  wireUserMenu();

  // Render floating session cards for any running session.
  renderSessionStack(
    sessions,
    async s => {
      // Re-open uses the same flow as a fresh click: ask creds, then spawn.
      const wsName = s.image?.friendly_name || "Session";
      const creds = await askCredentials(wsName);
      if (!creds) return;
      try { await invoke("open_session", { sessionId: s.session_id, creds }); }
      catch (e) { toast("Erreur : " + e); }
    },
    async s => {
      try {
        await invoke("destroy_session", { sessionId: s.session_id });
        showWorkspaces();
      } catch (e) { toast("Erreur : " + e); }
    },
  );

  // Star buttons: toggle the favorite without re-fetching everything —
  // we update local state optimistically and re-render the tile's star.
  document.querySelectorAll<HTMLElement>(".ws-fav").forEach(star => {
    star.addEventListener("click", async e => {
      e.stopPropagation();
      const wsId = star.dataset.fav!;
      try {
        const now = await invoke<boolean>("toggle_favorite", { workspaceId: wsId });
        if (now) favoriteIds.add(wsId); else favoriteIds.delete(wsId);
        // Cheap path: re-render the workspaces screen so order updates too.
        showWorkspaces();
      } catch (err) {
        toast("Erreur favori : " + err);
      }
    });
  });

  document.querySelectorAll<HTMLButtonElement>(".ws-tile").forEach(btn => {
    btn.addEventListener("click", async e => {
      // Star clicks don't propagate (handled above with stopPropagation).
      const wsId = btn.dataset.ws!;
      const ws = workspaces.find(w => w.image_id === wsId);
      const wsName = ws?.friendly_name || ws?.name || wsId;
      const creds = await askCredentials(wsName);
      if (!creds) return;
      try {
        let session = sessionsByWs.get(wsId);
        if (!session) {
          session = await invoke<Session>("create_session", { workspaceId: wsId });
        }
        await invoke("open_session", { sessionId: session.session_id, creds });
      } catch (err) {
        toast("Erreur ouverture : " + err);
      }
    });
  });
}

async function boot() {
  await onOpenUrl(async urls => {
    for (const u of urls) {
      const url = new URL(u);
      const code = url.searchParams.get("code");
      const state = url.searchParams.get("state");
      if (code && state) {
        try {
          await invoke("login_complete", { code, state });
          pendingState = null;
          await loadIdentity();
          showWorkspaces();
        } catch (e) {
          toast("Échec login : " + e);
        }
      }
    }
  });

  let cfg: AppConfig | null = null;
  try { cfg = await invoke<AppConfig>("app_config"); } catch {}
  if (!cfg || !cfg.api_base) {
    // Generic .msi / .deb: first launch with no env-var override and no
    // persisted config — ask the operator's URL before anything else.
    showSetup();
    return;
  }
  (window as any).__OKLAVIER_BASE__ = cfg.api_base;

  const token = await invoke<string | null>("current_token");
  if (token) {
    await loadIdentity();
    showWorkspaces();
  } else {
    showLogin();
  }

  // Fire-and-forget update check. We don't block the UI on it — if a
  // new version is published by the operator the modal appears as soon
  // as the manifest fetch lands (typically <300ms). On a no-update or
  // a connectivity failure the call silently returns null.
  checkUpdate().catch(() => { /* swallow — update is best-effort */ });
}

interface UpdateInfo { version: string; current: string; notes?: string | null; }

async function checkUpdate() {
  const info = await invoke<UpdateInfo | null>("check_for_update");
  if (!info) return;
  showUpdateModal(info);
}

function showUpdateModal(info: UpdateInfo) {
  const modal = document.createElement("div");
  modal.className = "update-modal";
  modal.innerHTML = `
    <div class="update-modal-backdrop"></div>
    <div class="update-modal-card">
      <img class="update-modal-icon" src="/img/klogo.svg" alt="" />
      <h3>Mise à jour disponible</h3>
      <p class="update-modal-versions">
        Vous utilisez <code>${escape(info.current)}</code>, votre administrateur recommande <code>${escape(info.version)}</code>.
      </p>
      ${info.notes ? `<pre class="update-modal-notes">${escape(info.notes)}</pre>` : ""}
      <div class="update-modal-actions">
        <button type="button" class="btn-secondary" data-action="later">Plus tard</button>
        <button type="button" class="btn-primary" data-action="install">Installer maintenant</button>
      </div>
    </div>
  `;
  document.body.appendChild(modal);
  modal.querySelector('[data-action="later"]')!.addEventListener("click", () => modal.remove());
  modal.querySelector('[data-action="install"]')!.addEventListener("click", async () => {
    const card = modal.querySelector(".update-modal-card") as HTMLDivElement;
    card.classList.add("installing");
    card.querySelector("h3")!.textContent = "Installation…";
    try { await invoke("install_update"); }
    catch (e) { toast("Échec de la mise à jour : " + e); modal.remove(); }
  });
}

async function loadIdentity() {
  try {
    const token = await invoke<string | null>("current_token");
    if (!token) return;
    const payload = token.split(".")[1];
    if (!payload) return;
    const json = atob(payload.replace(/-/g, "+").replace(/_/g, "/"));
    const claims = JSON.parse(json);
    currentEmail = claims.email || null;
  } catch {
    currentEmail = null;
  }
}

boot().catch(err => {
  app.textContent = "Erreur démarrage : " + err;
});
