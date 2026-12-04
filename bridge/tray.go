package bridge

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"

	"github.com/energye/systray"
	"github.com/wailsapp/wails/v2/pkg/runtime"
)

func trayIconPathForTheme(path string, dark bool) string {
	if strings.HasSuffix(path, "_dark.ico") {
		if dark {
			return path
		}
		return strings.TrimSuffix(path, "_dark.ico") + "_light.ico"
	}
	if strings.HasSuffix(path, "_light.ico") {
		if !dark {
			return path
		}
		return strings.TrimSuffix(path, "_light.ico") + "_dark.ico"
	}
	return path
}

func hostEndpointName(dataDir, instanceID string) string {
	sum := sha256.Sum256([]byte(filepath.Clean(dataDir) + "\x00" + instanceID))
	return hex.EncodeToString(sum[:16])
}

var (
	trayHostManaged bool
)

func SetTrayHostManaged(managed bool) {
	trayHostManaged = managed
}

func CreateTray(a *App, icon []byte) (trayStart, trayEnd func()) {
	return systray.RunWithExternalLoop(func() {
		systray.SetIcon(icon)
		systray.SetTooltip("GUI.for.Cores")

		systray.SetOnRClick(func(menu systray.IMenu) { menu.ShowMenu() })
		systray.SetOnClick(func(menu systray.IMenu) {
			if Env.OS == "darwin" {
				menu.ShowMenu()
			} else {
				a.ShowMainWindow()
			}
		})

		addClickMenuItem := func(title, tooltip string, action func()) {
			m := systray.AddMenuItem(title, tooltip)
			m.Click(action)
		}

		// Ensure the tray is still available if rolling-release fails
		addClickMenuItem("Show", "Show", func() { a.ShowMainWindow() })
		addClickMenuItem("Restart", "Restart", func() { a.RestartApp(Env.IsPrivileged) })
		addClickMenuItem("Exit", "Exit", func() { a.ExitApp() })
	}, nil)
}

func RunHostTray(icon []byte, show, restart, exit func(), ready chan<- struct{}, onReady func()) {
	goruntime.LockOSThread()
	defer goruntime.UnlockOSThread()

	systray.Run(func() {
		systray.SetIcon(icon)
		systray.SetTooltip("GUI.for.Cores")

		systray.SetOnRClick(func(menu systray.IMenu) { menu.ShowMenu() })
		systray.SetOnClick(func(menu systray.IMenu) {
			if Env.OS == "darwin" {
				menu.ShowMenu()
			} else {
				show()
			}
		})

		addHostMenuItem := func(title, tooltip string, action func()) {
			item := systray.AddMenuItem(title, tooltip)
			item.Click(action)
		}
		addHostMenuItem("Show", "Show", show)
		addHostMenuItem("Restart", "Restart", restart)
		addHostMenuItem("Exit", "Exit", exit)
		close(ready)
		onReady()
	}, nil)
}

func (a *App) UpdateTray(tray TrayContent) {
	log.Printf("UpdateTray")
	if err := SendHostCommand(HostCommand{Type: "tray", Tray: tray}); err != nil {
		log.Printf("Failed to update background tray: %v", err)
	}
	if tray.Title != "" {
		runtime.WindowSetTitle(a.Ctx, tray.Title)
	}
}

func (a *App) UpdateTrayMenus(menus []MenuItem) {
	log.Printf("UpdateTrayMenus")
	if err := SendHostCommand(HostCommand{Type: "menus", Menus: menus}); err != nil {
		log.Printf("Failed to update background tray menus: %v", err)
	}
}

func (a *App) UpdateTrayAndMenus(tray TrayContent, menus []MenuItem) {
	log.Printf("UpdateTrayAndMenus")
	if err := SendHostCommand(HostCommand{Type: "tray-update", Tray: tray, Menus: menus}); err != nil {
		log.Printf("Failed to update background tray and menus: %v", err)
	}
	if tray.Title != "" {
		runtime.WindowSetTitle(a.Ctx, tray.Title)
	}
}

