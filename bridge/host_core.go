package bridge

import (
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/shirou/gopsutil/v3/process"
)

type managedCore struct {
	cmd      *exec.Cmd
	pid      int
	pidPath  string
	endEvent string
}

func (s *trayHostState) startCore(path string, args []string, options ExecOptions, endEvent string) (int, error) {
	if path == "" || options.PidFile == "" || options.LogFile == "" {
		return 0, errors.New("core path, PID file, and log file are required")
	}
	if len(endEvent) > 256 {
		return 0, errors.New("core exit event is too long")
	}

	exePath := resolvePath(path)
	if _, err := os.Stat(exePath); errors.Is(err, os.ErrNotExist) {
		exePath = path
	} else if err != nil {
		return 0, fmt.Errorf("inspect core executable: %w", err)
	}
	if !isMihomoExecutable(exePath) {
		return 0, fmt.Errorf("refusing to start non-Mihomo executable %q", exePath)
	}

	pidPath := resolvePath(options.PidFile)
	logPath := resolvePath(options.LogFile)
	expectedPIDPath := filepath.Join(Env.DataDir, "mihomo", "pid.txt")
	expectedLogPath := filepath.Join(Env.DataDir, "mihomo", "mihomo.log")
	if !samePath(pidPath, expectedPIDPath) || !samePath(logPath, expectedLogPath) {
		return 0, errors.New("core PID and log files must be inside the Mihomo data directory")
	}

	s.coreMu.Lock()
	defer s.coreMu.Unlock()
	if s.core != nil {
		return 0, fmt.Errorf("Mihomo process %d is already managed by the tray host", s.core.pid)
	}
	if err := rejectExistingCore(pidPath); err != nil {
		return 0, err
	}

	if err := os.MkdirAll(filepath.Dir(logPath), os.ModePerm); err != nil {
		return 0, fmt.Errorf("create core log directory: %w", err)
	}
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		return 0, fmt.Errorf("open core log file: %w", err)
	}

	cmd := exec.Command(exePath, args...)
	SetCmdWindowHidden(cmd)
	if options.WorkingDirectory != "" {
		cmd.Dir = resolvePath(options.WorkingDirectory)
	}
	cmd.Env = os.Environ()
	for key, value := range options.Env {
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return 0, fmt.Errorf("start Mihomo: %w", err)
	}
	_ = logFile.Close()

	pid := cmd.Process.Pid
	if err := os.MkdirAll(filepath.Dir(pidPath), os.ModePerm); err != nil {
		_ = SendExitSignal(cmd.Process)
		_ = waitForProcessExitWithTimeout(cmd.Process, 10)
		_ = cmd.Wait()
		return 0, fmt.Errorf("create core PID directory: %w", err)
	}
	if err := os.WriteFile(pidPath, []byte(strconv.Itoa(pid)), os.ModePerm); err != nil {
		_ = SendExitSignal(cmd.Process)
		_ = waitForProcessExitWithTimeout(cmd.Process, 10)
		_ = cmd.Wait()
		return 0, fmt.Errorf("write core PID file: %w", err)
	}

	core := &managedCore{cmd: cmd, pid: pid, pidPath: pidPath, endEvent: endEvent}
	s.core = core
	go s.waitForCore(core)
	return pid, nil
}

func (s *trayHostState) waitForCore(core *managedCore) {
	err := core.cmd.Wait()
	removePIDFileIfMatches(core.pidPath, core.pid)

	s.coreMu.Lock()
	if s.core == core {
		s.core = nil
	}
	s.coreMu.Unlock()

	if core.endEvent == "" {
		return
	}
	notification := hostNotification{
		Version: hostProtocolVersion,
		Action:  "core-exit",
		Event:   core.endEvent,
	}
	if err != nil {
		notification.Error = err.Error()
	}
	s.mu.Lock()
	conn := s.guiConn
	if conn != nil {
		if notifyErr := sendHostNotification(conn, notification); notifyErr != nil {
			log.Printf("Failed to notify GUI that core %d exited: %v", core.pid, notifyErr)
			if s.guiConn == conn {
				s.guiConn = nil
			}
		}
	}
	s.mu.Unlock()
}

func (s *trayHostState) stopCore(pid, timeout int) error {
	if pid <= 0 {
		return errors.New("invalid core PID")
	}
	if timeout <= 0 || timeout > 120 {
		return errors.New("core stop timeout must be between 1 and 120 seconds")
	}

	s.coreMu.Lock()
	core := s.core
	if core != nil && core.pid != pid {
		s.coreMu.Unlock()
		return fmt.Errorf("refusing to stop unmanaged PID %d", pid)
	}
	s.coreMu.Unlock()

	if core != nil {
		return stopCoreProcess(core.cmd.Process, timeout)
	}
	return stopPersistedCoreProcess(Env.DataDir, pid, timeout)
}

func stopCoreProcess(processHandle *os.Process, timeout int) error {
	if err := SendExitSignal(processHandle); err != nil {
		alive, aliveErr := IsProcessAlive(processHandle)
		if aliveErr != nil {
			return fmt.Errorf("send exit signal to core %d: %v; inspect process: %w", processHandle.Pid, err, aliveErr)
		}
		if alive {
			log.Printf("Graceful exit signal failed for core %d; waiting for forced termination: %v", processHandle.Pid, err)
		}
	}
	if err := waitForProcessExitWithTimeout(processHandle, timeout); err != nil {
		return fmt.Errorf("stop core process %d: %w", processHandle.Pid, err)
	}
	return nil
}

