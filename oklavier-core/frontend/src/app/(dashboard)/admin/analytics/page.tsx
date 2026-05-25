"use client";

import { BarChart3, Users, Play, TrendingUp } from "lucide-react";
import { useTranslation } from "@/lib/i18n";
import { useAPI } from "@/lib/api";

interface DayBucket {
  day: string;
  count: number;
}
interface TopWorkspace {
  name: string;
  count: number;
}
interface Analytics {
  sessions_per_day: DayBucket[];
  top_workspaces: TopWorkspace[];
  active_now: number;
  sessions_30d: number;
  sessions_total: number;
  distinct_users_30d: number;
}

export default function AnalyticsPage() {
  const { t } = useTranslation();
  const { data, isLoading } = useAPI<Analytics>("/api/admin/analytics", { refreshInterval: 60_000 });

  const perDay = data?.sessions_per_day || [];
  const top = data?.top_workspaces || [];

  // Y-axis scale derived from the live data so a quiet week doesn't
  // render as a flat line — pinned at min=4 so an idle cluster
  // still shows the bar structure rather than 30 invisible nubs.
  const max = Math.max(4, ...perDay.map((d) => d.count));

  return (
    <div>
      <div className="mb-6 flex items-center gap-3">
        <BarChart3 className="size-6 text-oklavier-blue" />
        <div>
          <h1 className="text-2xl font-bold text-white">{t("admin.analytics.title")}</h1>
          <p className="text-white/50 text-sm">{t("admin.analytics.subtitle")}</p>
        </div>
      </div>

      {/* KPI tiles */}
      <div className="grid grid-cols-1 md:grid-cols-4 gap-4 mb-6">
        <Tile
          icon={<Play className="size-5 text-green-400" />}
          label={t("admin.analytics.active_now")}
          value={data?.active_now ?? "—"}
          tint="green"
        />
        <Tile
          icon={<TrendingUp className="size-5 text-oklavier-blue" />}
          label={t("admin.analytics.sessions_30d")}
          value={data?.sessions_30d ?? "—"}
          tint="blue"
        />
        <Tile
          icon={<Users className="size-5 text-purple-400" />}
          label={t("admin.analytics.distinct_users_30d")}
          value={data?.distinct_users_30d ?? "—"}
          tint="purple"
        />
        <Tile
          icon={<BarChart3 className="size-5 text-amber-400" />}
          label={t("admin.analytics.sessions_total")}
          value={data?.sessions_total ?? "—"}
          tint="amber"
        />
      </div>

      {/* Sessions per day histogram. Inline SVG-free bars — keeps
          the bundle small; the data set is at most 30 points so a
          chart lib would be overkill. */}
      <div className="bg-[#1a1f36] border border-white/10 rounded-2xl p-5 mb-6">
        <h2 className="text-white font-semibold mb-1">{t("admin.analytics.sessions_per_day")}</h2>
        <p className="text-white/40 text-xs mb-4">{t("admin.analytics.last_30d")}</p>
        {isLoading && perDay.length === 0 ? (
          <p className="text-white/30 text-sm">{t("common.loading")}</p>
        ) : (
          <div className="flex items-end gap-1 h-40">
            {perDay.map((d) => {
              const h = (d.count / max) * 100;
              const date = new Date(d.day);
              const isToday = new Date().toDateString() === date.toDateString();
              return (
                <div key={d.day} className="flex-1 flex flex-col items-center justify-end gap-1 group">
                  <div className="text-white/30 text-[10px] opacity-0 group-hover:opacity-100 transition-opacity">
                    {d.count}
                  </div>
                  <div
                    className={`w-full rounded-t transition-colors ${
                      isToday ? "bg-oklavier-blue" : "bg-oklavier-blue/30 group-hover:bg-oklavier-blue/60"
                    }`}
                    style={{ height: `${Math.max(h, 2)}%` }}
                    title={`${d.day.slice(0, 10)}: ${d.count}`}
                  />
                </div>
              );
            })}
          </div>
        )}
        <div className="flex justify-between text-white/30 text-[10px] mt-2">
          <span>{perDay[0]?.day.slice(5, 10) || ""}</span>
          <span>{perDay[perDay.length - 1]?.day.slice(5, 10) || ""}</span>
        </div>
      </div>

      {/* Top workspaces */}
      <div className="bg-[#1a1f36] border border-white/10 rounded-2xl p-5">
        <h2 className="text-white font-semibold mb-1">{t("admin.analytics.top_workspaces")}</h2>
        <p className="text-white/40 text-xs mb-4">{t("admin.analytics.last_30d")}</p>
        {top.length === 0 ? (
          <p className="text-white/30 text-sm">{t("admin.analytics.no_data")}</p>
        ) : (
          <div className="space-y-2">
            {top.map((w, i) => {
              const topMax = Math.max(1, top[0].count);
              const width = (w.count / topMax) * 100;
              return (
                <div key={w.name + i} className="flex items-center gap-3">
                  <span className="text-white/70 text-sm w-48 truncate">{w.name}</span>
                  <div className="flex-1 h-2 bg-white/5 rounded-full overflow-hidden">
                    <div className="h-full bg-oklavier-blue" style={{ width: `${width}%` }} />
                  </div>
                  <span className="text-white/50 text-xs w-12 text-right font-mono">{w.count}</span>
                </div>
              );
            })}
          </div>
        )}
      </div>
    </div>
  );
}

function Tile({
  icon, label, value, tint,
}: { icon: React.ReactNode; label: string; value: number | string; tint: "green" | "blue" | "purple" | "amber" }) {
  // Tailwind doesn't compile arbitrary dynamic class names — list the
  // four variants explicitly so the JIT picks them up.
  const ring = {
    green: "bg-green-500/10",
    blue: "bg-oklavier-blue/10",
    purple: "bg-purple-500/10",
    amber: "bg-amber-500/10",
  }[tint];
  return (
    <div className="bg-[#1a1f36] border border-white/10 rounded-2xl p-5">
      <div className="flex items-center gap-3">
        <div className={`size-10 rounded-xl ${ring} flex items-center justify-center`}>{icon}</div>
        <div>
          <p className="text-white/40 text-xs uppercase tracking-wider">{label}</p>
          <p className="text-white text-2xl font-bold">{value}</p>
        </div>
      </div>
    </div>
  );
}
