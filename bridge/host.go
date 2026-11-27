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

	"github.com/wailsapp/wails/v2/pkg/runtime"
	"gopkg.in/yaml.v3"
)

const (
	hostProtocolVersion = 1
	hostRequestTimeout  = 5 * time.Second
	hostStartupTimeout  = 10 * time.Second
	hostMessageLimit    = 1 << 20
	defaultGUIExitDelay = GUIExitDelayImmediate
)

type GUIExitDelay string

const (
	GUIExitDelayImmediate GUIExitDelay = "immediate"
	GUIExitDelay1Minute   GUIExitDelay = "1m"
	GUIExitDelay10Minutes GUIExitDelay = "10m"
	GUIExitDelay30Minutes GUIExitDelay = "30m"
	GUIExitDelayNever     GUIExitDelay = "never"
)

type hostRequest struct {
	Version      int          `json:"version"`
	Action       string       `json:"action"`
	Args         []string     `json:"args,omitempty"`
	GUIExitDelay GUIExitDelay `json:"guiExitDelay,omitempty"`
}

type hostResponse struct {
	Version      int          `json:"version"`
	OK           bool         `json:"ok"`
	Error        string       `json:"error,omitempty"`
	GUIExitDelay GUIExitDelay `json:"guiExitDelay,omitempty"`
}

type hostNotification struct {
	Version int    `json:"version"`
	Action  string `json:"action"`
}

type trayHostConfig struct {
	GUIExitDelay GUIExitDelay `yaml:"guiExitDelay"`
}

type trayHostState struct {
	mu           sync.Mutex
	dataDir      string
	config       trayHostConfig
	guiConn      net.Conn
	exitTimer    *time.Timer
	timerVersion uint64
}

func validGUIExitDelay(delay GUIExitDelay) bool {
	switch delay {
	case GUIExitDelayImmediate, GUIExitDelay1Minute, GUIExitDelay10Minutes, GUIExitDelay30Minutes, GUIExitDelayNever:
		return true
	default:
		return false
	}
}

func guiExitDelayDuration(delay GUIExitDelay) (time.Duration, bool) {
	switch delay {
	case GUIExitDelay1Minute:
		return time.Minute, true
	case GUIExitDelay10Minutes:
		return 10 * time.Minute, true
	case GUIExitDelay30Minutes:
		return 30 * time.Minute, true
	default:
		return 0, false
	}
}

func loadTrayHostConfig(dataDir string) (trayHostConfig, error) {
	configPath := filepath.Join(dataDir, "host.yaml")
	data, err := os.ReadFile(configPath)
	if err == nil {
		var config trayHostConfig
		if err := yaml.Unmarshal(data, &config); err != nil {
			return trayHostConfig{}, fmt.Errorf("parse tray host config: %w", err)
		}
		if !validGUIExitDelay(config.GUIExitDelay) {
			return trayHostConfig{}, fmt.Errorf("invalid guiExitDelay %q in %s", config.GUIExitDelay, configPath)
		}
		return config, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return trayHostConfig{}, fmt.Errorf("read tray host config: %w", err)
	}

	config := trayHostConfig{GUIExitDelay: defaultGUIExitDelay}
	legacyData, legacyErr := os.ReadFile(filepath.Join(dataDir, "user.yaml"))
	if legacyErr == nil {
		var legacy struct {
			ExitOnClose *bool `yaml:"exitOnClose"`
		}
		if err := yaml.Unmarshal(legacyData, &legacy); err != nil {
			return trayHostConfig{}, fmt.Errorf("read legacy exitOnClose setting: %w", err)
		}
		if legacy.ExitOnClose != nil && !*legacy.ExitOnClose {
			config.GUIExitDelay = GUIExitDelayNever
		}
	} else if !errors.Is(legacyErr, os.ErrNotExist) {
		return trayHostConfig{}, fmt.Errorf("read legacy user settings: %w", legacyErr)
	}
	if err := saveTrayHostConfig(dataDir, config); err != nil {
		return trayHostConfig{}, err
	}
	return config, nil
}

