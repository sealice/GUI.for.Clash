package bridge

import (
	"bufio"
	"context"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/energye/systray"
)

type HostCommand struct {
	Type    string      `json:"type"`
	Args    []string    `json:"args,omitempty"`
	Event   string      `json:"event,omitempty"`
	Minutes int         `json:"minutes,omitempty"`
	Admin   bool        `json:"admin,omitempty"`
	ShowUI  bool        `json:"showUI,omitempty"`
	Tray    TrayContent `json:"tray,omitempty"`
	Menus   []MenuItem  `json:"menus,omitempty"`
}

type hostResponse struct {
	Error string `json:"error,omitempty"`
}

func SendHostCommand(command HostCommand) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	conn, err := dialTrayHost(ctx, Env.DataDir, HostInstanceID)
	if err != nil {
		return fmt.Errorf("connect to background host: %w", err)
	}
	defer conn.Close()

	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return fmt.Errorf("set background host deadline: %w", err)
	}
	if err := json.NewEncoder(conn).Encode(command); err != nil {
		return fmt.Errorf("send background host command: %w", err)
	}

	var response hostResponse
	if err := json.NewDecoder(bufio.NewReader(conn)).Decode(&response); err != nil {
		return fmt.Errorf("read background host response: %w", err)
	}
	if response.Error != "" {
		return errors.New(response.Error)
	}
	return nil
}

type backgroundHost struct {
	mu           sync.Mutex
	trayMu       sync.Mutex
	listener     net.Listener
	release      func()
	icon         []byte
	tray         TrayContent
	menus        []MenuItem
	ui           *exec.Cmd
	timer        *time.Timer
	ready        chan struct{}
	closeGen     uint64
	stopping     bool
	guiHidden    bool
	guiExitDelay int
}

func RunBackgroundHost(icon []byte, args []string) error {
	listener, release, err := listenTrayHost(Env.DataDir, HostInstanceID)
	if err != nil {
		return fmt.Errorf("start background host listener: %w", err)
	}
	host := &backgroundHost{
		listener: listener,
		release:  release,
		icon:     icon,
		ready:    make(chan struct{}),
	}
	defer host.stop()

	go host.serve()
	RunHostTray(icon, host.show, func() {
		if err := host.restart(false); err != nil {
			log.Printf("Failed to restart application: %v", err)
		}
	}, host.exit, host.ready, func() {
		if slices.Contains(args, "--open-after-start") {
			go func() {
				if err := host.open(Env.LaunchArgs, true); err != nil {
					log.Printf("Failed to reopen UI after restart: %v", err)
				}
			}()
		}
	})
	return nil
}

func (h *backgroundHost) serve() {
	for {
		conn, err := h.listener.Accept()
		if err != nil {
			if !h.isStopping() {
				log.Printf("Background host IPC accept failed: %v", err)
			}
			return
		}
		go h.handleConnection(conn)
	}
}

func (h *backgroundHost) handleConnection(conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))

	var command HostCommand
	err := json.NewDecoder(io.LimitReader(conn, 1<<20)).Decode(&command)
	if err == nil {
		err = h.handle(command)
	}
	response := hostResponse{}
	if err != nil {
		response.Error = err.Error()
	}
	if writeErr := json.NewEncoder(conn).Encode(response); writeErr != nil {
		log.Printf("Failed to respond to background host command: %v", writeErr)
	}
}

func (h *backgroundHost) handle(command HostCommand) error {
	select {
	case <-h.ready:
	case <-time.After(5 * time.Second):
		return errors.New("background tray did not become ready")
	}

	switch command.Type {
	case "ping":
		return nil
	case "open":
		return h.open(command.Args, command.ShowUI)
	case "menu-click":
		return h.dispatchMenuWithVisibility(command.Event, command.ShowUI)
	case "schedule-close":
		h.mu.Lock()
		h.guiHidden = true
		h.guiExitDelay = command.Minutes
		h.mu.Unlock()
		return h.scheduleClose(command.Minutes)
	case "cancel-close":
		h.mu.Lock()
		h.closeGen++
		if h.timer != nil {
			h.timer.Stop()
			h.timer = nil
		}
		h.mu.Unlock()
		return nil
	case "tray-update":
		h.mu.Lock()
		h.tray = command.Tray
		h.menus = command.Menus
		tray, menus := h.tray, append([]MenuItem(nil), h.menus...)
		h.mu.Unlock()
		return h.updateTray(tray, menus)
	case "tray":
		h.mu.Lock()
		h.tray = command.Tray
		tray, menus := h.tray, append([]MenuItem(nil), h.menus...)
		h.mu.Unlock()
		return h.updateTray(tray, menus)
	case "menus":
		h.mu.Lock()
		h.menus = command.Menus
		tray, menus := h.tray, append([]MenuItem(nil), h.menus...)
		h.mu.Unlock()
		return h.updateTray(tray, menus)
	case "restart":
		return h.restart(command.Admin)
	case "exit":
		time.AfterFunc(150*time.Millisecond, h.exit)
		return nil
	default:
		return fmt.Errorf("unknown background host command %q", command.Type)
	}
}

