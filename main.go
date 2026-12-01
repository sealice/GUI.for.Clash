package main

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"guiforcores/bridge"
	"log"
	"os"
	goruntime "runtime"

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
	isTrayHost := bridge.IsTrayHost(args)
	if isTrayHost {
		goruntime.LockOSThread()
		defer goruntime.UnlockOSThread()
	}
	app := bridge.CreateApp(assets)

	if isTrayHost {
		trayIcon := icon
		if bridge.Env.OS == "linux" {
			trayIcon = appIcon
		}
		if err := bridge.RunTrayHost(args, trayIcon); err != nil {
			log.Printf("Tray host stopped: %v", err)
			os.Exit(1)
		}
		return
	}

	if os.Getenv("devserver") != "" || os.Getenv("frontenddevserverurl") != "" {
		runGUI(app, true)
		return
	}

	if !bridge.IsTrayGUI(args) {
		if err := bridge.ShowOrStartTrayHost(args); err != nil {
			log.Printf("Failed to start GUI through tray host: %v", err)
			os.Exit(1)
		}
		return
	}

	bridge.SetTrayHostManaged(true)
	runGUI(app, false)
}

func runGUI(app *bridge.App, standaloneTray bool) {
	trayIcon := icon
	if bridge.Env.OS == "linux" {
		trayIcon = appIcon
	}
	var trayStart, trayEnd func()
	if standaloneTray {
		trayStart, trayEnd = bridge.CreateTray(app, trayIcon)
	}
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
				sum := sha256.Sum256([]byte(bridge.Env.DataDir + "\x00" + bridge.Env.TrayInstanceID))
				return bridge.Env.AppId + "-" + hex.EncodeToString(sum[:8])
			}(),
			OnSecondInstanceLaunch: func(data options.SecondInstanceData) {
				backgroundTrayAction := bridge.Env.TrayHostManaged && bridge.IsTrayBackgroundAction(data.Args)
				if !backgroundTrayAction {
					runtime.Show(app.Ctx)
				}
				if bridge.Env.TrayHostManaged && !backgroundTrayAction {
					go func() {
						if err := bridge.NotifyTrayGUIShown(); err != nil {
							log.Printf("Failed to notify tray host that GUI is visible: %v", err)
						}
					}()
				}
				runtime.EventsEmit(app.Ctx, "onLaunchApp", data.Args)
			},
		},
		OnStartup: func(ctx context.Context) {
			app.Ctx = ctx
			runtime.InitializeNotifications(ctx)
			if bridge.Env.TrayHostManaged {
				if err := bridge.RegisterTrayGUI(ctx); err != nil {
					log.Printf("Failed to register GUI with tray host: %v", err)
				}
			}
			if trayStart != nil {
				trayStart()
			}
		},
		OnDomReady: func(ctx context.Context) {
			if !bridge.Env.StartHidden {
				runtime.WindowShow(ctx)
			}
		},
		OnBeforeClose: func(ctx context.Context) (prevent bool) {
			if !bridge.Env.PreventExit {
				if trayEnd != nil {
					trayEnd()
				}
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
