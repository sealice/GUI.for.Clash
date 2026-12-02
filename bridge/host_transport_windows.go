//go:build windows

package bridge

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"time"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const windowsPersonalizeRegistryKey = `Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`

func taskbarThemedTrayIconPath(path string, useSystemTheme bool) (string, error) {
	if !useSystemTheme {
		return path, nil
	}
	dark, err := windowsTaskbarUsesDarkTheme()
	if err != nil {
		return "", err
	}
	return trayIconPathForTheme(path, dark), nil
}

func watchTaskbarTheme(stop <-chan struct{}, shouldWatch func() bool, onChange func()) {
	var lastDark bool
	known := false
	lastError := ""

	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			if !shouldWatch() {
				known = false
				lastError = ""
				continue
			}
			dark, err := windowsTaskbarUsesDarkTheme()
			if err != nil {
				if err.Error() != lastError {
					log.Printf("Failed to read Windows taskbar theme: %v", err)
					lastError = err.Error()
				}
				known = false
				continue
			}
			lastError = ""
			if !known || dark != lastDark {
				lastDark = dark
				known = true
				onChange()
			}
		}
	}
}

func windowsTaskbarUsesDarkTheme() (bool, error) {
	key, err := registry.OpenKey(registry.CURRENT_USER, windowsPersonalizeRegistryKey, registry.QUERY_VALUE)
	if err != nil {
		return false, fmt.Errorf("open Windows personalization registry key: %w", err)
	}
	defer key.Close()

	systemUsesLightTheme, _, err := key.GetIntegerValue("SystemUsesLightTheme")
	if err != nil {
		return false, fmt.Errorf("read Windows taskbar theme: %w", err)
	}
	switch systemUsesLightTheme {
	case 0:
		return true, nil
	case 1:
		return false, nil
	default:
		return false, fmt.Errorf("unexpected SystemUsesLightTheme value %d", systemUsesLightTheme)
	}
}

func trayHostPipeName(dataDir, instanceID string) string {
	return `\\.\pipe\GUI.for.Clash-` + hostEndpointName(dataDir, instanceID)
}

func listenTrayHost(dataDir, instanceID string) (net.Listener, func(), error) {
	mutexName, err := windows.UTF16PtrFromString(`Local\GUI.for.Clash-` + hostEndpointName(dataDir, instanceID))
	if err != nil {
		return nil, nil, fmt.Errorf("create tray host mutex name: %w", err)
	}
	mutex, err := windows.CreateMutex(nil, false, mutexName)
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		_ = windows.CloseHandle(mutex)
		return nil, nil, fmt.Errorf("tray host already owns this data directory")
	}
	if err != nil {
		return nil, nil, fmt.Errorf("create tray host mutex: %w", err)
	}

	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		_ = windows.CloseHandle(mutex)
		return nil, nil, fmt.Errorf("get current user SID: %w", err)
	}
	sid := user.User.Sid.String()
	listener, err := winio.ListenPipe(trayHostPipeName(dataDir, instanceID), &winio.PipeConfig{
		SecurityDescriptor: "D:P(A;;GA;;;" + sid + ")",
	})
	if err != nil {
		_ = windows.CloseHandle(mutex)
		return nil, nil, err
	}
	return listener, func() {
		_ = listener.Close()
		_ = windows.CloseHandle(mutex)
	}, nil
}

func dialTrayHost(ctx context.Context, dataDir, instanceID string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return winio.DialPipeContext(ctx, trayHostPipeName(dataDir, instanceID))
}
