import { NextResponse } from "next/server";

const API = process.env.OKLAVIER_API || "http://oklavier-api.oklavier.svc.cluster.local:8080";
const internalSecret = process.env.OKLAVIER_INTERNAL_SECRET || "";

/*
 * Proxy for the desktop refresh endpoint. Same wire format as /token —
 * called by Tauri with the refresh JWT, returns a fresh pair.
 */
export async function POST(request: Request) {
  const body = await request.text();
  const fwd: Record<string, string> = {
    "Content-Type": "application/json",
    "Sec-Fetch-Site": "same-origin",
  };
  if (internalSecret) fwd["X-Oklavier-Internal"] = internalSecret;

  const res = await fetch(`${API}/api/auth/desktop/refresh`, {
    method: "POST",
    headers: fwd,
    body,
  });
  const data = await res.text();
  return new NextResponse(data, {
    status: res.status,
    headers: { "Content-Type": "application/json" },
  });
}
