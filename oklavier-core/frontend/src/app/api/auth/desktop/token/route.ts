import { NextResponse } from "next/server";

const API = process.env.OKLAVIER_API || "http://oklavier-api.oklavier.svc.cluster.local:8080";
const internalSecret = process.env.OKLAVIER_INTERNAL_SECRET || "";

/*
 * Proxy for the desktop OAuth broker token endpoint. Called by the Tauri
 * client (NOT the browser) to exchange the authorization code + PKCE
 * verifier for a real JWT pair. No cookie needed — the code itself is
 * the proof of authorization. Internal-secret is forwarded so the API
 * accepts the call on the public chain.
 */
export async function POST(request: Request) {
  console.log("[bff-token] POST received");
  const body = await request.text();
  console.log("[bff-token] body:", body.slice(0, 200));
  const fwd: Record<string, string> = {
    "Content-Type": "application/json",
    "Sec-Fetch-Site": "same-origin",
  };
  if (internalSecret) fwd["X-Oklavier-Internal"] = internalSecret;

  const res = await fetch(`${API}/api/auth/desktop/token`, {
    method: "POST",
    headers: fwd,
    body,
  });
  const data = await res.text();
  console.log("[bff-token] upstream status:", res.status, "body:", data.slice(0, 200));
  return new NextResponse(data, {
    status: res.status,
    headers: { "Content-Type": "application/json" },
  });
}
