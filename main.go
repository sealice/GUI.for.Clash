package main

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"guiforcores/bridge"
	"os"
	"slices"
	"strings"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/logger"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/linux"
	"github.com/wailsapp/wails/v2/pkg/options/mac"
	"github.com/wailsapp/wails/v2/pkg/options/windows"
	"github.com/wailsapp/wails/v2/pkg/runtime"
)

//go:embed all:frontend/dist
var assets embed.FS

//go:embed frontend/dist/favicon.ico
var icon []byte

//go:embed build/appicon.png
var appIcon []byte

func main() {
	args := os.Args[1:]
	if slices.Contains(args, "--host") {
		bridge.Initialize(assets, args)
		if err := bridge.RunBackgroundHost(trayIcon(), args); err != nil {
			println("Error:", err.Error())
		}
		return
	}
	if slices.Contains(args, "--ui") {
		runUI()
		return
	}
	if err := bridge.RunLauncher(assets, args); err != nil {
		println("Error:", err.Error())
	}
}

func trayIcon() []byte {
	trayIcon := icon
	if bridge.Env.OS == "linux" {
		trayIcon = appIcon
	}
	return trayIcon
}

func runUI() {
	app := bridge.CreateApp(assets)

	// Create application with options
	err := wails.Run(&options.App{
		MinWidth:         600,
		MinHeight:        400,
		DisableResize:    false,
		Menu:             app.AppMenu,
		Title:            bridge.Env.AppName,
		Frameless:        bridge.Env.OS != "darwin" && !bridge.Config.SystemTitleBar,
		Width:            bridge.Config.Width,
		Height:           bridge.Config.Height,
		StartHidden:      bridge.Env.StartHidden,
		WindowStartState: bridge.Env.WindowStartState,
		BackgroundColour: &options.RGBA{R: 255, G: 255, B: 255, A: 1},
		Windows: &windows.Options{
			WebviewIsTransparent: true,
			WindowIsTranslucent:  true,
			ContentProtection:    bridge.Config.ContentProtection,
			BackdropType:         windows.Acrylic,
			WebviewBrowserPath:   bridge.Env.WebviewPath,
		},
		Mac: &mac.Options{
			TitleBar:             mac.TitleBarHiddenInset(),
			Appearance:           mac.DefaultAppearance,
			ContentProtection:    bridge.Config.ContentProtection,
			WebviewIsTransparent: true,
			WindowIsTranslucent:  true,
			About: &mac.AboutInfo{
				Title:   bridge.Env.AppName,
				Message: "© 2026 GUI.for.Cores",
				Icon:    icon,
			},
		},
		Linux: &linux.Options{
			Icon:                appIcon,
			WindowIsTranslucent: false,
			ProgramName:         bridge.Env.AppName,
			WebviewGpuPolicy:    linux.WebviewGpuPolicy(bridge.Config.WebviewGpuPolicy),
		},
		AssetServer: &assetserver.Options{
			Assets:     assets,
			Middleware: bridge.RollingRelease,
		},
		SingleInstanceLock: &options.SingleInstanceLock{
			UniqueId: func() string {
				sum := sha256.Sum256([]byte(bridge.Env.DataDir))
				return bridge.Env.AppId + "-" + hex.EncodeToString(sum[:8]) + "-" + bridge.HostInstanceID
			}(),
			OnSecondInstanceLaunch: func(data options.SecondInstanceData) {
				if slices.Contains(data.Args, "--ui-close") {
					bridge.CloseUI(app)
					return
				}
				if !slices.Contains(data.Args, "--hide-ui") {
					runtime.Show(app.Ctx)
				}
				if event := trayEvent(data.Args); event != "" {
					bridge.EmitTrayMenuClick(app, event)
				}
				if hasPublicLaunchArgs(data.Args) {
					runtime.EventsEmit(app.Ctx, "onLaunchApp", publicLaunchArgs(data.Args))
				}
			},
		},
		OnStartup: func(ctx context.Context) {
			app.Ctx = ctx
			args := os.Args[1:]
			if slices.Contains(args, "--ui-close") {
				bridge.CloseUI(app)
				return
			}

			runtime.InitializeNotifications(ctx)
			if event := trayEvent(args); event != "" {
				bridge.EmitTrayMenuClick(app, event)
			}

			if slices.Contains(args, "--hide-ui") {
				app.CloseMainWindow(bridge.Config.GUIExitDelay)
			}

			if slices.Contains(args, "--show-ui") {
				app.ShowMainWindow()
			}
		},
		OnBeforeClose: func(ctx context.Context) (prevent bool) {
			if !bridge.Env.PreventExit {
				runtime.CleanupNotifications(ctx)
				return false
			}
			runtime.EventsEmit(ctx, "onBeforeExitApp")
			return true
		},
		Bind: []any{
			app,
		},
		LogLevel: logger.INFO,
		Debug: options.Debug{
			OpenInspectorOnStartup: true,
		},
	})

	if err != nil {
		println("Error:", err.Error())
	}
}

func trayEvent(args []string) string {
	for _, arg := range args {
		if event, ok := strings.CutPrefix(arg, "--tray-event="); ok {
			return event
		}
	}
	return ""
}

func publicLaunchArgs(args []string) []string {
	return slices.DeleteFunc(slices.Clone(args), func(arg string) bool {
		return arg == "--ui" || arg == "--show-ui" || arg == "--hide-ui" || arg == "--ui-close" ||
			strings.HasPrefix(arg, "--host-instance=") || strings.HasPrefix(arg, "--tray-event=")
	})
}

func hasPublicLaunchArgs(args []string) bool {
	return len(publicLaunchArgs(args)) > 0
}
