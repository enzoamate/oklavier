import { NextResponse } from "next/server";
import { headers as nextHeaders, cookies as nextCookies } from "next/headers";

const API = process.env.OKLAVIER_API || "http://oklavier-api.oklavier.svc.cluster.local:8080";
const internalSecret = process.env.OKLAVIER_INTERNAL_SECRET || "";

/*
 * GET /api/sessions/:id/rdp — proxy the .rdp file generation for the
 * native Oklavier Desktop client. Returns the raw .rdp body (text)
 * with the right Content-Type so the OS opens mstsc.
 *
 * Auth: cookie (browser) OR Bearer (desktop). The Go endpoint enforces
 * ownership; we just forward credentials.
 */
export async function GET(
  _request: Request,
  { params }: { params: Promise<{ id: string }> }
) {
  const { id } = await params;
  if (!/^[A-Za-z0-9-]+$/.test(id)) {
    return new NextResponse(null, { status: 400 });
  }
  const headerStore = await nextHeaders();
  const cookieStore = await nextCookies();

  const fwd: Record<string, string> = { "Sec-Fetch-Site": "same-origin" };
  if (internalSecret) fwd["X-Oklavier-Internal"] = internalSecret;
  const auth = headerStore.get("authorization");
  if (auth) fwd["Authorization"] = auth;
  const access = cookieStore.get("oklavier_access")?.value;
  if (access) fwd["Cookie"] = `oklavier_access=${access}`;

  if (!access && !auth) {
    return NextResponse.json({ error_message: "Not authenticated" }, { status: 401 });
  }

  const res = await fetch(`${API}/api/sessions/${encodeURIComponent(id)}/rdp`, { headers: fwd });
  const body = await res.text();
  return new NextResponse(body, {
    status: res.status,
    headers: {
      "Content-Type": "application/rdp",
      "Content-Disposition": `attachment; filename="oklavier-${id}.rdp"`,
    },
  });
}
