import { NextRequest } from "next/server";
import { requireAdmin, apiGet, apiPost, NextResponse } from "@/lib/api-proxy";

// BFF proxy for /admin/service-accounts. The plaintext key in the
// POST response is forwarded verbatim — the browser stores it in
// component state for the modal, NEVER in a cookie or localStorage.
export async function GET() {
  if (!(await requireAdmin())) return NextResponse.json({ error: "Forbidden" }, { status: 403 });
  const res = await apiGet("/api/admin/service-accounts");
  return NextResponse.json(await res.json(), { status: res.status });
}

export async function POST(request: NextRequest) {
  if (!(await requireAdmin())) return NextResponse.json({ error: "Forbidden" }, { status: 403 });
  const body = await request.json();
  const res = await apiPost("/api/admin/service-accounts", body);
  return NextResponse.json(await res.json(), { status: res.status });
}

export async function DELETE(request: NextRequest) {
  if (!(await requireAdmin())) return NextResponse.json({ error: "Forbidden" }, { status: 403 });
  const body = await request.json();
  const res = await apiPost("/api/admin/service-accounts/revoke", body);
  return NextResponse.json(await res.json(), { status: res.status });
}
