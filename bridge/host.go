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

	"github.com/energye/systray"
	"github.com/wailsapp/wails/v2/pkg/runtime"
	"gopkg.in/yaml.v3"
)

const (
	hostProtocolVersion  = 1
	hostRequestTimeout   = 5 * time.Second
	hostStartupTimeout   = 10 * time.Second
	hostServiceTimeout   = 30 * time.Second
	hostMessageLimit     = 1 << 20
	defaultGUIExitDelay  = GUIExitDelayImmediate
	guiRegistrationError = "GUI is not registered with tray host"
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
	Version       int          `json:"version"`
	Action        string       `json:"action"`
	Args          []string     `json:"args,omitempty"`
	GUIExitDelay  GUIExitDelay `json:"guiExitDelay,omitempty"`
	Tray          *TrayContent `json:"tray,omitempty"`
	Menus         []MenuItem   `json:"menus,omitempty"`
	CorePath      string       `json:"corePath,omitempty"`
	CoreArgs      []string     `json:"coreArgs,omitempty"`
	CoreOptions   ExecOptions  `json:"coreOptions,omitempty"`
	CoreEndEvent  string       `json:"coreEndEvent,omitempty"`
	CorePID       int          `json:"corePid,omitempty"`
	Timeout       int          `json:"timeout,omitempty"`
	ProxyEnabled  bool         `json:"proxyEnabled,omitempty"`
	ProxyServer   string       `json:"proxyServer,omitempty"`
	ProxyType     string       `json:"proxyType,omitempty"`
	ProxyBypass   string       `json:"proxyBypass,omitempty"`
	ProxyServices []string     `json:"proxyServices,omitempty"`
	DNSServers    string       `json:"dnsServers,omitempty"`
}

type hostResponse struct {
	Version        int          `json:"version"`
	OK             bool         `json:"ok"`
	Error          string       `json:"error,omitempty"`
	GUIExitDelay   GUIExitDelay `json:"guiExitDelay,omitempty"`
	PID            int          `json:"pid,omitempty"`
	CoreStateKnown bool         `json:"coreStateKnown,omitempty"`
	CoreRunning    bool         `json:"coreRunning,omitempty"`
	CorePID        int          `json:"corePid,omitempty"`
	Data           string       `json:"data,omitempty"`
}

type hostNotification struct {
	Version     int    `json:"version"`
	Action      string `json:"action"`
	Event       string `json:"event,omitempty"`
	Error       string `json:"error,omitempty"`
	CoreRunning bool   `json:"coreRunning,omitempty"`
	CorePID     int    `json:"corePid,omitempty"`
}

type hostAcknowledgement struct {
	Version int    `json:"version"`
	OK      bool   `json:"ok"`
	Error   string `json:"error,omitempty"`
}

type trayHostConfig struct {
	GUIExitDelay GUIExitDelay `yaml:"guiExitDelay"`
}

type trayHostState struct {
	mu            sync.Mutex
	dataDir       string
	config        trayHostConfig
	guiConn       net.Conn
	guiReady      bool
	guiSession    uint64
	pendingMenus  []string
	exitTimer     *time.Timer
	timerVersion  uint64
	trayMu        sync.Mutex
	serviceMu     sync.Mutex
	guiArgs       []string
	launchGUI     func([]string) error
	updateTray    func(TrayContent, []MenuItem) error
	currentTray   TrayContent
	currentMenus  []MenuItem
	coreMu        sync.Mutex
	core          *managedCore
	recovery      *coreRecoveryState
	shuttingDown  bool
	recoveryDelay func(int) time.Duration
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
	return &trayHostState{
		dataDir:       dataDir,
		config:        config,
		recoveryDelay: coreRecoveryDelay,
	}
}

func (s *trayHostState) registerGUI(conn net.Conn) GUIExitDelay {
	return s.setGUIConnection(conn, true)
}

func (s *trayHostState) beginGUIRegistration(conn net.Conn) GUIExitDelay {
	return s.setGUIConnection(conn, false)
}

func (s *trayHostState) setGUIConnection(conn net.Conn, ready bool) GUIExitDelay {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopExitTimerLocked()
	if s.guiConn != nil && s.guiConn != conn {
		_ = s.guiConn.Close()
	}
	s.guiConn = conn
	s.guiReady = ready
	s.guiSession++
	s.pendingMenus = nil
	return s.config.GUIExitDelay
}

