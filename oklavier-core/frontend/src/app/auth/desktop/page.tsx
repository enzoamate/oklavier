"use client";

import { Suspense, useEffect, useState } from "react";
import { useSearchParams } from "next/navigation";
import { useSession } from "@/lib/auth-client";
import { authFetch } from "@/lib/auth-fetch";
import { useTranslation } from "@/lib/i18n";

/*
 * Consent page for the Oklavier Desktop OAuth broker.
 *
 * The Tauri client opens the user's default browser at:
 *   /auth/desktop?state=...&code_challenge=...&code_challenge_method=S256
 *                &redirect_uri=oklavier://auth-callback
 *
 * - If the user isn't logged in we bounce through /login first so they
 *   land back here after Keycloak SSO completes.
 * - Once authenticated we POST the params to /api/auth/desktop/authorize,
 *   receive a short-lived code, and jump to the oklavier:// URL so the
 *   OS routes it back to the running Tauri app. The Tauri app then
 *   exchanges the code for tokens via /api/auth/desktop/token.
 *
 * We deliberately keep this UI minimal: title, what's being authorized,
 * Allow / Cancel. No expandable details, no extra prompts — this isn't
 * a third-party app, it's our own desktop client signing into our own
 * API, so the consent is mostly belt-and-braces.
 */

function DesktopAuthInner() {
  const { t } = useTranslation();
  const params = useSearchParams();
  const { data: session, isPending } = useSession();
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  const state = params.get("state") || "";
  const codeChallenge = params.get("code_challenge") || "";
  const codeChallengeMethod = params.get("code_challenge_method") || "";
  const redirectUri = params.get("redirect_uri") || "";

  // Bounce unauthenticated users through /login with a return path back
  // to this URL (search params and all).
  useEffect(() => {
    if (!isPending && !session) {
      const here = typeof window !== "undefined" ? window.location.pathname + window.location.search : "";
      window.location.href = `/login?return=${encodeURIComponent(here)}`;
    }
  }, [isPending, session]);

  // Sanity-check the incoming params before showing the consent button.
  const paramsOk =
    state.length > 0 &&
    codeChallenge.length > 0 &&
    codeChallengeMethod === "S256" &&
    redirectUri.startsWith("oklavier://");

  async function allow() {
    setBusy(true);
    setError(null);
    try {
      const q = new URLSearchParams({
        state,
        code_challenge: codeChallenge,
        code_challenge_method: codeChallengeMethod,
        redirect_uri: redirectUri,
      });
      const r = await authFetch(`/api/auth/desktop/authorize?${q.toString()}`);
      if (!r.ok) {
        const j = await r.json().catch(() => ({}));
        throw new Error(j.error_message || `HTTP ${r.status}`);
      }
      const { redirect_to } = (await r.json()) as { redirect_to: string };
      // Hop to the oklavier:// URL. The OS routes it back to the
      // running Tauri app; the browser tab is left behind on a
      // confirmation message.
      window.location.href = redirect_to;
      setTimeout(() => setBusy(false), 8000);
    } catch (e) {
      setError((e as Error).message);
      setBusy(false);
    }
  }

  if (isPending || !session) {
    return (
      <div className="min-h-screen bg-[#0e1226] text-white flex items-center justify-center">
        <p className="text-white/40 text-sm">{t("auth.redirecting") || "Redirection..."}</p>
      </div>
    );
  }

  return (
    <div className="min-h-screen bg-[#0e1226] text-white flex items-center justify-center p-6">
      <div className="max-w-md w-full bg-white/5 border border-white/10 rounded-2xl p-8">
        <div className="size-12 rounded-lg bg-gradient-to-br from-oklavier-blue to-emerald-400 mb-5" />
        <h1 className="text-xl font-bold mb-2">
          {t("auth.desktop_title") || "Connecter Oklavier Desktop"}
        </h1>
        <p className="text-white/60 text-sm mb-6">
          {t("auth.desktop_body") ||
            "L’application Oklavier Desktop a besoin d’accéder à vos workspaces."}
        </p>

        {!paramsOk && (
          <div className="bg-red-500/10 border border-red-500/30 text-red-300 text-xs rounded p-3 mb-4">
            {t("auth.desktop_bad_params") ||
              "Lien d’autorisation invalide. Relancez la connexion depuis l’application Desktop."}
          </div>
        )}
        {error && (
          <div className="bg-red-500/10 border border-red-500/30 text-red-300 text-xs rounded p-3 mb-4">
            {error}
          </div>
        )}

        <div className="text-xs text-white/40 mb-6 space-y-1 font-mono">
          <div>connecté en tant que : <span className="text-white/70">{session.user?.email}</span></div>
          <div>application : Oklavier Desktop</div>
        </div>

        <div className="flex gap-3">
          <button
            onClick={() => window.close()}
            className="flex-1 py-2.5 rounded-lg border border-white/10 text-white/70 hover:bg-white/5 text-sm"
          >
            {t("auth.cancel") || "Annuler"}
          </button>
          <button
            onClick={allow}
            disabled={!paramsOk || busy}
            className="flex-1 py-2.5 rounded-lg bg-gradient-to-r from-oklavier-blue to-emerald-400 text-white text-sm font-semibold disabled:opacity-50"
          >
            {busy ? (t("auth.desktop_redirecting") || "Redirection...") : (t("auth.desktop_allow") || "Autoriser")}
          </button>
        </div>
      </div>
    </div>
  );
}

export default function DesktopAuthPage() {
  // useSearchParams must be inside Suspense for Next 14+ App Router.
  return (
    <Suspense fallback={<div className="min-h-screen bg-[#0e1226]" />}>
      <DesktopAuthInner />
    </Suspense>
  );
}
