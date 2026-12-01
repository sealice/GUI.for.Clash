package bridge

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/wailsapp/wails/v2/pkg/options"
)

func TestLoadTrayHostConfigMigratesLegacyExitOnClose(t *testing.T) {
	tests := []struct {
		name string
		yaml string
		want GUIExitDelay
	}{
		{name: "false migrates to never", yaml: "exitOnClose: false\n", want: GUIExitDelayNever},
		{name: "true migrates to immediate", yaml: "exitOnClose: true\n", want: GUIExitDelayImmediate},
		{name: "missing value defaults to immediate", yaml: "lang: en\n", want: GUIExitDelayImmediate},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			dataDir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dataDir, "user.yaml"), []byte(test.yaml), 0600); err != nil {
				t.Fatal(err)
			}
			config, err := loadTrayHostConfig(dataDir)
			if err != nil {
				t.Fatal(err)
			}
			if config.GUIExitDelay != test.want {
				t.Fatalf("exit delay = %q, want %q", config.GUIExitDelay, test.want)
			}
			persisted, err := loadTrayHostConfig(dataDir)
			if err != nil {
				t.Fatal(err)
			}
			if persisted != config {
				t.Fatalf("persisted config = %#v, want %#v", persisted, config)
			}
		})
	}
}

func TestLoadTrayHostConfigRejectsInvalidPersistedDelay(t *testing.T) {
	dataDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dataDir, "host.yaml"), []byte("guiExitDelay: forever\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadTrayHostConfig(dataDir); err == nil {
		t.Fatal("expected invalid persisted GUI exit delay to fail")
	}
}

func TestSetTrayHostConfigRejectsInvalidDelay(t *testing.T) {
	state := newTrayHostState(t.TempDir(), trayHostConfig{GUIExitDelay: GUIExitDelayImmediate})
	if err := state.setGUIExitDelay(GUIExitDelay("2m")); err == nil {
		t.Fatal("expected unsupported GUI exit delay to fail")
	}
}

func TestShouldStartHidden(t *testing.T) {
	tests := []struct {
		name              string
		args              []string
		windowStartState  options.WindowStartState
		minimiseOnStartup bool
		want              bool
	}{
		{name: "normal startup", windowStartState: options.Normal},
		{name: "configured startup minimization", minimiseOnStartup: true, want: true},
		{name: "tray show overrides configured startup minimization", args: []string{"--tray-host-action=show"}, minimiseOnStartup: true},
		{name: "tray show overrides legacy minimized startup", args: []string{"--tray-host-action=show"}, windowStartState: options.Minimised},
		{name: "tray menu action starts hidden without startup setting", args: []string{"--tray-menu-event=core.start"}, want: true},
		{name: "tray menu action starts hidden with startup setting", args: []string{"--tray-menu-event=core.start"}, minimiseOnStartup: true, want: true},
		{name: "tray app exit starts hidden", args: []string{"--tray-host-action=exit"}, want: true},
		{name: "legacy startup state remains hidden", windowStartState: options.Minimised, want: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := shouldStartHidden(test.args, test.windowStartState, test.minimiseOnStartup)
			if got != test.want {
				t.Fatalf("shouldStartHidden() = %v, want %v", got, test.want)
			}
		})
	}
}

func TestIsTrayBackgroundAction(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want bool
	}{
		{name: "menu action", args: []string{"--tray-menu-event=core.start"}, want: true},
		{name: "exit action", args: []string{"--tray-host-action=exit"}, want: true},
		{name: "restart handoff", args: []string{"--tray-host-action=restart"}, want: true},
		{name: "show action", args: []string{"--tray-host-action=show"}},
		{name: "regular launch"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := IsTrayBackgroundAction(test.args); got != test.want {
				t.Fatalf("IsTrayBackgroundAction(%v) = %v, want %v", test.args, got, test.want)
			}
		})
	}
}

