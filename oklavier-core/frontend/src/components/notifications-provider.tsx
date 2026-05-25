"use client";

import { useEffect } from "react";
import { useSession } from "@/lib/auth-client";
import { useTranslation } from "@/lib/i18n";
import { useToast } from "@/components/toast";
import { getNotificationsClient, NotificationEvent } from "@/lib/notifications-client";

// NotificationsProvider mounts once at the dashboard layout level and
// drives the toast surface from server-pushed events (issue #62).
//
// Wiring:
//   - Opens the WS only when a session is present — anonymous users
//     don't need a stream and the upgrade would 401.
//   - Routes each event type to the right toast variant.
//   - Closes the WS on logout to stop the auto-reconnect loop.
//
// Renders nothing — pure side-effect component. Place it once inside
// the dashboard layout. Multiple mounts share the same singleton WS
// client, so it's safe even if the layout re-renders during navigation.
export function NotificationsProvider() {
  const { data: session } = useSession();
  const toast = useToast();
  const { t } = useTranslation();

  useEffect(() => {
    if (!session?.user) return;
    const client = getNotificationsClient();
    client.connect();

    const off = client.on((evt: NotificationEvent) => {
      switch (evt.type) {
        case "session.ready":
          toast.success(
            t("notifications.session_ready"),
            String(evt.data?.workspace_name ?? ""),
          );
          break;
        case "session.expiring":
          toast.warning(
            t("notifications.session_expiring", { minutes: String(evt.data?.minutes_left ?? "?") }),
            String(evt.data?.workspace_name ?? ""),
          );
          break;
        case "workspace.shared":
          toast.info(
            t("notifications.workspace_shared", { name: String(evt.data?.workspace_name ?? "") }),
            String(evt.data?.shared_by ?? ""),
          );
          break;
        default:
          // Unknown event type. Don't surface — let the channel
          // accept future event types without a frontend update.
      }
    });

    return () => {
      off();
    };
    // session.user.id captures the relevant identity bit without
    // re-running on every cookie roll.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [session?.user?.id]);

  return null;
}
