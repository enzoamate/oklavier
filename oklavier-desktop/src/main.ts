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
  id: string;
  name: string;
  friendly_name?: string;
  image_src?: string;
}

interface Session {
  session_id: string;
  workspace_id?: string;
  operational_status: string;
}

const app = document.getElementById("app")!;
let pendingState: string | null = null;

function render(html: string) {
  app.innerHTML = html;
}

function header(who?: string) {
  return `
    <header>
      <div class="logo"></div>
      <div class="title">Oklavier Desktop</div>
      <div class="spacer"></div>
      ${who ? `<div class="who">${escape(who)}</div>` : ""}
      ${who ? `<button id="logout">Déconnexion</button>` : ""}
    </header>
  `;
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

async function showLogin() {
  render(`
    ${header()}
    <div class="login">
      <h2>Connexion à Oklavier</h2>
      <p>Vous serez redirigé vers votre fournisseur SSO.</p>
      <button class="btn-primary" id="login">Se connecter via SSO</button>
    </div>
  `);
  document.getElementById("login")!.addEventListener("click", async () => {
    try {
      const { state, auth_url } = await invoke<{ state: string; auth_url: string }>(
        "login_start",
      );
      pendingState = state;
      await openUrl(auth_url);
    } catch (e) {
      toast("Échec login : " + e);
    }
  });
}

async function showWorkspaces() {
  let workspaces: Workspace[] = [];
  let sessions: Session[] = [];
  try {
    [workspaces, sessions] = await Promise.all([
      invoke<Workspace[]>("list_workspaces"),
      invoke<Session[]>("list_sessions"),
    ]);
  } catch (e) {
    toast("Erreur : " + e);
  }

  const sessionsByWs = new Map<string, Session>();
  for (const s of sessions) {
    if (s.workspace_id) sessionsByWs.set(s.workspace_id, s);
  }

  const cards = workspaces.length
    ? workspaces.map(ws => `
        <div class="ws-card">
          <h3>${escape(ws.friendly_name || ws.name)}</h3>
          <div class="meta">${escape(ws.id)}</div>
          <button data-ws="${escape(ws.id)}" data-running="${sessionsByWs.has(ws.id) ? "1" : ""}">
            ${sessionsByWs.has(ws.id) ? "Ouvrir" : "Démarrer"}
          </button>
        </div>
      `).join("")
    : '<div class="empty">Aucun workspace disponible.</div>';

  render(`
    ${header("Connecté")}
    <div class="workspaces">${cards}</div>
  `);

  document.getElementById("logout")!.addEventListener("click", async () => {
    await invoke("logout");
    showLogin();
  });

  document.querySelectorAll<HTMLButtonElement>(".ws-card button").forEach(btn => {
    btn.addEventListener("click", async () => {
      const wsId = btn.dataset.ws!;
      try {
        let session = sessionsByWs.get(wsId);
        if (!session) {
          session = await invoke<Session>("create_session", { workspaceId: wsId });
        }
        await invoke("open_session", { sessionId: session.session_id });
      } catch (e) {
        toast("Erreur ouverture : " + e);
      }
    });
  });
}

async function boot() {
  // Listen for the OIDC callback (oklavier://auth-callback?...) routed
  // back into this process by the OS via tauri-plugin-deep-link.
  await onOpenUrl(async urls => {
    for (const u of urls) {
      const url = new URL(u);
      const code = url.searchParams.get("code");
      const state = url.searchParams.get("state");
      if (code && state && state === pendingState) {
        try {
          await invoke("login_complete", { code, state });
          pendingState = null;
          showWorkspaces();
        } catch (e) {
          toast("Échec login : " + e);
        }
      }
    }
  });

  // Touch the config so any startup error surfaces immediately.
  await invoke<AppConfig>("app_config");

  // Already-logged-in users skip the login screen.
  const token = await invoke<string | null>("current_token");
  if (token) {
    showWorkspaces();
  } else {
    showLogin();
  }
}

boot().catch(err => {
  app.textContent = "Erreur démarrage : " + err;
});
