package bridge

import (
	"context"
	"encoding/json"
	"net"
	"reflect"
	"testing"
	"time"
)

func TestTrayProcessRoleArgs(t *testing.T) {
	args := []string{"--data-dir=C:\\gfc", "--tray-host", "--tray-instance-id=abc", "gfc://example", "--tray-gui"}
	if !IsTrayHost(args) || !IsTrayGUI(args) {
		t.Fatal("expected tray process roles to be detected")
	}
	want := []string{"--data-dir=C:\\gfc", "--tray-instance-id=abc", "gfc://example"}
	if got := stripProcessRoleArgs(args); !reflect.DeepEqual(got, want) {
		t.Fatalf("stripProcessRoleArgs() = %#v, want %#v", got, want)
	}
	if trayInstanceID(args) != "abc" {
		t.Fatal("expected tray instance ID to be preserved")
	}
	if got := stripTrayInstanceIDArgs(args); reflect.DeepEqual(got, args) {
		t.Fatal("expected external tray instance IDs to be removed before routing")
	}
	if hostEndpointName("data", "one") == hostEndpointName("data", "two") {
		t.Fatal("different tray instances must use different endpoints")
	}
}

func TestTrayHostActionArgsIdentifyTrayStartup(t *testing.T) {
	tests := []struct {
		action string
		want   string
	}{
		{action: "", want: "--tray-host-action=show"},
		{action: "restart", want: "--tray-host-action=restart"},
		{action: "exit", want: "--tray-host-action=exit"},
	}
	for _, test := range tests {
		got := trayHostActionArgs([]string{"--data-dir=C:\\gfc"}, test.action)
		want := []string{"--data-dir=C:\\gfc", test.want}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("trayHostActionArgs(%q) = %#v, want %#v", test.action, got, want)
		}
	}
}

func TestRestartAppArgsKeepTrayHostGUIRole(t *testing.T) {
	tests := []struct {
		name            string
		trayHostManaged bool
		want            []string
	}{
		{
			name:            "managed restart reuses tray host",
			trayHostManaged: true,
			want: []string{
				"--data-dir=C:\\gfc",
				"--restart-from=42",
				"--tray-instance-id=abc",
				"--tray-gui",
				"--tray-host-action=show",
			},
		},
		{
			name: "standalone restart",
			want: []string{"--data-dir=C:\\gfc", "--restart-from=42", "--tray-instance-id=abc"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := restartAppArgs([]string{"--data-dir=C:\\gfc"}, 42, "abc", test.trayHostManaged)
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("restartAppArgs() = %#v, want %#v", got, test.want)
			}
		})
	}
}