func (s *trayHostState) completeGUIRegistration(conn net.Conn, response hostResponse) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.guiConn != conn {
		return
	}
	writeHostResponse(conn, response)
	s.guiReady = true
	running, pid := s.coreStatus()
	if err := sendHostNotification(conn, hostNotification{
		Version:     hostProtocolVersion,
		Action:      "core-state",
		CoreRunning: running,
		CorePID:     pid,
	}); err != nil {
		log.Printf("Failed to synchronize core state with GUI: %v", err)
		if s.guiConn == conn {
			s.guiConn = nil
			s.guiReady = false
			s.pendingMenus = nil
		}
		return
	}
	for _, event := range s.pendingMenus {
		if err := sendHostNotification(conn, hostNotification{
			Version: hostProtocolVersion,
			Action:  "menu-click",
			Event:   event,
		}); err != nil {
			log.Printf("Failed to forward pending tray menu action to GUI: %v", err)
			if s.guiConn == conn {
				s.guiConn = nil
				s.guiReady = false
				s.pendingMenus = nil
			}
			return
		}
	}
	s.pendingMenus = nil
}

func (s *trayHostState) unregisterGUI(conn net.Conn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.guiConn == conn {
		s.guiConn = nil
		s.guiReady = false
		s.pendingMenus = nil
		s.stopExitTimerLocked()
	}
}

