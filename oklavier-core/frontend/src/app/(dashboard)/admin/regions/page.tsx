"use client";

import { Globe2, CheckCircle, Clock, XCircle, Server } from "lucide-react";
import { useTranslation } from "@/lib/i18n";
import { useAPI } from "@/lib/api";

interface Agent {
  id: string;
  name: string;
  region: string;
  namespace: string;
  status: string;
  last_heartbeat: string;
  gateway_hostname: string;
  gateway_loadbalancer_ip: string;
  gateway_state: string;
}

interface RegionRow {
  region: string;
  agents: Agent[];
  enrolled: number;
  pending: number;
  hostnames: string[]; // distinct gateway hostnames in the region
}

function groupByRegion(agents: Agent[]): RegionRow[] {
  const map = new Map<string, RegionRow>();
  for (const a of agents) {
    const region = a.region || "default";
    let row = map.get(region);
    if (!row) {
      row = { region, agents: [], enrolled: 0, pending: 0, hostnames: [] };
      map.set(region, row);
    }
    row.agents.push(a);
    if (a.gateway_hostname && a.gateway_state === "ready") {
      row.enrolled += 1;
      if (!row.hostnames.includes(a.gateway_hostname)) row.hostnames.push(a.gateway_hostname);
    } else {
      row.pending += 1;
    }
  }
  return Array.from(map.values()).sort((a, b) => a.region.localeCompare(b.region));
}

function isAlive(a: Agent) {
  return a.last_heartbeat && Date.now() - new Date(a.last_heartbeat).getTime() < 60000;
}

export default function RegionsPage() {
  const { t } = useTranslation();
  const { data, isLoading } = useAPI<{ agents: Agent[] }>(
    "/api/admin/agents?per_page=1000",
    { refreshInterval: 30000 },
  );
  const agents = data?.agents || [];
  const regions = groupByRegion(agents);

  return (
    <div>
      <div className="mb-6 flex items-center gap-3">
        <Globe2 className="size-6 text-oklavier-blue" />
        <div>
          <h1 className="text-2xl font-bold text-white">{t("admin.regions.title")}</h1>
          <p className="text-white/50 text-sm">{t("admin.regions.subtitle")}</p>
        </div>
      </div>

      {isLoading && (
        <p className="text-white/40 text-sm">{t("common.loading")}</p>
      )}

      {!isLoading && regions.length === 0 && (
        <p className="text-white/40 text-sm">{t("admin.regions.empty")}</p>
      )}

      <div className="space-y-4">
        {regions.map((r) => (
          <div key={r.region} className="bg-[#1a1f36] border border-white/10 rounded-2xl p-5">
            <div className="flex items-center justify-between mb-4">
              <div className="flex items-center gap-3">
                <span className="text-white font-semibold text-lg">{r.region}</span>
                <span className="text-xs bg-oklavier-blue/20 text-oklavier-blue px-2 py-0.5 rounded-full">
                  {r.agents.length} {t("admin.regions.agents")}
                </span>
              </div>
              <div className="flex items-center gap-2 text-xs">
                <span className="inline-flex items-center gap-1 text-green-400 bg-green-500/10 px-2 py-1 rounded-full">
                  <CheckCircle className="size-3" /> {r.enrolled} {t("admin.regions.enrolled")}
                </span>
                {r.pending > 0 && (
                  <span className="inline-flex items-center gap-1 text-yellow-400 bg-yellow-500/10 px-2 py-1 rounded-full">
                    <Clock className="size-3" /> {r.pending} {t("admin.regions.pending")}
                  </span>
                )}
              </div>
            </div>

            {r.hostnames.length > 0 && (
              <div className="mb-3">
                <p className="text-white/40 text-xs uppercase tracking-wider mb-1">
                  {t("admin.regions.gateway_hostnames")}
                </p>
                <div className="flex flex-wrap gap-2">
                  {r.hostnames.map((h) => (
                    <code key={h} className="text-xs text-oklavier-blue bg-oklavier-blue/10 px-2 py-1 rounded">
                      {h}
                    </code>
                  ))}
                </div>
              </div>
            )}

            <div className="border-t border-white/5 pt-3 mt-2">
              <p className="text-white/40 text-xs uppercase tracking-wider mb-2">
                {t("admin.regions.agents_in_region")}
              </p>
              <div className="grid gap-2">
                {r.agents.map((a) => {
                  const alive = isAlive(a);
                  const ready = a.gateway_hostname && a.gateway_state === "ready";
                  return (
                    <div key={a.id} className="flex items-center justify-between gap-3 text-sm">
                      <div className="flex items-center gap-2 min-w-0">
                        <Server className="size-3.5 text-white/40 shrink-0" />
                        <span className="text-white truncate">{a.name}</span>
                        <span className={`text-[10px] px-1.5 py-0.5 rounded-full shrink-0 ${
                          alive ? "bg-green-500/10 text-green-400" : "bg-red-500/10 text-red-400"
                        }`}>{alive ? t("admin.agents.connected") : t("admin.agents.disconnected")}</span>
                      </div>
                      <div className="flex items-center gap-2 text-xs shrink-0">
                        {ready ? (
                          <>
                            <code className="text-white/60">{a.gateway_hostname}</code>
                            {a.gateway_loadbalancer_ip && (
                              <code className="text-white/40">{a.gateway_loadbalancer_ip}</code>
                            )}
                          </>
                        ) : (
                          <span className="text-white/30 inline-flex items-center gap-1">
                            <XCircle className="size-3" /> {t("admin.regions.not_enrolled")}
                          </span>
                        )}
                      </div>
                    </div>
                  );
                })}
              </div>
            </div>
          </div>
        ))}
      </div>
    </div>
  );
}
