"use client";

import { useState } from "react";
import { Plus, KeyRound, Trash2, Copy, Check, ShieldCheck, AlertTriangle } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { DataTable } from "@/components/data-table";
import { ConfirmModal } from "@/components/confirm-modal";
import { useTranslation } from "@/lib/i18n";
import { useToast } from "@/components/toast";
import { useAPI, apiAction } from "@/lib/api";
import { ColumnDef } from "@tanstack/react-table";

interface ServiceAccount {
  id: string;
  name: string;
  key_tail: string;
  scopes: string[];
  workspace_ids: string[];
  created_by: string;
  created_at: string;
  last_used_at: string | null;
  revoked_at: string | null;
}

// The four scopes we ship with — they correspond to the
// middleware.RequireScope() calls wired in cmd/server/main.go.
// Operators can paste any string they want; this list is the UI hint,
// not an enforced whitelist (the server never validates against it).
const KNOWN_SCOPES = [
  { value: "workspaces:read", label: "Read workspaces" },
  { value: "sessions:read", label: "Read sessions" },
  { value: "sessions:create", label: "Create sessions" },
  { value: "sessions:destroy", label: "Destroy sessions" },
];

export default function ServiceAccountsPage() {
  const { t } = useTranslation();
  const toast = useToast();
  const { data, isLoading, mutate } = useAPI<{ service_accounts: ServiceAccount[] }>("/api/admin/service-accounts");
  const accounts = data?.service_accounts || [];

  // Create form state.
  const [showCreate, setShowCreate] = useState(false);
  const [name, setName] = useState("");
  const [scopes, setScopes] = useState<string[]>(["sessions:create", "sessions:read"]);
  const [creating, setCreating] = useState(false);

  // The just-minted key — the only time the operator sees it. Lives
  // in component state, never touches a cookie or localStorage.
  const [newKey, setNewKey] = useState<string | null>(null);
  const [copied, setCopied] = useState(false);

  // Revoke confirm.
  const [revokeTarget, setRevokeTarget] = useState<ServiceAccount | null>(null);
  const [revoking, setRevoking] = useState(false);

  function toggleScope(s: string) {
    setScopes((prev) => (prev.includes(s) ? prev.filter((x) => x !== s) : [...prev, s]));
  }

  async function handleCreate() {
    if (!name.trim()) return;
    setCreating(true);
    const res = await apiAction("/api/admin/service-accounts", "POST", {
      name: name.trim(),
      scopes,
      workspace_ids: [],
    });
    setCreating(false);
    if (!res.ok) {
      toast.error(res.data?.error || t("common.error"));
      return;
    }
    setShowCreate(false);
    setName("");
    setScopes(["sessions:create", "sessions:read"]);
    setNewKey(res.data.key);
    mutate();
  }

  async function confirmRevoke() {
    if (!revokeTarget) return;
    setRevoking(true);
    const res = await apiAction("/api/admin/service-accounts", "DELETE", { id: revokeTarget.id });
    setRevoking(false);
    if (res.ok) {
      toast.success(t("admin.service_accounts.revoked"));
    } else {
      toast.error(res.data?.error || t("common.error"));
    }
    setRevokeTarget(null);
    mutate();
  }

  function copyKey() {
    if (!newKey) return;
    navigator.clipboard.writeText(newKey);
    setCopied(true);
    setTimeout(() => setCopied(false), 2000);
  }

  const columns: ColumnDef<ServiceAccount>[] = [
    {
      accessorKey: "name",
      header: t("admin.service_accounts.name"),
      cell: ({ row }) => (
        <div>
          <p className="text-white font-medium">{row.original.name}</p>
          <code className="text-white/30 text-xs">…{row.original.key_tail}</code>
        </div>
      ),
    },
    {
      id: "scopes",
      header: t("admin.service_accounts.scopes"),
      cell: ({ row }) => (
        <div className="flex flex-wrap gap-1 max-w-md">
          {row.original.scopes.map((s) => (
            <code key={s} className="text-[10px] bg-oklavier-blue/10 text-oklavier-blue px-1.5 py-0.5 rounded">{s}</code>
          ))}
          {row.original.scopes.length === 0 && <span className="text-white/30 text-xs">—</span>}
        </div>
      ),
    },
    {
      id: "last_used",
      header: t("admin.service_accounts.last_used"),
      cell: ({ row }) => (
        <span className="text-white/40 text-xs">
          {row.original.last_used_at ? new Date(row.original.last_used_at).toLocaleString() : t("admin.service_accounts.never_used")}
        </span>
      ),
    },
    {
      id: "status",
      header: t("admin.service_accounts.status"),
      cell: ({ row }) =>
        row.original.revoked_at ? (
          <span className="inline-flex items-center gap-1 text-xs px-2 py-1 rounded-full bg-red-500/10 text-red-400">
            <AlertTriangle className="size-3" /> {t("admin.service_accounts.revoked_status")}
          </span>
        ) : (
          <span className="inline-flex items-center gap-1 text-xs px-2 py-1 rounded-full bg-green-500/10 text-green-400">
            <ShieldCheck className="size-3" /> {t("common.active")}
          </span>
        ),
    },
    {
      id: "actions",
      cell: ({ row }) =>
        row.original.revoked_at ? null : (
          <div className="flex items-center justify-end">
            <button
              onClick={() => setRevokeTarget(row.original)}
              className="p-2 rounded-lg text-red-400/40 hover:text-red-400 hover:bg-red-500/10 transition-colors"
              title={t("admin.service_accounts.revoke")}
            >
              <Trash2 className="size-4" />
            </button>
          </div>
        ),
    },
  ];

  return (
    <div>
      <div className="mb-6 flex items-center gap-3">
        <KeyRound className="size-6 text-oklavier-blue" />
        <div>
          <h1 className="text-2xl font-bold text-white">{t("admin.service_accounts.title")}</h1>
          <p className="text-white/50 text-sm">{t("admin.service_accounts.subtitle")}</p>
        </div>
      </div>

      <DataTable
        columns={columns}
        data={accounts}
        emptyMessage={t("admin.service_accounts.empty")}
        toolbar={
          <Button onClick={() => setShowCreate(true)} className="bg-oklavier-blue hover:bg-oklavier-purple">
            <Plus className="size-4 mr-2" /> {t("admin.service_accounts.create")}
          </Button>
        }
      />

      {/* Create modal */}
      {showCreate && (
        <div className="fixed inset-0 z-50 flex items-center justify-center">
          <div className="absolute inset-0 bg-black/50 backdrop-blur-sm" onClick={() => setShowCreate(false)} />
          <div className="relative z-50 w-full max-w-md bg-[#1a1f36] border border-white/10 rounded-2xl p-6 shadow-2xl">
            <h2 className="text-white text-xl font-semibold mb-5">{t("admin.service_accounts.create")}</h2>
            <div className="space-y-4">
              <div>
                <label className="text-white/60 text-sm mb-1 block">{t("admin.service_accounts.name")}</label>
                <Input
                  value={name}
                  onChange={(e) => setName(e.target.value)}
                  placeholder="crm-integration"
                  className="bg-[#2e3862]/80 border-white/10 text-white"
                />
              </div>
              <div>
                <label className="text-white/60 text-sm mb-2 block">{t("admin.service_accounts.scopes")}</label>
                <div className="space-y-1.5">
                  {KNOWN_SCOPES.map((s) => (
                    <label key={s.value} className="flex items-center gap-2 text-sm cursor-pointer">
                      <input
                        type="checkbox"
                        checked={scopes.includes(s.value)}
                        onChange={() => toggleScope(s.value)}
                        className="rounded border-white/20"
                      />
                      <code className="text-oklavier-blue/80 text-xs">{s.value}</code>
                      <span className="text-white/50 text-xs">— {s.label}</span>
                    </label>
                  ))}
                </div>
              </div>
            </div>
            <div className="flex gap-3 mt-6">
              <Button onClick={() => setShowCreate(false)} variant="outline" className="flex-1">{t("common.cancel")}</Button>
              <Button onClick={handleCreate} disabled={!name.trim() || creating} className="flex-1 bg-oklavier-blue hover:bg-oklavier-purple">
                {creating ? "..." : t("admin.service_accounts.create")}
              </Button>
            </div>
          </div>
        </div>
      )}

      {/* Just-minted key modal — one-shot reveal */}
      {newKey && (
        <div className="fixed inset-0 z-50 flex items-center justify-center">
          <div className="absolute inset-0 bg-black/50 backdrop-blur-sm" onClick={() => setNewKey(null)} />
          <div className="relative z-50 w-full max-w-xl bg-[#1a1f36] border border-white/10 rounded-2xl p-6 shadow-2xl">
            <div className="flex items-center gap-3 mb-2">
              <div className="size-10 rounded-xl bg-green-500/10 flex items-center justify-center">
                <KeyRound className="size-5 text-green-400" />
              </div>
              <div>
                <h2 className="text-white text-xl font-semibold">{t("admin.service_accounts.key_created")}</h2>
                <p className="text-white/40 text-sm">{t("admin.service_accounts.copy_now")}</p>
              </div>
            </div>
            <div className="mt-4 relative">
              <pre className="bg-[#0f1225] border border-white/10 rounded-lg p-4 text-xs text-green-400 font-mono overflow-x-auto break-all whitespace-pre-wrap">
                {newKey}
              </pre>
              <button
                onClick={copyKey}
                className="absolute top-2 right-2 p-2 rounded-lg bg-white/10 text-white/60 hover:text-white hover:bg-white/20 transition-colors"
              >
                {copied ? <Check className="size-4 text-green-400" /> : <Copy className="size-4" />}
              </button>
            </div>
            <div className="bg-yellow-500/10 border border-yellow-500/20 rounded-lg p-3 mt-4">
              <p className="text-yellow-300 text-xs flex items-start gap-2">
                <AlertTriangle className="size-4 shrink-0 mt-0.5" />
                <span>{t("admin.service_accounts.key_warning")}</span>
              </p>
            </div>
            <div className="flex justify-end mt-5">
              <Button onClick={() => setNewKey(null)} className="bg-oklavier-blue hover:bg-oklavier-purple">{t("common.close")}</Button>
            </div>
          </div>
        </div>
      )}

      <ConfirmModal
        open={!!revokeTarget}
        title={t("admin.service_accounts.confirm_revoke")}
        message={revokeTarget ? t("admin.service_accounts.confirm_revoke_msg", { name: revokeTarget.name }) : ""}
        confirmLabel={t("admin.service_accounts.revoke")}
        variant="danger"
        loading={revoking}
        onConfirm={confirmRevoke}
        onCancel={() => setRevokeTarget(null)}
      />

      {!data && isLoading && <p className="text-white/40 text-sm">{t("common.loading")}</p>}
    </div>
  );
}