func (s *trayHostState) handleWindowClose() (GUIExitDelay, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.guiConn == nil || !s.guiReady {
		return "", errors.New(guiRegistrationError)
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
		if conn == nil || !s.guiReady {
			return
		}
		if err := sendHostNotification(conn, hostNotification{Version: hostProtocolVersion, Action: "exit-gui"}); err != nil {
			log.Printf("Failed to notify GUI after exit delay: %v", err)
			if s.guiConn == conn {
				s.guiConn = nil
				s.guiReady = false
				s.pendingMenus = nil
			}
		}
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

func (s *trayHostState) updateTrayContent(tray *TrayContent, menus []MenuItem, updateMenus bool) error {
	if tray != nil && (len(tray.Icon) > 2048 || len(tray.Title) > 512 || len(tray.Tooltip) > 1024) {
		return errors.New("tray content exceeds the supported field size")
	}
	if updateMenus {
		if err := validateTrayMenu(menus, 0); err != nil {
			return err
		}
	}
	s.trayMu.Lock()
	defer s.trayMu.Unlock()
	if tray != nil {
		s.currentTray = *tray
	}
	if updateMenus {
		s.currentMenus = slices.Clone(menus)
	}
	update := s.updateTray
	currentTray := s.currentTray
	currentMenus := slices.Clone(s.currentMenus)
	if update == nil {
		return errors.New("tray is not ready")
	}
	if err := update(currentTray, currentMenus); err != nil {
		return err
	}
	return nil
}

func (s *trayHostState) refreshTray() error {
	s.trayMu.Lock()
	defer s.trayMu.Unlock()
	if s.currentTray.Icon == "" || !s.currentTray.UseSystemTheme || s.updateTray == nil {
		return nil
	}
	return s.updateTray(s.currentTray, slices.Clone(s.currentMenus))
}

func (s *trayHostState) followsSystemTrayTheme() bool {
	s.trayMu.Lock()
	defer s.trayMu.Unlock()
	return s.currentTray.UseSystemTheme
}

func validateTrayMenu(menus []MenuItem, depth int) error {
	if depth > 8 {
		return errors.New("tray menu nesting exceeds the supported depth")
	}
	if len(menus) > 256 {
		return errors.New("tray menu contains too many items")
	}
	for _, item := range menus {
		switch item.Type {
		case "item", "separator":
		default:
			return fmt.Errorf("unsupported tray menu item type %q", item.Type)
		}
		if len(item.Text) > 512 || len(item.Tooltip) > 1024 || len(item.Event) > 2048 {
			return errors.New("tray menu item exceeds the supported field size")
		}
		if item.Event != "" && item.Type != "item" {
			return errors.New("tray separators cannot have actions")
		}
		if err := validateTrayMenu(item.Children, depth+1); err != nil {
			return err
		}
	}
	return nil
}

func (s *trayHostState) dispatchMenuAction(event string) {
	if event == "" {
		return
	}
	s.mu.Lock()
	conn := s.guiConn
	if conn != nil && !s.guiReady {
		if len(s.pendingMenus) >= 64 {
			log.Printf("Dropping tray menu action %q while GUI registration is pending", event)
		} else {
			s.pendingMenus = append(s.pendingMenus, event)
		}
		s.mu.Unlock()
		return
	}
	if conn != nil {
		err := sendHostNotification(conn, hostNotification{
			Version: hostProtocolVersion,
			Action:  "menu-click",
			Event:   event,
		})
		if err == nil {
			s.mu.Unlock()
			return
		}
		log.Printf("Failed to forward tray menu action to GUI: %v", err)
		if s.guiConn == conn {
			s.guiConn = nil
			s.guiReady = false
			s.pendingMenus = nil
		}
	}
	args := append(slices.Clone(s.guiArgs), "--tray-menu-event="+event)
	launchGUI := s.launchGUI
	s.mu.Unlock()

	if launchGUI == nil {
		log.Printf("Cannot execute tray menu action %q: GUI launcher is unavailable", event)
		return
	}
	if err := launchGUI(args); err != nil {
		log.Printf("Failed to launch GUI for tray menu action %q: %v", event, err)
	}
}

func trayHostActionArgs(args []string, action string) []string {
	if action == "" {
		action = "show"
	}
	return append(slices.Clone(args), "--tray-host-action="+action)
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

	decoder := json.NewDecoder(conn)
	var response hostResponse
	if err := decoder.Decode(&response); err != nil {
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

func RunTrayHost(args []string, icon []byte) (runErr error) {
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
	if err := prepareHostServicesForRun(Env.DataDir); err != nil {
		return fmt.Errorf("recover tray host services: %w", err)
	}
	if err := state.adoptPersistedCore(); err != nil {
		log.Printf("Failed to adopt existing Mihomo process: %v", err)
	}

	log.Printf("Tray host listening for data directory %s", Env.DataDir)
	guiArgs := stripProcessRoleArgs(args)
	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve application executable: %w", err)
	}
	instanceID := trayInstanceID(args)
	state.guiArgs = slices.Clone(guiArgs)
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
	state.launchGUI = launchGUI
	runGUIAction := func(action string) {
		if err := launchGUI(trayHostActionArgs(guiArgs, action)); err != nil {
			log.Printf("Failed to handle tray action %q: %v", action, err)
		}
	}
	state.trayMu.Lock()
	state.updateTray = func(tray TrayContent, menus []MenuItem) error {
		return UpdateHostTray(
			icon,
			tray,
			menus,
			state.dispatchMenuAction,
			func() { runGUIAction("") },
			func() { runGUIAction("restart") },
			func() { runGUIAction("exit") },
		)
	}
	state.trayMu.Unlock()
	go watchTaskbarTheme(quitHost, state.followsSystemTrayTheme, func() {
		if err := state.refreshTray(); err != nil {
			log.Printf("Failed to refresh tray icon after taskbar theme change: %v", err)
		}
	})
	defer func() {
		state.beginShutdown()
		state.serviceMu.Lock()
		defer state.serviceMu.Unlock()
		if err := cleanupHostServices(Env.DataDir); err != nil {
			runErr = errors.Join(runErr, fmt.Errorf("clean up core services during tray host shutdown: %w", err))
			return
		}
		if err := markHostServicesClean(Env.DataDir); err != nil {
			runErr = errors.Join(runErr, fmt.Errorf("record tray host clean shutdown: %w", err))
		}
	}()

	acceptErr := make(chan error, 1)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				select {
				case <-quitHost:
					return
				default:
				}
				acceptErr <- fmt.Errorf("accept tray host connection: %w", err)
				return
			}
			go serveTrayHostConnection(conn, guiArgs, launchGUI, stopHost, state)
		}
	}()

	hostDone := make(chan error, 1)
	go func() {
		var hostErr error
		select {
		case <-quitHost:
		case hostErr = <-acceptErr:
			stopHost()
		}
		_ = listener.Close()
		systray.Quit()
		hostDone <- hostErr
	}()

	RunHostTray(icon,
		func() { runGUIAction("") },
		func() { runGUIAction("restart") },
		func() { runGUIAction("exit") },
	)
	select {
	case err := <-hostDone:
		return err
	default:
	}
	select {
	case <-quitHost:
		return <-hostDone
	default:
		stopHost()
		_ = listener.Close()
		return errors.Join(errors.New("tray host event loop stopped unexpectedly"), <-hostDone)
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
	if request.Action == "stop-core" {
		timeout := request.Timeout
		if timeout <= 0 || timeout > 120 {
			timeout = 10
		}
		_ = conn.SetDeadline(time.Now().Add(time.Duration(timeout+5) * time.Second))
	} else if request.Action == "get-system-proxy" ||
		request.Action == "get-system-proxy-bypass" ||
		request.Action == "set-system-proxy" ||
		request.Action == "set-system-dns" {
		_ = conn.SetDeadline(time.Now().Add(hostServiceTimeout))
	}
	switch request.Action {
	case "gui-register":
		_ = conn.SetDeadline(time.Time{})
		delay := state.beginGUIRegistration(conn)
		coreRunning, corePID := state.coreStatus()
		state.completeGUIRegistration(conn, hostResponse{
			Version:        hostProtocolVersion,
			OK:             true,
			GUIExitDelay:   delay,
			CoreStateKnown: true,
			CoreRunning:    coreRunning,
			CorePID:        corePID,
		})
		ackDecoder := json.NewDecoder(conn)
		for {
			var acknowledgement hostAcknowledgement
			if err := ackDecoder.Decode(&acknowledgement); err != nil {
				break
			}
			if acknowledgement.Version != hostProtocolVersion || !acknowledgement.OK {
				log.Printf("GUI sent an invalid tray host acknowledgement: %#v", acknowledgement)
				break
			}
		}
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
	case "update-tray", "update-tray-menus", "update-tray-and-menus":
		if err := state.updateTrayContent(request.Tray, request.Menus, request.Action != "update-tray"); err != nil {
			writeHostResponse(conn, hostResponse{Version: hostProtocolVersion, Error: err.Error()})
			return
		}
		writeHostResponse(conn, hostResponse{Version: hostProtocolVersion, OK: true})
	case "start-core":
		pid, err := state.startCore(request.CorePath, request.CoreArgs, request.CoreOptions, request.CoreEndEvent)
		if err != nil {
			writeHostResponse(conn, hostResponse{Version: hostProtocolVersion, Error: err.Error()})
			return
		}
		writeHostResponse(conn, hostResponse{Version: hostProtocolVersion, OK: true, PID: pid})
	case "get-core-state":
		coreRunning, corePID := state.coreStatus()
		writeHostResponse(conn, hostResponse{
			Version:        hostProtocolVersion,
			OK:             true,
			CoreStateKnown: true,
			CoreRunning:    coreRunning,
			CorePID:        corePID,
		})
	case "stop-core":
		if err := state.stopCore(request.CorePID, request.Timeout); err != nil {
			writeHostResponse(conn, hostResponse{Version: hostProtocolVersion, Error: err.Error()})
			return
		}
		writeHostResponse(conn, hostResponse{Version: hostProtocolVersion, OK: true})
	case "get-system-proxy":
		proxy, err := getSystemProxy()
		if err != nil {
			writeHostResponse(conn, hostResponse{Version: hostProtocolVersion, Error: err.Error()})
			return
		}
		writeHostResponse(conn, hostResponse{Version: hostProtocolVersion, OK: true, Data: proxy})
	case "get-system-proxy-bypass":
		bypass, err := getSystemProxyBypass()
		if err != nil {
			writeHostResponse(conn, hostResponse{Version: hostProtocolVersion, Error: err.Error()})
			return
		}
		writeHostResponse(conn, hostResponse{Version: hostProtocolVersion, OK: true, Data: bypass})
	case "set-system-proxy":
		if err := validateHostSystemProxyRequest(request); err != nil {
			writeHostResponse(conn, hostResponse{Version: hostProtocolVersion, Error: err.Error()})
			return
		}
		if err := state.setSystemProxy(request.ProxyServer, request.ProxyEnabled, request.ProxyType, request.ProxyBypass, request.ProxyServices); err != nil {
			writeHostResponse(conn, hostResponse{Version: hostProtocolVersion, Error: err.Error()})
			return
		}
		writeHostResponse(conn, hostResponse{Version: hostProtocolVersion, OK: true})
	case "set-system-dns":
		if err := validateHostSystemDNSRequest(request); err != nil {
			writeHostResponse(conn, hostResponse{Version: hostProtocolVersion, Error: err.Error()})
			return
		}
		if err := state.setSystemDNS(request.DNSServers, request.ProxyServices); err != nil {
			writeHostResponse(conn, hostResponse{Version: hostProtocolVersion, Error: err.Error()})
			return
		}
		writeHostResponse(conn, hostResponse{Version: hostProtocolVersion, OK: true})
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
	conn, decoder, response, err := openTrayGUIRegistration(ctx)
	if err != nil {
		go reconnectTrayGUI(ctx)
		return err
	}
	Env.GUIExitDelay = response.GUIExitDelay
	syncTrayHostRegistration(ctx, response)
	go maintainTrayGUIConnection(ctx, conn, decoder)
	return nil
}

func openTrayGUIRegistration(ctx context.Context) (net.Conn, *json.Decoder, hostResponse, error) {
	conn, err := dialTrayHost(ctx, Env.DataDir, Env.TrayInstanceID)
	if err != nil {
		return nil, nil, hostResponse{}, fmt.Errorf("connect to tray host: %w", err)
	}
	fail := func(err error) (net.Conn, *json.Decoder, hostResponse, error) {
		_ = conn.Close()
		return nil, nil, hostResponse{}, err
	}
	if err := conn.SetDeadline(time.Now().Add(hostRequestTimeout)); err != nil {
		return fail(fmt.Errorf("set tray host registration deadline: %w", err))
	}
	if err := json.NewEncoder(conn).Encode(hostRequest{Version: hostProtocolVersion, Action: "gui-register"}); err != nil {
		return fail(fmt.Errorf("register GUI with tray host: %w", err))
	}
	decoder := json.NewDecoder(conn)
	var response hostResponse
	if err := decoder.Decode(&response); err != nil {
		return fail(fmt.Errorf("read tray host registration response: %w", err))
	}
	if response.Version != hostProtocolVersion || !response.OK {
		if response.Error != "" {
			return fail(errors.New(response.Error))
		}
		return fail(fmt.Errorf("tray host rejected GUI registration (protocol %d)", response.Version))
	}
	if !validGUIExitDelay(response.GUIExitDelay) {
		return fail(fmt.Errorf("tray host returned an invalid GUI exit delay %q during registration", response.GUIExitDelay))
	}
	if response.CoreStateKnown && response.CoreRunning && response.CorePID <= 0 {
		return fail(errors.New("tray host reported a running core without a valid PID"))
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		return fail(fmt.Errorf("clear tray host registration deadline: %w", err))
	}
	return conn, decoder, response, nil
}

func reconnectTrayGUI(ctx context.Context) {
	delay := 500 * time.Millisecond
	for ctx.Err() == nil {
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		conn, decoder, response, err := openTrayGUIRegistration(ctx)
		if err != nil {
			log.Printf("Failed to reconnect GUI to tray host: %v", err)
			delay = min(delay*2, 5*time.Second)
			continue
		}
		syncTrayHostRegistration(ctx, response)
		maintainTrayGUIConnection(ctx, conn, decoder)
		return
	}
}

func maintainTrayGUIConnection(ctx context.Context, conn net.Conn, decoder *json.Decoder) {
	defer conn.Close()
	stopCloseOnContext := closeConnOnContextDone(ctx, conn)
	defer func() { stopCloseOnContext() }()
	delay := 500 * time.Millisecond
	for ctx.Err() == nil {
		err := readTrayHostNotifications(ctx, conn, decoder)
		stopCloseOnContext()
		stopCloseOnContext = func() {}
		if ctx.Err() != nil {
			return
		}
		log.Printf("Tray host connection closed: %v", err)
		_ = conn.Close()
		for ctx.Err() == nil {
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			nextConn, nextDecoder, response, err := openTrayGUIRegistration(ctx)
			if err != nil {
				log.Printf("Failed to reconnect GUI to tray host: %v", err)
				delay = min(delay*2, 5*time.Second)
				continue
			}
			syncTrayHostRegistration(ctx, response)
			conn, decoder = nextConn, nextDecoder
			stopCloseOnContext = closeConnOnContextDone(ctx, conn)
			delay = 500 * time.Millisecond
			break
		}
	}
}

func syncTrayHostRegistration(ctx context.Context, response hostResponse) {
	if !response.CoreStateKnown {
		emitTrayHostCoreState(ctx, false, 0, "")
	}
}

func closeConnOnContextDone(ctx context.Context, conn net.Conn) func() {
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-done:
		}
	}()
	return func() { close(done) }
}