func TestTrayHostTransportIsExclusiveAndRoundTrips(t *testing.T) {
	dataDir := t.TempDir()
	listener, release, err := listenTrayHost(dataDir, "")
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	if _, _, err := listenTrayHost(dataDir, ""); err == nil {
		t.Fatal("expected a second host listener for the same data directory to fail")
	}

	type acceptResult struct {
		conn net.Conn
		err  error
	}
	accepted := make(chan acceptResult, 1)
	go func() {
		conn, err := listener.Accept()
		accepted <- acceptResult{conn, err}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := dialTrayHost(ctx, dataDir, "")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	var serverConn net.Conn
	select {
	case result := <-accepted:
		if result.err != nil {
			t.Fatal(result.err)
		}
		serverConn = result.conn
	case <-ctx.Done():
		t.Fatal("timed out accepting tray host connection")
	}
	defer serverConn.Close()

	type decodeResult struct {
		request hostRequest
		err     error
	}
	decoded := make(chan decodeResult, 1)
	go func() {
		var request hostRequest
		err := json.NewDecoder(serverConn).Decode(&request)
		decoded <- decodeResult{request, err}
	}()
	if err := json.NewEncoder(conn).Encode(hostRequest{Version: hostProtocolVersion, Action: "show-gui"}); err != nil {
		t.Fatal(err)
	}
	result := <-decoded
	if result.err != nil {
		t.Fatal(result.err)
	}
	request := result.request
	if request.Version != hostProtocolVersion || request.Action != "show-gui" {
		t.Fatalf("unexpected request: %#v", request)
	}
}

func TestServeTrayHostConnectionLaunchesGUI(t *testing.T) {
	host, client := net.Pipe()
	defer client.Close()

	var launched []string
	done := make(chan struct{})
	go func() {
		defer close(done)
		serveTrayHostConnection(host, nil, func(args []string) error {
			launched = args
			return nil
		}, func() {})
	}()

	if err := json.NewEncoder(client).Encode(hostRequest{
		Version: hostProtocolVersion,
		Action:  "show-gui",
		Args:    []string{"--tray-host", "--portable"},
	}); err != nil {
		t.Fatal(err)
	}
	var response hostResponse
	if err := json.NewDecoder(client).Decode(&response); err != nil {
		t.Fatal(err)
	}
	<-done

	if !response.OK {
		t.Fatalf("host rejected show request: %s", response.Error)
	}
	want := []string{"--portable"}
	if !reflect.DeepEqual(launched, want) {
		t.Fatalf("launched args = %#v, want %#v", launched, want)
	}
}

func TestServeTrayHostConnectionRejectsUnsupportedActions(t *testing.T) {
	host, client := net.Pipe()
	defer client.Close()

	done := make(chan struct{})
	go func() {
		defer close(done)
		serveTrayHostConnection(host, nil, func([]string) error {
			t.Error("unsupported action must not launch the GUI")
			return nil
		}, func() {})
	}()
	if err := json.NewEncoder(client).Encode(hostRequest{Version: hostProtocolVersion, Action: "quit"}); err != nil {
		t.Fatal(err)
	}
	var response hostResponse
	if err := json.NewDecoder(client).Decode(&response); err != nil {
		t.Fatal(err)
	}
	<-done
	if response.OK || response.Error != "unsupported action" {
		t.Fatalf("unexpected response: %#v", response)
	}
}

func TestServeTrayHostConnectionRejectsInvalidCoreRequests(t *testing.T) {
	tests := []struct {
		name        string
		request     hostRequest
		wantMessage string
	}{
		{
			name:        "missing core launch details",
			request:     hostRequest{Version: hostProtocolVersion, Action: "start-core"},
			wantMessage: "core path, PID file, and log file are required",
		},
		{
			name:        "invalid core PID",
			request:     hostRequest{Version: hostProtocolVersion, Action: "stop-core", Timeout: 10},
			wantMessage: "invalid core PID",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			host, client := net.Pipe()
			defer client.Close()

			done := make(chan struct{})
			go func() {
				defer close(done)
				serveTrayHostConnection(host, nil, func([]string) error { return nil }, func() {})
			}()
			if err := json.NewEncoder(client).Encode(test.request); err != nil {
				t.Fatal(err)
			}
			var response hostResponse
			if err := json.NewDecoder(client).Decode(&response); err != nil {
				t.Fatal(err)
			}
			<-done
			if response.OK || response.Error != test.wantMessage {
				t.Fatalf("unexpected response: %#v", response)
			}
		})
	}
}

func TestServeTrayHostConnectionRoutesTrayActions(t *testing.T) {
	tests := []struct {
		action  string
		wantArg string
	}{
		{action: "restart-gui", wantArg: "--tray-host-action=restart"},
		{action: "exit-app", wantArg: "--tray-host-action=exit"},
	}

	for _, test := range tests {
		t.Run(test.action, func(t *testing.T) {
			host, client := net.Pipe()
			defer client.Close()

			var launched []string
			done := make(chan struct{})
			go func() {
				defer close(done)
				serveTrayHostConnection(host, []string{"--tray-instance-id=abc"}, func(args []string) error {
					launched = args
					return nil
				}, func() {})
			}()
			if err := json.NewEncoder(client).Encode(hostRequest{Version: hostProtocolVersion, Action: test.action}); err != nil {
				t.Fatal(err)
			}
			var response hostResponse
			if err := json.NewDecoder(client).Decode(&response); err != nil {
				t.Fatal(err)
			}
			<-done
			if !response.OK {
				t.Fatalf("tray action failed: %s", response.Error)
			}
			want := []string{"--tray-instance-id=abc", test.wantArg}
			if !reflect.DeepEqual(launched, want) {
				t.Fatalf("launched args = %#v, want %#v", launched, want)
			}
		})
	}
}

