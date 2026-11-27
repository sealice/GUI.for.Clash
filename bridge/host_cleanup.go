package bridge

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/shirou/gopsutil/v3/process"
	"gopkg.in/yaml.v3"
)

type hostExitSettings struct {
	CloseKernelOnExit   bool
	AutoSetSystemProxy  bool
	AutoSetSystemDNS    bool
	ProxyBypassList     string
	SystemProxyServices []string
	SystemDefaultDNS    string
}

func loadHostExitSettings(dataDir string) (hostExitSettings, error) {
	settings := hostExitSettings{
		CloseKernelOnExit:  true,
		AutoSetSystemProxy: true,
	}
	data, err := os.ReadFile(filepath.Join(dataDir, "user.yaml"))
	if errors.Is(err, os.ErrNotExist) {
		return settings, nil
	}
	if err != nil {
		return hostExitSettings{}, fmt.Errorf("read user settings for host shutdown: %w", err)
	}
	var persisted struct {
		CloseKernelOnExit   *bool    `yaml:"closeKernelOnExit"`
		AutoSetSystemProxy  *bool    `yaml:"autoSetSystemProxy"`
		AutoSetSystemDNS    bool     `yaml:"autoSetSystemDNS"`
		ProxyBypassList     string   `yaml:"proxyBypassList"`
		SystemProxyServices []string `yaml:"systemProxyServices"`
		SystemDefaultDNS    string   `yaml:"systemDefaultDNS"`
	}
	if err := yaml.Unmarshal(data, &persisted); err != nil {
		return hostExitSettings{}, fmt.Errorf("parse user settings for host shutdown: %w", err)
	}
	if persisted.CloseKernelOnExit != nil {
		settings.CloseKernelOnExit = *persisted.CloseKernelOnExit
	}
	if persisted.AutoSetSystemProxy != nil {
		settings.AutoSetSystemProxy = *persisted.AutoSetSystemProxy
	}
	settings.AutoSetSystemDNS = persisted.AutoSetSystemDNS
	settings.ProxyBypassList = persisted.ProxyBypassList
	settings.SystemProxyServices = persisted.SystemProxyServices
	settings.SystemDefaultDNS = persisted.SystemDefaultDNS
	return settings, nil
}

func cleanupHostServices(dataDir string) error {
	settings, err := loadHostExitSettings(dataDir)
	if err != nil {
		return err
	}
	if !settings.CloseKernelOnExit {
		return nil
	}

	coreStopped, stopErr := stopPersistedCore(dataDir)
	if !coreStopped {
		return stopErr
	}

	var cleanupErrors []error
	if stopErr != nil {
		cleanupErrors = append(cleanupErrors, stopErr)
	}
	if settings.AutoSetSystemProxy {
		if err := clearSystemProxyForHost(settings); err != nil {
			cleanupErrors = append(cleanupErrors, fmt.Errorf("clear system proxy: %w", err))
		}
	}
	if settings.AutoSetSystemDNS {
		if err := restoreSystemDNSForHost(settings); err != nil {
			cleanupErrors = append(cleanupErrors, fmt.Errorf("restore system DNS: %w", err))
		}
	}
	return errors.Join(cleanupErrors...)
}

func stopPersistedCore(dataDir string) (bool, error) {
	pidPath := filepath.Join(dataDir, "mihomo", "pid.txt")
	data, err := os.ReadFile(pidPath)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read core PID file: %w", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return false, fmt.Errorf("invalid core PID in %s", pidPath)
	}
	processHandle, err := os.FindProcess(pid)
	if err != nil {
		return false, fmt.Errorf("open core process %d: %w", pid, err)
	}
	alive, err := IsProcessAlive(processHandle)
	if err != nil {
		return false, fmt.Errorf("check core process %d: %w", pid, err)
	}
	if !alive {
		if err := os.Remove(pidPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return true, fmt.Errorf("remove stale core PID file: %w", err)
		}
		return true, nil
	}
	core, err := process.NewProcess(int32(pid))
	if err != nil {
		return false, fmt.Errorf("inspect core process %d: %w", pid, err)
	}
	name, err := core.Name()
	if err != nil {
		return false, fmt.Errorf("read process name for PID %d: %w", pid, err)
	}
	switch strings.ToLower(name) {
	case "mihomo", "mihomo.exe", "mihomo-alpha", "mihomo-alpha.exe":
	default:
		return false, fmt.Errorf("refusing to stop PID %d: process name %q is not Mihomo", pid, name)
	}
	if err := SendExitSignal(processHandle); err != nil {
		alive, aliveErr := IsProcessAlive(processHandle)
		if aliveErr != nil || alive {
			if aliveErr != nil {
				return false, fmt.Errorf("send exit signal to core %d: %v; inspect process: %w", pid, err, aliveErr)
			}
			return false, fmt.Errorf("send exit signal to core %d: %w", pid, err)
		}
	}
	if err := waitForProcessExitWithTimeout(processHandle, 5); err != nil {
		return false, fmt.Errorf("stop core process %d: %w", pid, err)
	}
	if err := os.Remove(pidPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return true, fmt.Errorf("remove core PID file: %w", err)
	}
	return true, nil
}

func clearSystemProxyForHost(settings hostExitSettings) error {
	switch Env.OS {
	case "windows":
		return setWindowsSystemProxy("", false, "mixed", settings.ProxyBypassList)
	case "darwin":
		return setDarwinSystemProxy("", false, "mixed", settings.ProxyBypassList, settings.SystemProxyServices)
	case "linux":
		return setLinuxSystemProxy("", false, "mixed", settings.ProxyBypassList)
	default:
		return fmt.Errorf("unsupported operating system %q", Env.OS)
	}
}

func restoreSystemDNSForHost(settings hostExitSettings) error {
	switch Env.OS {
	case "darwin":
		return setDarwinSystemDNS(settings.SystemDefaultDNS, settings.SystemProxyServices)
	case "linux":
		return setLinuxSystemDNS(settings.SystemDefaultDNS, settings.SystemProxyServices)
	default:
		return nil
	}
}
