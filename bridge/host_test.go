package bridge

import (
	"reflect"
	"testing"
)

func TestStripInternalArgsKeepsUserLaunchArguments(t *testing.T) {
	args := []string{
		"--host",
		"--host-instance=abc",
		"--open-after-start",
		"--restart-from=123",
		"--hide-ui",
		"--window-start-state=minimised",
		"gfc://install-config?url=https://example.com",
	}

	got := stripInternalArgs(args)
	want := []string{
		"--window-start-state=minimised",
		"gfc://install-config?url=https://example.com",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("stripInternalArgs() = %#v, want %#v", got, want)
	}
}

func TestStripHostModeArgsKeepsUICommands(t *testing.T) {
	args := []string{
		"--host",
		"--host-instance=abc",
		"--ui",
		"--show-ui",
		"--hide-ui",
		"--ui-close",
		"--tray-event=2_tray.kernel",
	}

	got := stripHostModeArgs(args)
	want := []string{
		"--show-ui",
		"--hide-ui",
		"--ui-close",
		"--tray-event=2_tray.kernel",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("stripHostModeArgs() = %#v, want %#v", got, want)
	}
}

func TestInternalArgsAreNotExposedToFrontend(t *testing.T) {
	args := []string{
		"--ui",
		"--show-ui",
		"--hide-ui",
		"--ui-close",
		"--host-instance=abc",
		"--tray-event=1",
	}
	filtered := stripInternalArgs(args)
	if len(filtered) != 0 {
		t.Fatalf("stripInternalArgs() = %#v, want no internal args", filtered)
	}
}

func TestPendingTrayMenuEventsReturnsAnEmptyArray(t *testing.T) {
	app := NewApp()
	events := app.GetPendingTrayMenuEvents()
	if events == nil || len(events) != 0 {
		t.Fatalf("GetPendingTrayMenuEvents() = %#v, want a non-nil empty slice", events)
	}

	pendingApp := NewApp()
	EmitTrayMenuClick(pendingApp, "tray-event")
	events = pendingApp.GetPendingTrayMenuEvents()
	if len(events) != 1 || events[0] != "tray-event" {
		t.Fatalf("GetPendingTrayMenuEvents() = %#v, want the queued event", events)
	}
}
