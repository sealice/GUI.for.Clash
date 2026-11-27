package bridge

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

const (
	hostProtocolVersion = 1
	hostRequestTimeout  = 5 * time.Second
	hostStartupTimeout  = 10 * time.Second
	hostMessageLimit    = 1 << 20
)

type hostRequest struct {
	Version int      `json:"version"`
	Action  string   `json:"action"`
	Args    []string `json:"args,omitempty"`
}

type hostResponse struct {
	Version int    `json:"version"`
	OK      bool   `json:"ok"`
	Error   string `json:"error,omitempty"`
}

func IsTrayHost(args []string) bool {
	return slices.Contains(args, "--tray-host")
}

func IsTrayGUI(args []string) bool {
	return slices.Contains(args, "--tray-gui")
}

func stripProcessRoleArgs(args []string) []string {
	return slices.DeleteFunc(slices.Clone(args), func(arg string) bool {
		return arg == "--tray-host" || arg == "--tray-gui"
	})
}

func stripTrayInstanceIDArgs(args []string) []string {
	return slices.DeleteFunc(slices.Clone(args), func(arg string) bool {
		return len(arg) > len("--tray-instance-id=") && arg[:len("--tray-instance-id=")] == "--tray-instance-id="
	})
}

func hostEndpointName(dataDir, instanceID string) string {
	sum := sha256.Sum256([]byte(filepath.Clean(dataDir) + "\x00" + instanceID))
	return hex.EncodeToString(sum[:16])
}

func ShowOrStartTrayHost(args []string) error {
	instanceID := trayInstanceID(args)
	args = stripTrayInstanceIDArgs(stripProcessRoleArgs(args))
	if Config.MultipleInstance && instanceID == "" {
		var err error
		instanceID, err = newTrayInstanceID()
		if err != nil {
			return fmt.Errorf("create tray host instance ID: %w", err)
		}
	}
	if instanceID != "" {
		args = append(args, "--tray-instance-id="+instanceID)
	}
	request := hostRequest{
		Version: hostProtocolVersion,
		Action:  "show-gui",
		Args:    args,
	}

	if !Config.MultipleInstance || trayInstanceID(args) != "" {
		connected, err := requestTrayHost(request, 250*time.Millisecond)
		if connected {
			return err
		}
	}

	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve application executable: %w", err)
	}
	hostArgs := append(slices.Clone(args), "--tray-host")
	if err := startApp(executable, hostArgs, Env.IsPrivileged); err != nil {
		return fmt.Errorf("start tray host: %w", err)
	}

	deadline := time.Now().Add(hostStartupTimeout)
	var lastErr error
	for time.Now().Before(deadline) {
		connected, requestErr := requestTrayHost(request, 500*time.Millisecond)
		if connected {
			return requestErr
		}
		lastErr = requestErr
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("tray host did not become available within %s: %w", hostStartupTimeout, lastErr)
}

func requestTrayHost(request hostRequest, timeout time.Duration) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	conn, err := dialTrayHost(ctx, Env.DataDir, trayInstanceID(request.Args))
	if err != nil {
		return false, err
	}
	defer conn.Close()

	_ = conn.SetDeadline(time.Now().Add(timeout))
	if err := json.NewEncoder(conn).Encode(request); err != nil {
		return true, fmt.Errorf("send tray host request: %w", err)
	}

	var response hostResponse
	if err := json.NewDecoder(io.LimitReader(conn, hostMessageLimit)).Decode(&response); err != nil {
		return true, fmt.Errorf("read tray host response: %w", err)
	}
	if response.Version != hostProtocolVersion {
		return true, fmt.Errorf("unsupported tray host protocol version %d", response.Version)
	}
	if !response.OK {
		if response.Error == "" {
			return true, errors.New("tray host rejected the request without an error message")
		}
		return true, errors.New(response.Error)
	}
	return true, nil
}

func trayInstanceID(args []string) string {
	const prefix = "--tray-instance-id="
	for _, arg := range args {
		if len(arg) > len(prefix) && arg[:len(prefix)] == prefix {
			return arg[len(prefix):]
		}
	}
	return ""
}

func newTrayInstanceID() (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(id[:]), nil
}

