// Real-time notifications client (issue #62).
//
// Opens a single WebSocket to /api/notifications/ws, auto-reconnects
// with exponential backoff on close, and dispatches each event to
// the registered handler. Single instance per browser tab — the
// dashboard provider mounts it once and the toast surface listens.
//
// Wire format (Server → browser):
//
//   { "type": "session.ready",
//     "timestamp": "2026-05-25T19:42:01Z",
//     "data": { "session_id": "...", "workspace_name": "..." } }
//
// We intentionally NEVER send anything back from the browser. The
// server discards client frames; trying to use the WS as a
// bidirectional bus would invite spoofed events.

export interface NotificationEvent {
  type: string;
  timestamp: string;
  data: Record<string, unknown>;
}

type Handler = (evt: NotificationEvent) => void;

export class NotificationsClient {
  private ws: WebSocket | null = null;
  private url: string;
  private handlers = new Set<Handler>();
  private retryDelay = 1000;
  private closed = false;

  constructor(url: string) {
    this.url = url;
  }

  // connect (re-)opens the WebSocket. Idempotent — calling it when a
  // socket is already open is a no-op. Auto-reconnect is built in;
  // callers only need to invoke connect() once at mount.
  connect() {
    if (this.ws && this.ws.readyState === WebSocket.OPEN) return;
    if (this.closed) return;
    try {
      this.ws = new WebSocket(this.url);
    } catch (e) {
      // Browsers throw synchronously on malformed URLs. Retry once
      // after the backoff window so a transient typo doesn't kill the
      // client forever.
      this.scheduleReconnect();
      return;
    }

    this.ws.onopen = () => {
      this.retryDelay = 1000; // reset on success
    };

    this.ws.onmessage = (msg) => {
      try {
        const evt = JSON.parse(msg.data) as NotificationEvent;
        for (const h of this.handlers) h(evt);
      } catch {
        // Server-side garbage; ignore. We don't want a single bad
        // frame to crash the dispatcher loop.
      }
    };

    this.ws.onclose = () => {
      this.ws = null;
      this.scheduleReconnect();
    };

    this.ws.onerror = () => {
      // No-op — onclose runs right after and handles reconnection.
    };
  }

  // close stops the client permanently. Called on user logout to
  // prevent the reconnect loop from re-opening the WS after the
  // session cookie is invalid.
  close() {
    this.closed = true;
    if (this.ws) {
      this.ws.close();
      this.ws = null;
    }
  }

  on(handler: Handler) {
    this.handlers.add(handler);
    return () => this.handlers.delete(handler);
  }

  private scheduleReconnect() {
    if (this.closed) return;
    setTimeout(() => this.connect(), this.retryDelay);
    // Exponential backoff capped at 30s — a flapping server or a
    // tab buried in the background shouldn't hammer the API.
    this.retryDelay = Math.min(this.retryDelay * 2, 30_000);
  }
}

// Singleton accessor. The dashboard mounts a NotificationsProvider
// that calls connect() once; subsequent imports get the same
// instance and share its handler registry.
let singleton: NotificationsClient | null = null;

export function getNotificationsClient(): NotificationsClient {
  if (typeof window === "undefined") {
    // SSR: dummy instance so imports don't crash. The provider only
    // wires the real client in a useEffect.
    return new NotificationsClient("");
  }
  if (!singleton) {
    // Derive ws:// or wss:// from the current page protocol so a
    // mixed-content page can't accidentally downgrade to plaintext.
    const proto = window.location.protocol === "https:" ? "wss:" : "ws:";
    singleton = new NotificationsClient(`${proto}//${window.location.host}/api/notifications/ws`);
  }
  return singleton;
}