func TestSaveTrayHostConfigReplacesExistingConfig(t *testing.T) {
	dataDir := t.TempDir()
	for _, delay := range []GUIExitDelay{GUIExitDelayImmediate, GUIExitDelayNever} {
		if err := saveTrayHostConfig(dataDir, trayHostConfig{GUIExitDelay: delay}); err != nil {
			t.Fatal(err)
		}
		config, err := loadTrayHostConfig(dataDir)
		if err != nil {
			t.Fatal(err)
		}
		if config.GUIExitDelay != delay {
			t.Fatalf("exit delay = %q, want %q", config.GUIExitDelay, delay)
		}
	}
}

func TestTrayHostStateSchedulesAndCancelsGUIExit(t *testing.T) {
	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()

	state := newTrayHostState(t.TempDir(), trayHostConfig{GUIExitDelay: GUIExitDelay1Minute})
	state.registerGUI(server)
	state.mu.Lock()
	state.scheduleExitTimerLocked(10 * time.Millisecond)
	state.mu.Unlock()

	var notification hostNotification
	if err := json.NewDecoder(client).Decode(&notification); err != nil {
		t.Fatal(err)
	}
	if notification.Action != "exit-gui" {
		t.Fatalf("notification action = %q, want exit-gui", notification.Action)
	}
	if err := json.NewEncoder(client).Encode(hostAcknowledgement{Version: hostProtocolVersion, OK: true}); err != nil {
		t.Fatal(err)
	}
	state.unregisterGUI(server)

	server, client = net.Pipe()
	defer server.Close()
	defer client.Close()
	state.registerGUI(server)
	state.mu.Lock()
	state.scheduleExitTimerLocked(time.Second)
	state.mu.Unlock()
	state.handleWindowShown()
	_ = client.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
	var afterShow hostNotification
	if err := json.NewDecoder(client).Decode(&afterShow); err == nil {
		t.Fatal("GUI exit notification sent after showing the window")
	}
	state.unregisterGUI(server)
}

func TestTrayHostGUIExitDelayIPC(t *testing.T) {
	state := newTrayHostState(t.TempDir(), trayHostConfig{GUIExitDelay: GUIExitDelayImmediate})
	gui, guiClient := net.Pipe()
	defer gui.Close()
	defer guiClient.Close()
	state.registerGUI(gui)

	sendRequest := func(request hostRequest) hostResponse {
		t.Helper()
		host, client := net.Pipe()
		defer client.Close()
		go serveTrayHostConnection(host, nil, nil, func() {}, state)
		if err := json.NewEncoder(client).Encode(request); err != nil {
			t.Fatal(err)
		}
		var response hostResponse
		if err := json.NewDecoder(client).Decode(&response); err != nil {
			t.Fatal(err)
		}
		return response
	}

	closeResponse := sendRequest(hostRequest{Version: hostProtocolVersion, Action: "gui-window-close"})
	if !closeResponse.OK || closeResponse.GUIExitDelay != GUIExitDelayImmediate {
		t.Fatalf("close response = %#v", closeResponse)
	}
	setResponse := sendRequest(hostRequest{
		Version:      hostProtocolVersion,
		Action:       "set-gui-exit-delay",
		GUIExitDelay: GUIExitDelay1Minute,
	})
	if !setResponse.OK || setResponse.GUIExitDelay != GUIExitDelay1Minute {
		t.Fatalf("set response = %#v", setResponse)
	}
	getResponse := sendRequest(hostRequest{Version: hostProtocolVersion, Action: "get-gui-exit-delay"})
	if !getResponse.OK || getResponse.GUIExitDelay != GUIExitDelay1Minute {
		t.Fatalf("get response = %#v", getResponse)
	}
	closeResponse = sendRequest(hostRequest{Version: hostProtocolVersion, Action: "gui-window-close"})
	if !closeResponse.OK || closeResponse.GUIExitDelay != GUIExitDelay1Minute {
		t.Fatalf("delayed close response = %#v", closeResponse)
	}
	state.handleWindowShown()
	state.unregisterGUI(gui)
}
