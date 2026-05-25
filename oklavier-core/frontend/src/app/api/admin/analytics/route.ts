import { requireAdmin, apiGet, NextResponse } from "@/lib/api-proxy";

// The Go endpoint moved from POST to GET in the #79 polish — it's
// a pure read with no body. Keep this proxy aligned.
export async function GET() {
  if (!(await requireAdmin())) return NextResponse.json({ error: "Forbidden" }, { status: 403 });
  const res = await apiGet("/api/admin/analytics");
  return NextResponse.json(await res.json(), { status: res.status });
}
