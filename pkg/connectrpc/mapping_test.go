package connectrpc

import (
	"testing"

	"github.com/noosxe/pc-dashboard-server/pkg/notifications"
)

func TestMapNotificationEventIcon(t *testing.T) {
	withBytes := mapNotificationEvent(notifications.NotificationEvent{
		AppIconBase64: "data:image/png;base64,AAAA",
		Hints:         map[string]interface{}{"urgency": byte(1)},
	})
	if len(withBytes.AppIconRaw) != 3 || withBytes.AppIconMime != "image/png" {
		t.Errorf("raw = %d bytes, mime = %q", len(withBytes.AppIconRaw), withBytes.AppIconMime)
	}
	if withBytes.AppIcon != "" {
		t.Errorf("app_icon = %q, want no default when bytes are present", withBytes.AppIcon)
	}
	if withBytes.Hints.GetFields()["urgency"] == nil {
		t.Error("urgency hint was lost")
	}

	without := mapNotificationEvent(notifications.NotificationEvent{})
	if without.AppIcon != "dialog-information" || without.AppIconMime != "" {
		t.Errorf("app_icon = %q, mime = %q", without.AppIcon, without.AppIconMime)
	}

	named := mapNotificationEvent(notifications.NotificationEvent{AppIcon: "firefox"})
	if named.AppIcon != "firefox" {
		t.Errorf("app_icon = %q", named.AppIcon)
	}
}
