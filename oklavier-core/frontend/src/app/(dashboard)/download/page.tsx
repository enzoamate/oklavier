"use client";

import { useState } from "react";
import Link from "next/link";
import { ArrowLeft, Download, Apple, Monitor as Linux } from "lucide-react";
import { useTranslation } from "@/lib/i18n";

/*
 * Static download page for Oklavier Desktop. We don't bake the actual
 * binary URLs into the build because they get rebuilt by the CI release
 * job — operators can point to their own mirror via NEXT_PUBLIC_OKLAVIER_DESKTOP_BASE.
 * Default points at the GitHub releases mirror for upstream builds; you
 * can override per-deployment.
 *
 * The button labelled with the OS the visitor is running renders first
 * and a bit bigger, so a Windows user lands on the right link without
 * thinking. Other OSes still show, so a notary can grab the macOS DMG
 * from a Windows machine to send to a colleague.
 */

type OS = "windows" | "macos" | "linux";

interface Asset {
  os: OS;
  label: string;
  ext: string;
  Icon: React.ComponentType<{ className?: string }>;
  href: string;
  hint?: string;
}

function detectOS(): OS | null {
  if (typeof navigator === "undefined") return null;
  const ua = navigator.userAgent.toLowerCase();
  if (ua.includes("windows")) return "windows";
  if (ua.includes("mac")) return "macos";
  if (ua.includes("linux")) return "linux";
  return null;
}

// Stub icon to satisfy the per-asset Icon prop without pulling another lib.
function WindowsIcon({ className }: { className?: string }) {
  return (
    <svg viewBox="0 0 24 24" className={className} fill="currentColor">
      <path d="M3 5.5l8-1.1v8H3v-6.9zM3 12.5h8v8.1l-8-1.1v-7zM12 4.3L21 3v9.4h-9V4.3zM12 13.4h9V21l-9-1.3v-6.3z" />
    </svg>
  );
}

// The frontend now points at the local Oklavier API by default —
// the backend lazy-caches binaries on its PVC so users on
// air-gapped / restricted-egress clusters can still download. The
// env var override stays for the rare op who wants to bypass the
// proxy and link straight to GitHub releases.
const BASE =
  process.env.NEXT_PUBLIC_OKLAVIER_DESKTOP_BASE ||
  "/api/desktop/download";

// OS slugs match the backend's desktopSlugs map. The backend
// resolves them to the actual Tauri-bundle asset name at each
// release — the URL stays stable across version bumps.
const ASSETS: Asset[] = [
  {
    os: "windows",
    label: "Windows 10 / 11",
    ext: "MSI 64-bit",
    Icon: WindowsIcon,
    href: `${BASE}/windows`,
    hint: "Signature SmartScreen en cours de réputation",
  },
  {
    os: "macos",
    label: "macOS 12+",
    ext: "DMG Apple Silicon",
    Icon: Apple,
    href: `${BASE}/macos`,
    hint: "Compatible Intel via Rosetta",
  },
  {
    os: "linux",
    label: "Linux",
    ext: "DEB",
    Icon: Linux,
    href: `${BASE}/linux-deb`,
    hint: "Ubuntu 22.04+, Debian 12+",
  },
];