func stopPersistedCoreProcess(dataDir string, pid, timeout int) error {
	pidPath := filepath.Join(dataDir, "mihomo", "pid.txt")
	data, err := os.ReadFile(pidPath)
	if err != nil {
		return fmt.Errorf("read core PID file: %w", err)
	}
	filePID, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || filePID != pid {
		return fmt.Errorf("refusing to stop PID %d: it does not match the core PID file", pid)
	}
	processHandle, err := os.FindProcess(pid)
	if err != nil {
		return fmt.Errorf("open core process %d: %w", pid, err)
	}
	alive, err := IsProcessAlive(processHandle)
	if err != nil {
		return fmt.Errorf("check core process %d: %w", pid, err)
	}
	if !alive {
		removePIDFileIfMatches(pidPath, pid)
		return nil
	}
	coreProcess, err := process.NewProcess(int32(pid))
	if err != nil {
		return fmt.Errorf("inspect core process %d: %w", pid, err)
	}
	name, err := coreProcess.Name()
	if err != nil {
		return fmt.Errorf("read process name for PID %d: %w", pid, err)
	}
	if !isMihomoProcessName(name) {
		return fmt.Errorf("refusing to stop PID %d: process name %q is not Mihomo", pid, name)
	}
	if err := stopCoreProcess(processHandle, timeout); err != nil {
		return err
	}
	removePIDFileIfMatches(pidPath, pid)
	return nil
}

func rejectExistingCore(pidPath string) error {
	data, err := os.ReadFile(pidPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read existing core PID file: %w", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return fmt.Errorf("invalid core PID in %s", pidPath)
	}
	processHandle, err := os.FindProcess(pid)
	if err != nil {
		return fmt.Errorf("inspect existing core process %d: %w", pid, err)
	}
	alive, err := IsProcessAlive(processHandle)
	if err != nil {
		return fmt.Errorf("check existing core process %d: %w", pid, err)
	}
	if !alive {
		removePIDFileIfMatches(pidPath, pid)
		return nil
	}
	coreProcess, err := process.NewProcess(int32(pid))
	if err != nil {
		return fmt.Errorf("inspect existing core process %d: %w", pid, err)
	}
	name, err := coreProcess.Name()
	if err != nil {
		return fmt.Errorf("read process name for PID %d: %w", pid, err)
	}
	if !isMihomoProcessName(name) {
		return fmt.Errorf("refusing to overwrite PID file for unrelated process %d (%q)", pid, name)
	}
	return fmt.Errorf("Mihomo process %d is already running", pid)
}

func removePIDFileIfMatches(pidPath string, pid int) {
	data, err := os.ReadFile(pidPath)
	if err != nil || strings.TrimSpace(string(data)) != strconv.Itoa(pid) {
		return
	}
	if err := os.Remove(pidPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("Failed to remove core PID file %q: %v", pidPath, err)
	}
}

func isMihomoExecutable(path string) bool {
	if !samePath(filepath.Dir(path), filepath.Join(Env.DataDir, "mihomo")) {
		return false
	}
	switch strings.ToLower(filepath.Base(path)) {
	case "mihomo", "mihomo.exe", "mihomo-alpha", "mihomo-alpha.exe":
		return true
	default:
		return false
	}
}

func isMihomoProcessName(name string) bool {
	switch strings.ToLower(name) {
	case "mihomo", "mihomo.exe", "mihomo-alpha", "mihomo-alpha.exe":
		return true
	default:
		return false
	}
}

func samePath(left, right string) bool {
	left = filepath.Clean(left)
	right = filepath.Clean(right)
	if os.PathSeparator == '\\' {
		return strings.EqualFold(left, right)
	}
	return left == right
}

func (a *App) StartCoreProcess(path string, args []string, endEvent string, options ExecOptions) FlagResult {
	if !Env.TrayHostManaged {
		return a.ExecBackground(path, args, "", endEvent, options)
	}
	request := hostRequest{
		Version:      hostProtocolVersion,
		Action:       "start-core",
		Args:         []string{"--tray-instance-id=" + Env.TrayInstanceID},
		CorePath:     path,
		CoreArgs:     args,
		CoreOptions:  options,
		CoreEndEvent: endEvent,
	}
	connected, response, err := requestTrayHostResponse(request, hostRequestTimeout)
	if err != nil {
		return FlagResult{false, err.Error()}
	}
	if !connected || response.PID <= 0 {
		return FlagResult{false, "tray host returned an invalid core PID"}
	}
	return FlagResult{true, strconv.Itoa(response.PID)}
}

func (a *App) StopCoreProcess(pid, timeout int) FlagResult {
	if !Env.TrayHostManaged {
		return a.KillProcess(pid, timeout)
	}
	request := hostRequest{
		Version: hostProtocolVersion,
		Action:  "stop-core",
		Args:    []string{"--tray-instance-id=" + Env.TrayInstanceID},
		CorePID: pid,
		Timeout: timeout,
	}
	connected, err := requestTrayHost(request, time.Duration(timeout+5)*time.Second)
	if err != nil {
		return FlagResult{false, err.Error()}
	}
	if !connected {
		return FlagResult{false, "tray host is not available"}
	}
	return FlagResult{true, "Success"}
}