func TestServeTrayHostConnectionStopsHostAfterAcknowledgement(t *testing.T) {
	host, client := net.Pipe()
	defer client.Close()

	quit := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		serveTrayHostConnection(host, nil, func([]string) error {
			t.Error("exit-host must not launch GUI")
			return nil
		}, func() { close(quit) })
	}()
	if err := json.NewEncoder(client).Encode(hostRequest{Version: hostProtocolVersion, Action: "exit-host"}); err != nil {
		t.Fatal(err)
	}
	var response hostResponse
	if err := json.NewDecoder(client).Decode(&response); err != nil {
		t.Fatal(err)
	}
	<-done
	if !response.OK {
		t.Fatalf("host exit request failed: %s", response.Error)
	}
	select {
	case <-quit:
	default:
		t.Fatal("host exit callback was not invoked")
	}
}

func TestTrayHostMenuUpdateAndDispatchWithoutGUI(t *testing.T) {
	state := newTrayHostState(t.TempDir(), trayHostConfig{GUIExitDelay: GUIExitDelayImmediate})
	var gotTray TrayContent
	var gotMenus []MenuItem
	state.updateTray = func(tray TrayContent, menus []MenuItem) error {
		gotTray = tray
		gotMenus = menus
		return nil
	}
	var launched []string
	state.guiArgs = []string{"--tray-instance-id=abc"}
	state.launchGUI = func(args []string) error {
		launched = args
		return nil
	}

	host, client := net.Pipe()
	defer client.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		serveTrayHostConnection(host, nil, nil, func() {}, state)
	}()
	request := hostRequest{
		Version: hostProtocolVersion,
		Action:  "update-tray-and-menus",
		Tray: &TrayContent{
			Tooltip:      "running",
			ShowLabel:    "显示主窗口",
			RestartLabel: "重启",
			ExitLabel:    "退出",
		},
		Menus: []MenuItem{{
			Type:  "item",
			Text:  "Select",
			Event: "3_Select",
		}},
	}
	if err := json.NewEncoder(client).Encode(request); err != nil {
		t.Fatal(err)
	}
	var response hostResponse
	if err := json.NewDecoder(client).Decode(&response); err != nil {
		t.Fatal(err)
	}
	<-done
	if !response.OK {
		t.Fatalf("tray update failed: %s", response.Error)
	}
	if gotTray.Tooltip != "running" || gotTray.ShowLabel != "显示主窗口" ||
		gotTray.RestartLabel != "重启" || gotTray.ExitLabel != "退出" ||
		len(gotMenus) != 1 || gotMenus[0].Event != "3_Select" {
		t.Fatalf("unexpected updated tray state: tray=%#v menus=%#v", gotTray, gotMenus)
	}

	state.dispatchMenuAction("3_Select")
	wantArgs := []string{"--tray-instance-id=abc", "--tray-menu-event=3_Select"}
	if !reflect.DeepEqual(launched, wantArgs) {
		t.Fatalf("GUI args = %#v, want %#v", launched, wantArgs)
	}
}

func TestTrayHostRejectsInvalidTrayMenu(t *testing.T) {
	if err := validateTrayMenu([]MenuItem{{Type: "unknown"}}, 0); err == nil {
		t.Fatal("expected invalid tray menu item type to be rejected")
	}
	if err := validateTrayMenu([]MenuItem{{Type: "separator", Event: "event"}}, 0); err == nil {
		t.Fatal("expected actions on separators to be rejected")
	}
}

func TestTrayHostForwardsMenuActionToRegisteredGUI(t *testing.T) {
	hostConn, guiConn := net.Pipe()
	defer hostConn.Close()
	defer guiConn.Close()

	state := newTrayHostState(t.TempDir(), trayHostConfig{GUIExitDelay: GUIExitDelayImmediate})
	state.registerGUI(hostConn)
	dispatched := make(chan struct{})
	go func() {
		var notification hostNotification
		if err := json.NewDecoder(guiConn).Decode(&notification); err != nil {
			t.Errorf("read tray menu notification: %v", err)
			return
		}
		if notification.Version != hostProtocolVersion || notification.Action != "menu-click" || notification.Event != "9_Select" {
			t.Errorf("unexpected tray menu notification: %#v", notification)
			return
		}
		if err := json.NewEncoder(guiConn).Encode(hostAcknowledgement{Version: hostProtocolVersion, OK: true}); err != nil {
			t.Errorf("acknowledge tray menu notification: %v", err)
			return
		}
		close(dispatched)
	}()

	state.dispatchMenuAction("9_Select")
	select {
	case <-dispatched:
	case <-time.After(time.Second):
		t.Fatal("Host did not forward the menu action")
	}
	state.unregisterGUI(hostConn)
}