func RunTrayHost(args []string, icon []byte) error {
	listener, release, err := listenTrayHost(Env.DataDir, trayInstanceID(args))
	if err != nil {
		return fmt.Errorf("start tray host listener: %w", err)
	}
	defer release()

	log.Printf("Tray host listening for data directory %s", Env.DataDir)
	guiArgs := stripProcessRoleArgs(args)
	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve application executable: %w", err)
	}
	instanceID := trayInstanceID(args)
	quitHost := make(chan struct{})
	var quitOnce sync.Once
	stopHost := func() {
		quitOnce.Do(func() { close(quitHost) })
	}
	launchGUI := func(args []string) error {
		processArgs := append(stripProcessRoleArgs(args), "--tray-gui")
		if instanceID != "" && trayInstanceID(processArgs) == "" {
			processArgs = append(processArgs, "--tray-instance-id="+instanceID)
		}
		return startApp(executable, processArgs, Env.IsPrivileged)
	}
	runGUIAction := func(action string) {
		args := slices.Clone(guiArgs)
		if action != "" {
			args = append(args, "--tray-host-action="+action)
		}
		if err := launchGUI(args); err != nil {
			log.Printf("Failed to handle tray action %q: %v", action, err)
		}
	}
	trayStart, trayEnd := CreateHostTray(icon,
		func() { runGUIAction("") },
		func() { runGUIAction("restart") },
		func() { runGUIAction("exit") },
	)
	trayStart()
	defer trayEnd()

	go func() {
		<-quitHost
		_ = listener.Close()
	}()

	for {
		conn, err := listener.Accept()
		if err != nil {
			select {
			case <-quitHost:
				return nil
			default:
			}
			return fmt.Errorf("accept tray host connection: %w", err)
		}
		go serveTrayHostConnection(conn, guiArgs, launchGUI, stopHost)
	}
}

func serveTrayHostConnection(conn net.Conn, defaultArgs []string, launchGUI func([]string) error, quitHost func()) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(hostRequestTimeout))

	var request hostRequest
	if err := json.NewDecoder(io.LimitReader(bufio.NewReader(conn), hostMessageLimit)).Decode(&request); err != nil {
		writeHostResponse(conn, hostResponse{Version: hostProtocolVersion, Error: "invalid request"})
		return
	}
	if request.Version != hostProtocolVersion {
		writeHostResponse(conn, hostResponse{Version: hostProtocolVersion, Error: "unsupported protocol version"})
		return
	}
	switch request.Action {
	case "show-gui", "restart-gui", "exit-app":
		args := request.Args
		if len(args) == 0 {
			args = defaultArgs
		}
		if request.Action == "restart-gui" || request.Action == "exit-app" {
			action := "restart"
			if request.Action == "exit-app" {
				action = "exit"
			}
			args = append(slices.Clone(args), "--tray-host-action="+action)
		}
		if err := launchGUI(stripProcessRoleArgs(args)); err != nil {
			log.Printf("Failed to start GUI: %v", err)
			writeHostResponse(conn, hostResponse{Version: hostProtocolVersion, Error: err.Error()})
			return
		}
		writeHostResponse(conn, hostResponse{Version: hostProtocolVersion, OK: true})
	case "exit-host":
		writeHostResponse(conn, hostResponse{Version: hostProtocolVersion, OK: true})
		quitHost()
	default:
		writeHostResponse(conn, hostResponse{Version: hostProtocolVersion, Error: "unsupported action"})
	}
}

func requestTrayHostExit() FlagResult {
	request := hostRequest{
		Version: hostProtocolVersion,
		Action:  "exit-host",
		Args:    []string{"--tray-instance-id=" + trayInstanceID(Env.LaunchArgs)},
	}
	connected, err := requestTrayHost(request, hostRequestTimeout)
	if err != nil {
		return FlagResult{false, err.Error()}
	}
	if !connected {
		return FlagResult{false, "tray host is not available"}
	}
	return FlagResult{true, "Success"}
}

func writeHostResponse(conn net.Conn, response hostResponse) {
	if err := json.NewEncoder(conn).Encode(response); err != nil {
		log.Printf("Failed to send tray host response: %v", err)
	}
}