func saveTrayHostConfig(dataDir string, config trayHostConfig) error {
	if !validGUIExitDelay(config.GUIExitDelay) {
		return fmt.Errorf("invalid GUI exit delay %q", config.GUIExitDelay)
	}
	data, err := yaml.Marshal(config)
	if err != nil {
		return fmt.Errorf("encode tray host config: %w", err)
	}
	configPath := filepath.Join(dataDir, "host.yaml")
	tempFile, err := os.CreateTemp(dataDir, ".host-*.yaml")
	if err != nil {
		return fmt.Errorf("create tray host config temp file: %w", err)
	}
	tempPath := tempFile.Name()
	defer os.Remove(tempPath)
	if err := tempFile.Chmod(0600); err != nil {
		_ = tempFile.Close()
		return fmt.Errorf("secure tray host config: %w", err)
	}
	if _, err := tempFile.Write(data); err != nil {
		_ = tempFile.Close()
		return fmt.Errorf("write tray host config: %w", err)
	}
	if err := tempFile.Sync(); err != nil {
		_ = tempFile.Close()
		return fmt.Errorf("flush tray host config: %w", err)
	}
	if err := tempFile.Close(); err != nil {
		return fmt.Errorf("close tray host config: %w", err)
	}
	if err := os.Rename(tempPath, configPath); err != nil {
		return fmt.Errorf("replace tray host config: %w", err)
	}
	return nil
}

func newTrayHostState(dataDir string, config trayHostConfig) *trayHostState {
	return &trayHostState{dataDir: dataDir, config: config}
}

func (s *trayHostState) registerGUI(conn net.Conn) GUIExitDelay {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopExitTimerLocked()
	if s.guiConn != nil && s.guiConn != conn {
		_ = s.guiConn.Close()
	}
	s.guiConn = conn
	return s.config.GUIExitDelay
}

func (s *trayHostState) unregisterGUI(conn net.Conn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.guiConn == conn {
		s.guiConn = nil
		s.stopExitTimerLocked()
	}
}

func (s *trayHostState) handleWindowClose() (GUIExitDelay, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.guiConn == nil {
		return "", errors.New("GUI is not registered with tray host")
	}
	s.stopExitTimerLocked()
	delay := s.config.GUIExitDelay
	if duration, ok := guiExitDelayDuration(delay); ok {
		s.scheduleExitTimerLocked(duration)
	}
	return delay, nil
}

func (s *trayHostState) scheduleExitTimerLocked(duration time.Duration) {
	s.timerVersion++
	version := s.timerVersion
	s.exitTimer = time.AfterFunc(duration, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if version != s.timerVersion {
			return
		}
		s.exitTimer = nil
		conn := s.guiConn
		if conn == nil {
			return
		}
		_ = conn.SetWriteDeadline(time.Now().Add(hostRequestTimeout))
		if err := json.NewEncoder(conn).Encode(hostNotification{Version: hostProtocolVersion, Action: "exit-gui"}); err != nil {
			log.Printf("Failed to notify GUI after exit delay: %v", err)
			if s.guiConn == conn {
				s.guiConn = nil
			}
		}
		_ = conn.SetWriteDeadline(time.Time{})
	})
}

func (s *trayHostState) handleWindowShown() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopExitTimerLocked()
}

