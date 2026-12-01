package bridge

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"gopkg.in/yaml.v3"
)

type hostServiceJournal struct {
	CleanShutdown       bool     `yaml:"cleanShutdown"`
	SystemProxyActive   bool     `yaml:"systemProxyActive"`
	SystemProxyPending  bool     `yaml:"systemProxyPending"`
	ProxyBypassList     string   `yaml:"proxyBypassList,omitempty"`
	SystemProxyServices []string `yaml:"systemProxyServices,omitempty"`
	SystemDNSActive     bool     `yaml:"systemDNSActive"`
	SystemDNSPending    bool     `yaml:"systemDNSPending"`
	SystemDefaultDNS    string   `yaml:"systemDefaultDNS,omitempty"`
	SystemDNSServices   []string `yaml:"systemDNSServices,omitempty"`
}

func loadHostServiceJournal(dataDir string) (hostServiceJournal, bool, error) {
	path := filepath.Join(dataDir, "host-services.yaml")
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return hostServiceJournal{}, false, nil
	}
	if err != nil {
		return hostServiceJournal{}, false, fmt.Errorf("read host service journal: %w", err)
	}
	var journal hostServiceJournal
	if err := yaml.Unmarshal(data, &journal); err != nil {
		return hostServiceJournal{}, false, fmt.Errorf("parse host service journal: %w", err)
	}
	return journal, true, nil
}

func saveHostServiceJournal(dataDir string, journal hostServiceJournal) error {
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		return fmt.Errorf("create host service journal directory: %w", err)
	}
	data, err := yaml.Marshal(journal)
	if err != nil {
		return fmt.Errorf("encode host service journal: %w", err)
	}
	tempFile, err := os.CreateTemp(dataDir, ".host-services-*.yaml")
	if err != nil {
		return fmt.Errorf("create host service journal temp file: %w", err)
	}
	tempPath := tempFile.Name()
	defer os.Remove(tempPath)
	if err := tempFile.Chmod(0600); err != nil {
		_ = tempFile.Close()
		return fmt.Errorf("secure host service journal: %w", err)
	}
	if _, err := tempFile.Write(data); err != nil {
		_ = tempFile.Close()
		return fmt.Errorf("write host service journal: %w", err)
	}
	if err := tempFile.Sync(); err != nil {
		_ = tempFile.Close()
		return fmt.Errorf("flush host service journal: %w", err)
	}
	if err := tempFile.Close(); err != nil {
		return fmt.Errorf("close host service journal: %w", err)
	}
	if err := os.Rename(tempPath, filepath.Join(dataDir, "host-services.yaml")); err != nil {
		return fmt.Errorf("replace host service journal: %w", err)
	}
	return nil
}

func prepareHostServicesForRun(dataDir string) error {
	journal, exists, err := loadHostServiceJournal(dataDir)
	if err != nil {
		return err
	}
	shouldRecover := exists && !journal.CleanShutdown
	if exists && journal.CleanShutdown {
		settings, err := loadHostExitSettings(dataDir)
		if err != nil {
			return err
		}
		shouldRecover = settings.CloseKernelOnExit &&
			((settings.AutoSetSystemProxy && journal.SystemProxyActive) ||
				(settings.AutoSetSystemDNS && journal.SystemDNSActive))
	}
	if !exists {
		pidPath := filepath.Join(dataDir, "mihomo", "pid.txt")
		if _, err := os.Stat(pidPath); err == nil {
			if err := cleanupHostServices(dataDir); err != nil {
				return fmt.Errorf("recover legacy core services: %w", err)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("inspect legacy core PID file: %w", err)
		}
	}
	if shouldRecover {
		if err := cleanupHostServices(dataDir); err != nil {
			return fmt.Errorf("recover services from an unclean Host shutdown: %w", err)
		}
		journal, _, err = loadHostServiceJournal(dataDir)
		if err != nil {
			return err
		}
	}
	journal.CleanShutdown = false
	return saveHostServiceJournal(dataDir, journal)
}

func markHostServicesClean(dataDir string) error {
	journal, _, err := loadHostServiceJournal(dataDir)
	if err != nil {
		return err
	}
	journal.CleanShutdown = true
	return saveHostServiceJournal(dataDir, journal)
}

func (s *trayHostState) setSystemProxy(server string, enabled bool, proxyType string, bypass string, services []string) error {
	s.serviceMu.Lock()
	defer s.serviceMu.Unlock()

	journal, _, err := loadHostServiceJournal(s.dataDir)
	if err != nil {
		return err
	}
	journal.CleanShutdown = false
	journal.SystemProxyPending = true
	journal.SystemProxyActive = enabled
	journal.ProxyBypassList = bypass
	journal.SystemProxyServices = slices.Clone(services)
	if err := saveHostServiceJournal(s.dataDir, journal); err != nil {
		return err
	}
	if err := applySystemProxy(server, enabled, proxyType, bypass, services); err != nil {
		return fmt.Errorf("apply system proxy: %w", err)
	}
	journal.SystemProxyPending = false
	if !enabled {
		journal.ProxyBypassList = ""
		journal.SystemProxyServices = nil
	}
	return saveHostServiceJournal(s.dataDir, journal)
}

func (s *trayHostState) setSystemDNS(servers string, services []string) error {
	s.serviceMu.Lock()
	defer s.serviceMu.Unlock()

	settings, err := loadHostExitSettings(s.dataDir)
	if err != nil {
		return err
	}
	journal, _, err := loadHostServiceJournal(s.dataDir)
	if err != nil {
		return err
	}
	journal.CleanShutdown = false
	journal.SystemDNSPending = true
	journal.SystemDNSActive = servers != settings.SystemDefaultDNS
	journal.SystemDefaultDNS = settings.SystemDefaultDNS
	journal.SystemDNSServices = slices.Clone(services)
	if err := saveHostServiceJournal(s.dataDir, journal); err != nil {
		return err
	}
	if err := applySystemDNS(servers, services); err != nil {
		return fmt.Errorf("apply system DNS: %w", err)
	}
	journal.SystemDNSPending = false
	if !journal.SystemDNSActive {
		journal.SystemDefaultDNS = ""
		journal.SystemDNSServices = nil
	}
	return saveHostServiceJournal(s.dataDir, journal)
}
