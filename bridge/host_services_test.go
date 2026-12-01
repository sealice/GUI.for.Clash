package bridge

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestHostServiceJournalRoundTrip(t *testing.T) {
	dataDir := t.TempDir()
	want := hostServiceJournal{
		CleanShutdown:       false,
		SystemProxyActive:   true,
		ProxyBypassList:     "localhost",
		SystemProxyServices: []string{"Wi-Fi"},
		SystemDNSActive:     true,
		SystemDefaultDNS:    "1.1.1.1,8.8.8.8",
		SystemDNSServices:   []string{"Wi-Fi"},
	}
	if err := saveHostServiceJournal(dataDir, want); err != nil {
		t.Fatal(err)
	}
	got, exists, err := loadHostServiceJournal(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if !exists {
		t.Fatal("expected saved journal to exist")
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("loaded journal = %#v, want %#v", got, want)
	}
}

func TestPrepareHostServicesForRunResetsUncleanMarker(t *testing.T) {
	dataDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dataDir, "user.yaml"), []byte("closeKernelOnExit: true\nautoSetSystemProxy: false\nautoSetSystemDNS: false\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := saveHostServiceJournal(dataDir, hostServiceJournal{}); err != nil {
		t.Fatal(err)
	}

	if err := prepareHostServicesForRun(dataDir); err != nil {
		t.Fatal(err)
	}
	journal, exists, err := loadHostServiceJournal(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if !exists || journal.CleanShutdown {
		t.Fatalf("Host should record its active run: %#v", journal)
	}
}

func TestPrepareHostServicesForRunPreservesCleanServices(t *testing.T) {
	dataDir := t.TempDir()
	settings := "closeKernelOnExit: false\nautoSetSystemProxy: false\nautoSetSystemDNS: false\n"
	if err := os.WriteFile(filepath.Join(dataDir, "user.yaml"), []byte(settings), 0600); err != nil {
		t.Fatal(err)
	}
	journal := hostServiceJournal{
		CleanShutdown:     true,
		SystemProxyActive: true,
		ProxyBypassList:   "localhost",
	}
	if err := saveHostServiceJournal(dataDir, journal); err != nil {
		t.Fatal(err)
	}

	if err := prepareHostServicesForRun(dataDir); err != nil {
		t.Fatal(err)
	}
	got, _, err := loadHostServiceJournal(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if got.CleanShutdown || !got.SystemProxyActive || got.ProxyBypassList != "localhost" {
		t.Fatalf("clean service state was not preserved: %#v", got)
	}
}

func TestCleanupHostServicesPreservesServicesWhenNotAutoManaged(t *testing.T) {
	dataDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dataDir, "user.yaml"), []byte("closeKernelOnExit: true\nautoSetSystemProxy: false\nautoSetSystemDNS: false\n"), 0600); err != nil {
		t.Fatal(err)
	}
	journal := hostServiceJournal{
		SystemProxyActive: true,
		SystemDNSActive:   true,
	}
	if err := saveHostServiceJournal(dataDir, journal); err != nil {
		t.Fatal(err)
	}

	if err := cleanupHostServices(dataDir); err != nil {
		t.Fatal(err)
	}
	got, _, err := loadHostServiceJournal(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if !got.SystemProxyActive || !got.SystemDNSActive {
		t.Fatalf("services should remain recorded when auto-management is disabled: %#v", got)
	}
}

func TestCleanupHostServicesRestoresJournaledServices(t *testing.T) {
	dataDir := t.TempDir()
	settings := `closeKernelOnExit: true
autoSetSystemProxy: true
autoSetSystemDNS: true
systemDefaultDNS: 1.1.1.1,8.8.8.8
systemProxyServices:
  - Current Service
`
	if err := os.WriteFile(filepath.Join(dataDir, "user.yaml"), []byte(settings), 0600); err != nil {
		t.Fatal(err)
	}
	journal := hostServiceJournal{
		SystemProxyPending:  true,
		ProxyBypassList:     "localhost",
		SystemProxyServices: []string{"Stored Proxy Service"},
		SystemDNSActive:     true,
		SystemDefaultDNS:    "9.9.9.9",
		SystemDNSServices:   []string{"Stored DNS Service"},
	}
	if err := saveHostServiceJournal(dataDir, journal); err != nil {
		t.Fatal(err)
	}

	proxyCalls := 0
	dnsCalls := 0
	err := cleanupHostServicesWith(dataDir, func(got hostExitSettings) error {
		proxyCalls++
		if got.ProxyBypassList != "localhost" || !reflect.DeepEqual(got.SystemProxyServices, []string{"Stored Proxy Service"}) {
			t.Fatalf("unexpected proxy recovery settings: %#v", got)
		}
		return nil
	}, func(got hostExitSettings) error {
		dnsCalls++
		if got.SystemDefaultDNS != "9.9.9.9" || !reflect.DeepEqual(got.SystemProxyServices, []string{"Stored DNS Service"}) {
			t.Fatalf("unexpected DNS recovery settings: %#v", got)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if proxyCalls != 1 || dnsCalls != 1 {
		t.Fatalf("cleanup calls: proxy=%d DNS=%d", proxyCalls, dnsCalls)
	}
	got, _, err := loadHostServiceJournal(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if got.SystemProxyPending || got.SystemProxyActive || got.SystemDNSPending || got.SystemDNSActive {
		t.Fatalf("journal should be clear after successful recovery: %#v", got)
	}
}

func TestCleanupHostServicesRetainsFailedRecoveryForRetry(t *testing.T) {
	dataDir := t.TempDir()
	settings := "closeKernelOnExit: true\nautoSetSystemProxy: true\nautoSetSystemDNS: true\n"
	if err := os.WriteFile(filepath.Join(dataDir, "user.yaml"), []byte(settings), 0600); err != nil {
		t.Fatal(err)
	}
	if err := saveHostServiceJournal(dataDir, hostServiceJournal{
		SystemProxyActive: true,
		SystemDNSActive:   true,
	}); err != nil {
		t.Fatal(err)
	}
	restoreErr := errors.New("test proxy restore failure")
	err := cleanupHostServicesWith(dataDir, func(hostExitSettings) error {
		return restoreErr
	}, func(hostExitSettings) error {
		return nil
	})
	if !errors.Is(err, restoreErr) {
		t.Fatalf("cleanup error = %v, want %v", err, restoreErr)
	}
	got, _, err := loadHostServiceJournal(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if !got.SystemProxyActive || got.SystemDNSActive {
		t.Fatalf("journal should retain failed service for retry: %#v", got)
	}
}

func TestMarkHostServicesClean(t *testing.T) {
	dataDir := t.TempDir()
	if err := markHostServicesClean(dataDir); err != nil {
		t.Fatal(err)
	}
	journal, exists, err := loadHostServiceJournal(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if !exists || !journal.CleanShutdown {
		t.Fatalf("expected clean Host shutdown marker, got %#v", journal)
	}
}