func (h *backgroundHost) updateTray(tray TrayContent, menus []MenuItem) error {
	h.trayMu.Lock()
	defer h.trayMu.Unlock()
	if err := UpdateHostTray(h.icon, tray, menus, func(event string, showWindow bool) {
		if err := h.dispatchMenuWithVisibility(event, showWindow); err != nil {
			log.Printf("Failed to dispatch tray menu item: %v", err)
		}
	}, h.show, func() {
		if err := h.restart(false); err != nil {
			log.Printf("Failed to restart application: %v", err)
		}
	}, h.exit); err != nil {
		return err
	}
	return nil
}

func (h *backgroundHost) show() {
	if err := h.open([]string{"--tray-event"}, true); err != nil {
		log.Printf("Failed to show main window: %v", err)
	}
}

func (h *backgroundHost) open(args []string, show bool) error {
	h.mu.Lock()
	if h.stopping {
		h.mu.Unlock()
		return errors.New("background host is stopping")
	}
	if h.timer != nil {
		h.timer.Stop()
		h.timer = nil
	}
	h.closeGen++
	h.guiHidden = !show
	h.mu.Unlock()

	uiArgs := append([]string(nil), args...)
	if show {
		uiArgs = append(uiArgs, "--show-ui")
	} else {
		uiArgs = append(uiArgs, "--hide-ui")
	}
	return h.launchUI(uiArgs)
}

func (h *backgroundHost) dispatchMenuWithVisibility(event string, showWindow bool) error {
	if event == "" {
		return nil
	}

	h.mu.Lock()
	wasHidden := h.guiHidden || h.ui == nil
	h.mu.Unlock()

	if err := h.open([]string{"--tray-event=" + event}, showWindow); err != nil {
		return err
	}

	if wasHidden && !showWindow {
		return h.scheduleClose(h.guiExitDelay)
	}

	return nil
}

func (h *backgroundHost) launchUI(args []string) error {
	h.mu.Lock()
	if h.stopping {
		h.mu.Unlock()
		return errors.New("background host is stopping")
	}

	primary := h.ui
	if primary != nil {
		alive, err := IsProcessAlive(primary.Process)
		if err != nil {
			h.mu.Unlock()
			return fmt.Errorf("check UI process: %w", err)
		}
		if !alive {
			h.ui = nil
			primary = nil
		}
	}
	if primary == nil && slices.Contains(args, "--ui-close") {
		h.mu.Unlock()
		return nil
	}

	process, err := h.startUIProcess(args)
	if err != nil {
		h.mu.Unlock()
		return err
	}
	if primary == nil {
		h.ui = process
		go h.waitForUI(process)
	} else {
		go func() {
			if err := process.Wait(); err != nil {
				log.Printf("Secondary UI launch exited: %v", err)
			}
		}()
	}
	h.mu.Unlock()
	return nil
}

func (h *backgroundHost) startUIProcess(args []string) (*exec.Cmd, error) {
	launchArgs := append([]string(nil), Env.Args...)
	launchArgs = append(launchArgs, stripHostModeArgs(args)...)
	launchArgs = append(launchArgs, "--ui", "--host-instance="+HostInstanceID)
	exePath := filepath.Join(Env.BasePath, Env.AppName)

	process, err := StartManagedProcess(exePath, launchArgs)
	if err != nil {
		return nil, fmt.Errorf("start UI process: %w", err)
	}
	return process, nil
}

func (h *backgroundHost) waitForUI(process *exec.Cmd) {
	err := process.Wait()
	if err != nil {
		log.Printf("UI process exited: %v", err)
	}
	h.mu.Lock()
	if h.ui != nil && h.ui.Process.Pid == process.Process.Pid {
		h.ui = nil
		h.guiHidden = true
	}
	h.mu.Unlock()
}

