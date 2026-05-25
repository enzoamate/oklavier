"use client";

import { useState } from "react";
import { Plus, Trash2, Webhook, Copy, Check, CheckCircle, XCircle, AlertTriangle } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { DataTable } from "@/components/data-table";
import { ConfirmModal } from "@/components/confirm-modal";
import { useTranslation } from "@/lib/i18n";
import { useToast } from "@/components/toast";
import { useAPI, apiAction } from "@/lib/api";
import { ColumnDef } from "@tanstack/react-table";

interface Subscription {
  id: string;
  name: string;
  url: string;
  events: string[];
  active: boolean;
  created_by: string;
  created_at: string;
}

// The event types the server emits. Must stay in sync with
// oklavier-core/backend/internal/webhooks/webhooks.go.
const KNOWN_EVENTS = [
  { value: "session.created", label: "Session created" },
  { value: "session.ended", label: "Session ended (TTL expired)" },
  { value: "session.destroyed", label: "Session destroyed" },
];

export default function WebhooksPage() {
  const { t } = useTranslation();
  const toast = useToast();
  const { data, isLoading, mutate } = useAPI<{ subscriptions: Subscription[] }>("/api/admin/webhooks");
  const subs = data?.subscriptions || [];

  // Create form.
  const [showCreate, setShowCreate] = useState(false);
  const [name, setName] = useState("");
  const [url, setUrl] = useState("");
  const [events, setEvents] = useState<string[]>(["session.created"]);
  const [creating, setCreating] = useState(false);

  // Returned secret — shown ONCE after creation.
  const [secret, setSecret] = useState<string | null>(null);
  const [copied, setCopied] = useState(false);

  // Delete confirm.
  const [deleteTarget, setDeleteTarget] = useState<Subscription | null>(null);

  function toggleEvent(e: string) {
    setEvents((prev) => (prev.includes(e) ? prev.filter((x) => x !== e) : [...prev, e]));
  }

  async function handleCreate() {
    if (!name.trim() || !url.trim() || events.length === 0) return;
    setCreating(true);
    const res = await apiAction("/api/admin/webhooks", "POST", {
      name: name.trim(),
      url: url.trim(),
      events,
      secret: "", // server auto-generates if empty
    });
    setCreating(false);
    if (!res.ok) {
      toast.error(res.data?.error || t("common.error"));
      return;
    }
    setShowCreate(false);
    setName("");
    setUrl("");
    setEvents(["session.created"]);
    setSecret(res.data.secret);
    mutate();
  }

  async function toggleActive(sub: Subscription) {
    const res = await apiAction("/api/admin/webhooks", "PATCH", {
      id: sub.id,
      name: sub.name,
      url: sub.url,
      events: sub.events,
      active: !sub.active,
    });
    if (res.ok) {
      toast.success(t("admin.webhooks.toggled"));
      mutate();
    } else {
      toast.error(t("common.error"));
    }
  }

  async function confirmDelete() {
    if (!deleteTarget) return;
    const res = await apiAction("/api/admin/webhooks", "DELETE", { id: deleteTarget.id });
    if (res.ok) {
      toast.success(t("admin.webhooks.deleted"));
      mutate();
    } else {
      toast.error(t("common.error"));
    }
    setDeleteTarget(null);
  }

  function copySecret() {
    if (!secret) return;
    navigator.clipboard.writeText(secret);
    setCopied(true);
    setTimeout(() => setCopied(false), 2000);
  }

  const columns: ColumnDef<Subscription>[] = [
    {
      accessorKey: "name",
      header: t("admin.webhooks.name"),
      cell: ({ row }) => (
        <div>
          <p className="text-white font-medium">{row.original.name}</p>
          <code className="text-white/40 text-xs break-all">{row.original.url}</code>
        </div>
      ),
    },
    {
      id: "events",
      header: t("admin.webhooks.events"),
      cell: ({ row }) => (
        <div className="flex flex-wrap gap-1 max-w-md">
          {row.original.events.map((e) => (
            <code key={e} className="text-[10px] bg-oklavier-blue/10 text-oklavier-blue px-1.5 py-0.5 rounded">{e}</code>
          ))}
        </div>
      ),
    },
    {
      id: "active",
      header: t("admin.webhooks.status"),
      cell: ({ row }) => (
        <button
          onClick={() => toggleActive(row.original)}
          className={`inline-flex items-center gap-1 text-xs px-2 py-1 rounded-full transition-colors ${
            row.original.active
              ? "bg-green-500/10 text-green-400 hover:bg-green-500/20"
              : "bg-white/5 text-white/40 hover:bg-white/10"
          }`}
        >
          {row.original.active ? <CheckCircle className="size-3" /> : <XCircle className="size-3" />}
          {row.original.active ? t("common.active") : t("admin.webhooks.paused")}
        </button>
      ),
    },
    {
      id: "actions",
      cell: ({ row }) => (
        <div className="flex items-center justify-end">
          <button
            onClick={() => setDeleteTarget(row.original)}
            className="p-2 rounded-lg text-red-400/40 hover:text-red-400 hover:bg-red-500/10 transition-colors"
            title={t("common.delete")}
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
        <Webhook className="size-6 text-oklavier-blue" />
        <div>
          <h1 className="text-2xl font-bold text-white">{t("admin.webhooks.title")}</h1>
          <p className="text-white/50 text-sm">{t("admin.webhooks.subtitle")}</p>
        </div>
      </div>

      <DataTable
        columns={columns}
        data={subs}
        emptyMessage={t("admin.webhooks.empty")}
        toolbar={
          <Button onClick={() => setShowCreate(true)} className="bg-oklavier-blue hover:bg-oklavier-purple">
            <Plus className="size-4 mr-2" /> {t("admin.webhooks.create")}
          </Button>
        }
      />

      {/* Create modal */}
      {showCreate && (
        <div className="fixed inset-0 z-50 flex items-center justify-center">
          <div className="absolute inset-0 bg-black/50 backdrop-blur-sm" onClick={() => setShowCreate(false)} />
          <div className="relative z-50 w-full max-w-md bg-[#1a1f36] border border-white/10 rounded-2xl p-6 shadow-2xl">
            <h2 className="text-white text-xl font-semibold mb-5">{t("admin.webhooks.create")}</h2>
            <div className="space-y-4">
              <div>
                <label className="text-white/60 text-sm mb-1 block">{t("admin.webhooks.name")}</label>
                <Input value={name} onChange={(e) => setName(e.target.value)} placeholder="slack-alerts" className="bg-[#2e3862]/80 border-white/10 text-white" />
              </div>
              <div>
                <label className="text-white/60 text-sm mb-1 block">{t("admin.webhooks.url")}</label>
                <Input value={url} onChange={(e) => setUrl(e.target.value)} placeholder="https://hooks.slack.com/services/…" className="bg-[#2e3862]/80 border-white/10 text-white" />
                <p className="text-white/30 text-xs mt-1">{t("admin.webhooks.url_help")}</p>
              </div>
              <div>
                <label className="text-white/60 text-sm mb-2 block">{t("admin.webhooks.events")}</label>
                <div className="space-y-1.5">
                  {KNOWN_EVENTS.map((e) => (
                    <label key={e.value} className="flex items-center gap-2 text-sm cursor-pointer">
                      <input
                        type="checkbox"
                        checked={events.includes(e.value)}
                        onChange={() => toggleEvent(e.value)}
                        className="rounded border-white/20"
                      />
                      <code className="text-oklavier-blue/80 text-xs">{e.value}</code>
                      <span className="text-white/50 text-xs">— {e.label}</span>
                    </label>
                  ))}
                </div>
              </div>
            </div>
            <div className="flex gap-3 mt-6">
              <Button onClick={() => setShowCreate(false)} variant="outline" className="flex-1">{t("common.cancel")}</Button>
              <Button onClick={handleCreate} disabled={!name.trim() || !url.trim() || events.length === 0 || creating} className="flex-1 bg-oklavier-blue hover:bg-oklavier-purple">
                {creating ? "..." : t("admin.webhooks.create")}
              </Button>
            </div>
          </div>
        </div>
      )}

      {/* Secret reveal */}
      {secret && (
        <div className="fixed inset-0 z-50 flex items-center justify-center">
          <div className="absolute inset-0 bg-black/50 backdrop-blur-sm" onClick={() => setSecret(null)} />
          <div className="relative z-50 w-full max-w-xl bg-[#1a1f36] border border-white/10 rounded-2xl p-6 shadow-2xl">
            <div className="flex items-center gap-3 mb-2">
              <div className="size-10 rounded-xl bg-green-500/10 flex items-center justify-center">
                <Webhook className="size-5 text-green-400" />
              </div>
              <div>
                <h2 className="text-white text-xl font-semibold">{t("admin.webhooks.secret_created")}</h2>
                <p className="text-white/40 text-sm">{t("admin.webhooks.copy_now")}</p>
              </div>
            </div>
            <div className="mt-4 relative">
              <pre className="bg-[#0f1225] border border-white/10 rounded-lg p-4 text-xs text-green-400 font-mono overflow-x-auto break-all whitespace-pre-wrap">
                {secret}
              </pre>
              <button
                onClick={copySecret}
                className="absolute top-2 right-2 p-2 rounded-lg bg-white/10 text-white/60 hover:text-white hover:bg-white/20 transition-colors"
              >
                {copied ? <Check className="size-4 text-green-400" /> : <Copy className="size-4" />}
              </button>
            </div>
            <div className="bg-yellow-500/10 border border-yellow-500/20 rounded-lg p-3 mt-4">
              <p className="text-yellow-300 text-xs flex items-start gap-2">
                <AlertTriangle className="size-4 shrink-0 mt-0.5" />
                <span>{t("admin.webhooks.secret_warning")}</span>
              </p>
            </div>
            <div className="bg-oklavier-blue/5 border border-oklavier-blue/20 rounded-lg p-3 mt-3">
              <p className="text-white/60 text-xs leading-relaxed font-mono">
                X-Oklavier-Signature: sha256=HMAC_SHA256(secret, body)
              </p>
            </div>
            <div className="flex justify-end mt-5">
              <Button onClick={() => setSecret(null)} className="bg-oklavier-blue hover:bg-oklavier-purple">{t("common.close")}</Button>
            </div>
          </div>
        </div>
      )}

      <ConfirmModal
        open={!!deleteTarget}
        title={t("admin.webhooks.confirm_delete")}
        message={deleteTarget ? t("admin.webhooks.confirm_delete_msg", { name: deleteTarget.name }) : ""}
        confirmLabel={t("common.delete")}
        variant="danger"
        onConfirm={confirmDelete}
        onCancel={() => setDeleteTarget(null)}
      />

      {!data && isLoading && <p className="text-white/40 text-sm">{t("common.loading")}</p>}
    </div>
  );
}