func readTrayHostNotifications(ctx context.Context, conn net.Conn, decoder *json.Decoder) error {
	for {
		var notification hostNotification
		if err := decoder.Decode(&notification); err != nil {
			return err
		}
		if notification.Version != hostProtocolVersion {
			return fmt.Errorf("tray host sent unsupported notification protocol version %d", notification.Version)
		}
		switch notification.Action {
		case "exit-gui":
			runtime.EventsEmit(ctx, "onTrayHostExitGUI")
		case "menu-click":
			if notification.Event == "" {
				log.Printf("Tray host sent a menu click without an event")
				continue
			}
			runtime.EventsEmit(ctx, "onMenuItemClick", notification.Event)
		case "core-exit":
			if notification.Event == "" {
				log.Printf("Tray host sent a core exit without an event")
				continue
			}
			runtime.EventsEmit(ctx, notification.Event, notification.Error, notification.CorePID)
		case "core-state":
			emitTrayHostCoreState(ctx, notification.CoreRunning, notification.CorePID, notification.Error)
		default:
			log.Printf("Tray host sent unsupported notification %q", notification.Action)
		}
		if err := json.NewEncoder(conn).Encode(hostAcknowledgement{Version: hostProtocolVersion, OK: true}); err != nil {
			return fmt.Errorf("acknowledge tray host notification: %w", err)
		}
	}
}