export default function DownloadPage() {
  const { t } = useTranslation();
  const [os] = useState<OS | null>(detectOS());

  const primary = ASSETS.find(a => a.os === os) ?? ASSETS[0];
  const secondary = ASSETS.filter(a => a !== primary);

  return (
    <div className="min-h-screen bg-[#0e1226] text-white">
      <div className="max-w-3xl mx-auto px-6 py-12">
        <Link
          href="/workspaces"
          className="inline-flex items-center gap-2 text-white/60 hover:text-white text-sm mb-8"
        >
          <ArrowLeft className="size-4" />
          {t("download.back") || "Retour aux workspaces"}
        </Link>

        <h1 className="text-3xl font-bold mb-2">
          {t("download.title") || "Oklavier Desktop"}
        </h1>
        <p className="text-white/60 mb-10 max-w-xl">
          {t("download.subtitle") ||
            "Le client natif débloque la redirection des cartes à puce, des périphériques USB et le multi-écran — fonctionnalités impossibles depuis le navigateur."}
        </p>

        {/* Primary OS card — sized for direct download */}
        <a
          href={primary.href}
          className="block bg-gradient-to-r from-oklavier-blue/20 to-oklavier-blue/5 border border-oklavier-blue/40 rounded-2xl p-8 hover:from-oklavier-blue/30 hover:to-oklavier-blue/10 transition-colors group"
        >
          <div className="flex items-center gap-6">
            <primary.Icon className="size-12 text-white/90 shrink-0" />
            <div className="flex-1">
              <p className="text-xl font-semibold">
                {t("download.button_primary") || "Télécharger pour"} {primary.label}
              </p>
              <p className="text-white/50 text-sm">{primary.ext}</p>
              {primary.hint && (
                <p className="text-white/40 text-xs mt-1">{primary.hint}</p>
              )}
            </div>
            <div className="size-12 rounded-full bg-oklavier-blue flex items-center justify-center text-white shrink-0 group-hover:scale-105 transition-transform">
              <Download className="size-5" />
            </div>
          </div>
        </a>

        {/* Secondary OS cards */}
        <div className="grid grid-cols-1 sm:grid-cols-2 gap-3 mt-4">
          {secondary.map(a => (
            <a
              key={a.os}
              href={a.href}
              className="bg-white/5 border border-white/10 rounded-xl p-4 hover:bg-white/10 transition-colors flex items-center gap-4"
            >
              <a.Icon className="size-7 text-white/70 shrink-0" />
              <div className="flex-1">
                <p className="text-sm font-medium">{a.label}</p>
                <p className="text-white/40 text-xs">{a.ext}</p>
              </div>
              <Download className="size-4 text-white/40 shrink-0" />
            </a>
          ))}
        </div>

        {/* Feature compare table */}
        <div className="mt-12">
          <h2 className="text-lg font-semibold mb-4">
            {t("download.compare_title") || "Pourquoi installer le client ?"}
          </h2>
          <div className="bg-white/5 border border-white/10 rounded-xl overflow-hidden">
            <table className="w-full text-sm">
              <thead className="bg-white/5 text-white/60 text-xs uppercase">
                <tr>
                  <th className="text-left px-4 py-3">Fonctionnalité</th>
                  <th className="text-center px-4 py-3">Navigateur</th>
                  <th className="text-center px-4 py-3">Desktop</th>
                </tr>
              </thead>
              <tbody>
                {[
                  ["Affichage du bureau distant", true, true],
                  ["Clavier / souris", true, true],
                  ["Presse-papiers texte", true, true],
                  ["Cartes à puce / YubiKey PIV", false, true],
                  ["Périphériques USB", false, true],
                  ["Multi-écran", false, true],
                  ["Imprimantes locales", "PDF only", true],
                  ["Audio bidirectionnel", "limité", true],
                ].map(([label, browser, desk], i) => (
                  <tr
                    key={i}
                    className="border-t border-white/5 hover:bg-white/5"
                  >
                    <td className="px-4 py-2.5">{label as string}</td>
                    <td className="text-center px-4 py-2.5">
                      {browser === true ? (
                        <span className="text-emerald-400">✓</span>
                      ) : browser === false ? (
                        <span className="text-red-400/60">✗</span>
                      ) : (
                        <span className="text-amber-400/80 text-xs">{browser}</span>
                      )}
                    </td>
                    <td className="text-center px-4 py-2.5">
                      {desk === true ? (
                        <span className="text-emerald-400">✓</span>
                      ) : (
                        <span className="text-amber-400/80 text-xs">{desk}</span>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </div>

        <p className="text-white/30 text-xs mt-8">
          {t("download.legal") ||
            "Le client est open-source (Apache 2.0). Vérifiez la signature avant installation en environnement professionnel."}
        </p>
      </div>
    </div>
  );
}