func (s *trayHostState) setGUIExitDelay(delay GUIExitDelay) error {
	if !validGUIExitDelay(delay) {
		return fmt.Errorf("unsupported GUI exit delay %q", delay)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	config := trayHostConfig{GUIExitDelay: delay}
	if err := saveTrayHostConfig(s.dataDir, config); err != nil {
		return err
	}
	s.config = config
	s.stopExitTimerLocked()
	return nil
}

func (s *trayHostState) stopExitTimerLocked() {
	s.timerVersion++
	if s.exitTimer != nil {
		s.exitTimer.Stop()
		s.exitTimer = nil
	}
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
	connected, _, err := requestTrayHostResponse(request, timeout)
	return connected, err
}

func requestTrayHostResponse(request hostRequest, timeout time.Duration) (bool, hostResponse, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	conn, err := dialTrayHost(ctx, Env.DataDir, trayInstanceID(request.Args))
	if err != nil {
		return false, hostResponse{}, err
	}
	defer conn.Close()

	_ = conn.SetDeadline(time.Now().Add(timeout))
	if err := json.NewEncoder(conn).Encode(request); err != nil {
		return true, hostResponse{}, fmt.Errorf("send tray host request: %w", err)
	}

	var response hostResponse
	if err := json.NewDecoder(io.LimitReader(conn, hostMessageLimit)).Decode(&response); err != nil {
		return true, hostResponse{}, fmt.Errorf("read tray host response: %w", err)
	}
	if response.Version != hostProtocolVersion {
		return true, response, fmt.Errorf("unsupported tray host protocol version %d", response.Version)
	}
	if !response.OK {
		if response.Error == "" {
			return true, response, errors.New("tray host rejected the request without an error message")
		}
		return true, response, errors.New(response.Error)
	}
	return true, response, nil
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
	SetTrayHostManaged(true)
	config, err := loadTrayHostConfig(Env.DataDir)
	if err != nil {
		return fmt.Errorf("load tray host config: %w", err)
	}
	state := newTrayHostState(Env.DataDir, config)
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
		go serveTrayHostConnection(conn, guiArgs, launchGUI, stopHost, state)
	}
}

func serveTrayHostConnection(conn net.Conn, defaultArgs []string, launchGUI func([]string) error, quitHost func(), states ...*trayHostState) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(hostRequestTimeout))
	state := newTrayHostState(Env.DataDir, trayHostConfig{GUIExitDelay: defaultGUIExitDelay})
	if len(states) > 0 && states[0] != nil {
		state = states[0]
	}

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
	case "gui-register":
		_ = conn.SetDeadline(time.Time{})
		delay := state.registerGUI(conn)
		writeHostResponse(conn, hostResponse{Version: hostProtocolVersion, OK: true, GUIExitDelay: delay})
		_, _ = io.Copy(io.Discard, conn)
		state.unregisterGUI(conn)
		return
	case "gui-window-close":
		delay, err := state.handleWindowClose()
		if err != nil {
			writeHostResponse(conn, hostResponse{Version: hostProtocolVersion, Error: err.Error()})
			return
		}
		writeHostResponse(conn, hostResponse{Version: hostProtocolVersion, OK: true, GUIExitDelay: delay})
	case "gui-window-shown":
		state.handleWindowShown()
		writeHostResponse(conn, hostResponse{Version: hostProtocolVersion, OK: true})
	case "get-gui-exit-delay":
		state.mu.Lock()
		delay := state.config.GUIExitDelay
		state.mu.Unlock()
		writeHostResponse(conn, hostResponse{Version: hostProtocolVersion, OK: true, GUIExitDelay: delay})
	case "set-gui-exit-delay":
		if err := state.setGUIExitDelay(request.GUIExitDelay); err != nil {
			writeHostResponse(conn, hostResponse{Version: hostProtocolVersion, Error: err.Error()})
			return
		}
		writeHostResponse(conn, hostResponse{Version: hostProtocolVersion, OK: true, GUIExitDelay: request.GUIExitDelay})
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