func UpdateHostTray(
	icon []byte,
	tray TrayContent,
	menus []MenuItem,
	dispatch func(string, bool),
	show, restart, exit func(),
) error {
	systray.ResetMenu()
	for _, menu := range menus {
		createHostMenuItem(menu, nil, dispatch)
	}

	if tray.Icon != "" {
		iconPath, err := taskbarThemedTrayIconPath(tray.Icon, tray.UseSystemTheme)
		if err != nil {
			log.Printf("Failed to detect Windows taskbar theme: %v", err)
			iconPath = tray.Icon
		}
		data, err := os.ReadFile(resolvePath(iconPath))
		if err != nil {
			return fmt.Errorf("read tray icon %q: %w", iconPath, err)
		}
		systray.SetIcon(data)
	} else {
		systray.SetIcon(icon)
	}
	if tray.Title != "" {
		systray.SetTitle(tray.Title)
	}
	if tray.Tooltip != "" {
		systray.SetTooltip(tray.Tooltip)
	}
	return nil
}

func createHostMenuItem(menu MenuItem, parent *systray.MenuItem, dispatch func(string, bool)) {
	if menu.Hidden {
		return
	}
	if menu.Type == "separator" {
		systray.AddSeparator()
		return
	}

	checkable := Env.OS == "linux" && (menu.Checkable || menu.Checked)
	var item *systray.MenuItem
	if parent == nil {
		if checkable {
			item = systray.AddMenuItemCheckbox(menu.Text, menu.Tooltip, menu.Checked)
		} else {
			item = systray.AddMenuItem(menu.Text, menu.Tooltip)
		}
	} else if checkable {
		item = parent.AddSubMenuItemCheckbox(menu.Text, menu.Tooltip, menu.Checked)
	} else {
		item = parent.AddSubMenuItem(menu.Text, menu.Tooltip)
	}

	if menu.Event != "" {
		event := menu.Event
		showWindow := menu.ShowWindow
		item.Click(func() { dispatch(event, showWindow) })
	}
	if menu.Checked && !checkable {
		item.Check()
	}
	for _, child := range menu.Children {
		createHostMenuItem(child, item, dispatch)
	}
}

func createMenuItem(menu MenuItem, a *App, parent *systray.MenuItem) {
	if menu.Hidden {
		return
	}
	switch menu.Type {
	case "item":
		var m *systray.MenuItem
		checkable := Env.OS == "linux" && (menu.Checkable || menu.Checked)
		if parent == nil {
			if checkable {
				m = systray.AddMenuItemCheckbox(menu.Text, menu.Tooltip, menu.Checked)
			} else {
				m = systray.AddMenuItem(menu.Text, menu.Tooltip)
			}
		} else {
			if checkable {
				m = parent.AddSubMenuItemCheckbox(menu.Text, menu.Tooltip, menu.Checked)
			} else {
				m = parent.AddSubMenuItem(menu.Text, menu.Tooltip)
			}
		}

		m.Click(func() { go runtime.EventsEmit(a.Ctx, "onMenuItemClick", menu.Event) })

		if menu.Checked && !checkable {
			m.Check()
		}

		for _, child := range menu.Children {
			createMenuItem(child, a, m)
		}
	case "separator":
		systray.AddSeparator()
	}
}

func updateTray(a *App, tray TrayContent) {
	if tray.Icon != "" {
		iconPath, err := taskbarThemedTrayIconPath(tray.Icon, tray.UseSystemTheme)
		if err != nil {
			log.Printf("Failed to detect Windows taskbar theme: %v", err)
			iconPath = tray.Icon
		}
		ico, err := os.ReadFile(resolvePath(iconPath))
		if err != nil {
			log.Printf("Failed to read tray icon %q: %v", iconPath, err)
		} else {
			systray.SetIcon(ico)
		}
	}
	if tray.Title != "" {
		systray.SetTitle(tray.Title)
		runtime.WindowSetTitle(a.Ctx, tray.Title)
	}
	if tray.Tooltip != "" {
		systray.SetTooltip(tray.Tooltip)
	}
}

func updateTrayMenus(a *App, menus []MenuItem) {
	systray.ResetMenu()

	for _, menu := range menus {
		createMenuItem(menu, a, nil)
	}
}