func emitTrayHostCoreState(ctx context.Context, running bool, pid int, errorMessage string) {
	runtime.EventsEmit(ctx, "onTrayHostCoreState", map[string]any{
		"running": running,
		"pid":     pid,
		"error":   errorMessage,
	})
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
	retryDelays := [...]time.Duration{
		100 * time.Millisecond,
		200 * time.Millisecond,
		400 * time.Millisecond,
		800 * time.Millisecond,
		1600 * time.Millisecond,
		1600 * time.Millisecond,
	}
	for attempt := 0; ; attempt++ {
		connected, response, err := requestTrayHostResponse(request, hostRequestTimeout)
		if response.Error == guiRegistrationError && attempt < len(retryDelays) {
			time.Sleep(retryDelays[attempt])
			continue
		}
		if err != nil {
			return FlagResult{false, err.Error()}
		}
		if !connected || !validGUIExitDelay(response.GUIExitDelay) {
			return FlagResult{false, "tray host returned an invalid GUI exit delay"}
		}
		Env.GUIExitDelay = response.GUIExitDelay
		return FlagResult{true, string(response.GUIExitDelay)}
	}
}

func NotifyTrayGUIShown() error {
	_, err := requestTrayHost(hostRequest{Version: hostProtocolVersion, Action: "gui-window-shown", Args: []string{"--tray-instance-id=" + Env.TrayInstanceID}}, hostRequestTimeout)
	return err
}