func RegisterTrayGUI(ctx context.Context) error {
	conn, err := dialTrayHost(ctx, Env.DataDir, Env.TrayInstanceID)
	if err != nil {
		return fmt.Errorf("connect to tray host: %w", err)
	}
	_ = conn.SetDeadline(time.Now().Add(hostRequestTimeout))
	if err := json.NewEncoder(conn).Encode(hostRequest{Version: hostProtocolVersion, Action: "gui-register"}); err != nil {
		_ = conn.Close()
		return fmt.Errorf("register GUI with tray host: %w", err)
	}
	var response hostResponse
	if err := json.NewDecoder(io.LimitReader(conn, hostMessageLimit)).Decode(&response); err != nil {
		_ = conn.Close()
		return fmt.Errorf("read tray host registration response: %w", err)
	}
	if response.Version != hostProtocolVersion || !response.OK {
		_ = conn.Close()
		if response.Error != "" {
			return errors.New(response.Error)
		}
		return fmt.Errorf("tray host rejected GUI registration (protocol %d)", response.Version)
	}
	if !validGUIExitDelay(response.GUIExitDelay) {
		_ = conn.Close()
		return fmt.Errorf("tray host returned an invalid GUI exit delay %q during registration", response.GUIExitDelay)
	}
	_ = conn.SetDeadline(time.Time{})
	Env.GUIExitDelay = response.GUIExitDelay

	go func() {
		defer conn.Close()
		go func() {
			<-ctx.Done()
			_ = conn.Close()
		}()
		decoder := json.NewDecoder(conn)
		for {
			var notification hostNotification
			if err := decoder.Decode(&notification); err != nil {
				if ctx.Err() == nil {
					log.Printf("Tray host connection closed: %v", err)
				}
				return
			}
			if notification.Version != hostProtocolVersion {
				log.Printf("Tray host sent unsupported notification protocol version %d", notification.Version)
				return
			}
			if notification.Action == "exit-gui" {
				runtime.EventsEmit(ctx, "onTrayHostExitGUI")
			} else {
				log.Printf("Tray host sent unsupported notification %q", notification.Action)
			}
		}
	}()
	return nil
}

func GetTrayGUIExitDelay() FlagResult {
	connected, response, err := requestTrayHostResponse(hostRequest{Version: hostProtocolVersion, Action: "get-gui-exit-delay", Args: []string{"--tray-instance-id=" + Env.TrayInstanceID}}, hostRequestTimeout)
	if err != nil {
		return FlagResult{false, err.Error()}
	}
	if !connected || !validGUIExitDelay(response.GUIExitDelay) {
		return FlagResult{false, "tray host returned an invalid GUI exit delay"}
	}
	Env.GUIExitDelay = response.GUIExitDelay
	return FlagResult{true, string(response.GUIExitDelay)}
}

func SetTrayGUIExitDelay(delay string) FlagResult {
	request := hostRequest{
		Version:      hostProtocolVersion,
		Action:       "set-gui-exit-delay",
		Args:         []string{"--tray-instance-id=" + Env.TrayInstanceID},
		GUIExitDelay: GUIExitDelay(delay),
	}
	connected, response, err := requestTrayHostResponse(request, hostRequestTimeout)
	if err != nil {
		return FlagResult{false, err.Error()}
	}
	if !connected || !validGUIExitDelay(response.GUIExitDelay) {
		return FlagResult{false, "tray host returned an invalid GUI exit delay"}
	}
	Env.GUIExitDelay = response.GUIExitDelay
	return FlagResult{true, string(response.GUIExitDelay)}
}

func RequestGUIWindowClose() FlagResult {
	request := hostRequest{
		Version: hostProtocolVersion,
		Action:  "gui-window-close",
		Args:    []string{"--tray-instance-id=" + Env.TrayInstanceID},
	}
	connected, response, err := requestTrayHostResponse(request, hostRequestTimeout)
	if err != nil {
		return FlagResult{false, err.Error()}
	}
	if !connected || !validGUIExitDelay(response.GUIExitDelay) {
		return FlagResult{false, "tray host returned an invalid GUI exit delay"}
	}
	Env.GUIExitDelay = response.GUIExitDelay
	return FlagResult{true, string(response.GUIExitDelay)}
}

func NotifyTrayGUIShown() error {
	_, err := requestTrayHost(hostRequest{Version: hostProtocolVersion, Action: "gui-window-shown", Args: []string{"--tray-instance-id=" + Env.TrayInstanceID}}, hostRequestTimeout)
	return err
}

func writeHostResponse(conn net.Conn, response hostResponse) {
	if err := json.NewEncoder(conn).Encode(response); err != nil {
		log.Printf("Failed to send tray host response: %v", err)
	}
}
