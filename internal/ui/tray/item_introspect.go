//go:build linux

package tray

import "github.com/godbus/dbus/v5/introspect"

const sniEmitsChangedAnnotation = "org.freedesktop.DBus.Property.EmitsChangedSignal"

func sniProp(name, signature string, emits string) introspect.Property {
	return introspect.Property{
		Name:   name,
		Type:   signature,
		Access: "read",
		Annotations: []introspect.Annotation{
			{Name: sniEmitsChangedAnnotation, Value: emits},
		},
	}
}

// sniIntrospectInterface describes org.kde.StatusNotifierItem exactly as exported at
// /StatusNotifierItem: property types, activation methods and change signals.
func sniIntrospectInterface() introspect.Interface {
	xy := []introspect.Arg{
		{Name: "x", Type: "i", Direction: "in"},
		{Name: "y", Type: "i", Direction: "in"},
	}
	return introspect.Interface{
		Name: sniItemInterface,
		Methods: []introspect.Method{
			{Name: "Activate", Args: xy},
			{Name: "SecondaryActivate", Args: xy},
			{Name: "ContextMenu", Args: xy},
			{Name: "Scroll", Args: []introspect.Arg{
				{Name: "delta", Type: "i", Direction: "in"},
				{Name: "orientation", Type: "s", Direction: "in"},
			}},
		},
		Signals: []introspect.Signal{
			{Name: "NewTitle"},
			{Name: "NewIcon"},
			{Name: "NewAttentionIcon"},
			{Name: "NewOverlayIcon"},
			{Name: "NewStatus", Args: []introspect.Arg{{Name: "status", Type: "s", Direction: "out"}}},
			{Name: "NewToolTip"},
			{Name: "NewMenu"},
		},
		Properties: []introspect.Property{
			sniProp("Category", "s", "const"),
			sniProp("Id", "s", "const"),
			sniProp("Title", "s", "true"),
			sniProp("Status", "s", "true"),
			sniProp("WindowId", "i", "const"),
			sniProp("IconThemePath", "s", "const"),
			sniProp("Menu", "o", "const"),
			sniProp("ItemIsMenu", "b", "const"),
			sniProp("IconName", "s", "const"),
			sniProp("IconPixmap", "a(iiay)", "true"),
			sniProp("OverlayIconName", "s", "const"),
			sniProp("OverlayIconPixmap", "a(iiay)", "const"),
			sniProp("AttentionIconName", "s", "const"),
			sniProp("AttentionIconPixmap", "a(iiay)", "true"),
			sniProp("AttentionMovieName", "s", "const"),
			sniProp("ToolTip", "(sa(iiay)ss)", "true"),
		},
	}
}