func UpdateTrayFromGUI(action string, tray *TrayContent, menus []MenuItem) FlagResult {
	request := hostRequest{
		Version: hostProtocolVersion,
		Action:  action,
		Args:    []string{"--tray-instance-id=" + Env.TrayInstanceID},
		Tray:    tray,
		Menus:   menus,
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

func sendHostNotification(conn net.Conn, notification hostNotification) error {
	if err := conn.SetDeadline(time.Now().Add(hostRequestTimeout)); err != nil {
		return fmt.Errorf("set notification deadline: %w", err)
	}
	defer conn.SetDeadline(time.Time{})
	if err := json.NewEncoder(conn).Encode(notification); err != nil {
		return fmt.Errorf("send notification: %w", err)
	}
	var acknowledgement hostAcknowledgement
	if err := json.NewDecoder(io.LimitReader(conn, hostMessageLimit)).Decode(&acknowledgement); err != nil {
		return fmt.Errorf("read notification acknowledgement: %w", err)
	}
	if acknowledgement.Version != hostProtocolVersion || !acknowledgement.OK {
		if acknowledgement.Error != "" {
			return fmt.Errorf("GUI rejected notification: %s", acknowledgement.Error)
		}
		return fmt.Errorf("GUI returned an invalid notification acknowledgement (protocol %d)", acknowledgement.Version)
	}
	return nil
}
