package bridge

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadHostExitSettingsDefaultsAndPersistedValues(t *testing.T) {
	dataDir := t.TempDir()
	settings, err := loadHostExitSettings(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if !settings.CloseKernelOnExit || !settings.AutoSetSystemProxy || settings.AutoSetSystemDNS || settings.AutoRecoverKernel {
		t.Fatalf("unexpected defaults: %#v", settings)
	}

	userSettings := `closeKernelOnExit: false
autoSetSystemProxy: false
autoSetSystemDNS: true
autoRecoverKernel: true
proxyBypassList: localhost
systemProxyServices:
  - Wi-Fi
systemDefaultDNS: 1.1.1.1,8.8.8.8
`
	if err := os.WriteFile(filepath.Join(dataDir, "user.yaml"), []byte(userSettings), 0600); err != nil {
		t.Fatal(err)
	}
	settings, err = loadHostExitSettings(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if settings.CloseKernelOnExit || settings.AutoSetSystemProxy || !settings.AutoSetSystemDNS || !settings.AutoRecoverKernel {
		t.Fatalf("persisted booleans not loaded: %#v", settings)
	}
	if settings.ProxyBypassList != "localhost" || settings.SystemDefaultDNS != "1.1.1.1,8.8.8.8" {
		t.Fatalf("persisted values not loaded: %#v", settings)
	}
	if len(settings.SystemProxyServices) != 1 || settings.SystemProxyServices[0] != "Wi-Fi" {
		t.Fatalf("proxy services not loaded: %#v", settings.SystemProxyServices)
	}
}

func TestCleanupHostServicesHonorsCloseKernelSetting(t *testing.T) {
	dataDir := t.TempDir()
	coreDir := filepath.Join(dataDir, "mihomo")
	if err := os.MkdirAll(coreDir, 0700); err != nil {
		t.Fatal(err)
	}
	pidPath := filepath.Join(coreDir, "pid.txt")
	if err := os.WriteFile(pidPath, []byte("not-a-pid"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "user.yaml"), []byte("closeKernelOnExit: false\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := cleanupHostServices(dataDir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(pidPath); err != nil {
		t.Fatalf("Host should leave core state untouched when closeKernelOnExit is false: %v", err)
	}
}

func TestStopPersistedCoreRejectsInvalidPid(t *testing.T) {
	dataDir := t.TempDir()
	coreDir := filepath.Join(dataDir, "mihomo")
	if err := os.MkdirAll(coreDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(coreDir, "pid.txt"), []byte("0"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := stopPersistedCore(dataDir); err == nil {
		t.Fatal("expected invalid core PID to be rejected")
	}
}