func (h *backgroundHost) scheduleClose(minutes int) error {
	if !slices.Contains([]int{0, 1, 10, 30}, minutes) {
		return fmt.Errorf("unsupported WebView release delay: %d", minutes)
	}

	h.mu.Lock()
	h.closeGen++
	defer h.mu.Unlock()
	if h.timer != nil {
		h.timer.Stop()
		h.timer = nil
	}
	if minutes == 0 || h.ui == nil {
		return nil
	}
	generation := h.closeGen
	h.timer = time.AfterFunc(time.Duration(minutes)*time.Minute, func() {
		h.closeUIIfCurrent(generation)
	})
	return nil
}

func (h *backgroundHost) closeUIIfCurrent(generation uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.stopping || generation != h.closeGen {
		return
	}
	h.timer = nil
	if h.ui == nil {
		return
	}
	alive, err := IsProcessAlive(h.ui.Process)
	if err != nil {
		log.Printf("Failed to check UI process before release: %v", err)
		return
	}
	if !alive {
		return
	}
	process, err := h.startUIProcess([]string{"--ui-close"})
	if err != nil {
		log.Printf("Failed to close UI after delay: %v", err)
		return
	}
	go func() {
		if err := process.Wait(); err != nil {
			log.Printf("UI close request exited: %v", err)
		}
	}()
}

func (h *backgroundHost) restart(admin bool) error {
	h.mu.Lock()
	if h.stopping {
		h.mu.Unlock()
		return errors.New("background host is stopping")
	}
	h.mu.Unlock()

	args := append([]string(nil), Env.Args...)
	args = append(args, "--host", "--host-instance="+HostInstanceID, "--open-after-start")
	args = append(args, "--restart-from="+strconv.Itoa(os.Getpid()))
	if err := startApp(filepath.Join(Env.BasePath, Env.AppName), args, admin); err != nil {
		return fmt.Errorf("start replacement background host: %w", err)
	}
	time.AfterFunc(150*time.Millisecond, h.exit)
	return nil
}

func (h *backgroundHost) exit() {
	h.mu.Lock()
	if h.stopping {
		h.mu.Unlock()
		return
	}
	h.stopping = true
	h.closeGen++
	if h.timer != nil {
		h.timer.Stop()
		h.timer = nil
	}
	process := h.ui
	h.mu.Unlock()

	if process != nil {
		if err := process.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			log.Printf("Failed to stop UI process: %v", err)
		}
	}
	systray.Quit()
}

func (h *backgroundHost) stop() {
	h.exit()
	if h.release != nil {
		h.release()
	}
}

func (h *backgroundHost) isStopping() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.stopping
}

func stripInternalArgs(args []string) []string {
	return slices.DeleteFunc(slices.Clone(args), func(arg string) bool {
		return isInternalArg(arg) || strings.HasPrefix(arg, "--tray-event=") ||
			strings.HasPrefix(arg, "--restart-from=") || arg == "--open-after-start"
	})
}

func stripHostModeArgs(args []string) []string {
	return slices.DeleteFunc(slices.Clone(args), func(arg string) bool {
		return arg == "--host" || arg == "--ui" || strings.HasPrefix(arg, "--host-instance=")
	})
}

func RunLauncher(fs embed.FS, args []string) error {
	Initialize(fs, args)

	if Config.MultipleInstance {
		randomID := make([]byte, 12)
		if _, err := rand.Read(randomID); err != nil {
			return fmt.Errorf("create background host instance ID: %w", err)
		}
		HostInstanceID = hex.EncodeToString(randomID)
	}

	if !Config.MultipleInstance {
		if err := SendHostCommand(HostCommand{Type: "ping"}); err == nil {
			return openFromLauncher()
		}
	}

	hostArgs := append([]string{"--host", "--host-instance=" + HostInstanceID}, stripInternalArgs(args)...)
	if err := StartDetachedProcess(filepath.Join(Env.BasePath, Env.AppName), hostArgs); err != nil {
		return fmt.Errorf("start background host: %w", err)
	}

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if err := SendHostCommand(HostCommand{Type: "ping"}); err == nil {
			return openFromLauncher()
		}
		time.Sleep(100 * time.Millisecond)
	}
	return errors.New("background host did not become ready")
}

func openFromLauncher() error {
	return SendHostCommand(HostCommand{
		Type:   "open",
		Args:   Env.LaunchArgs,
		ShowUI: !Env.StartHidden,
	})
}
