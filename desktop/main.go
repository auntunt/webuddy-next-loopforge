package main

import (
	"embed"
	"log"
	"os"
	"strings"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/mac"
	"github.com/wailsapp/wails/v2/pkg/options/windows"
)

//go:embed all:frontend/dist
var assets embed.FS

func main() {
	app := NewApp()
	for _, arg := range os.Args[1:] {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(arg)), "webuddy://") {
			app.SetPendingDeepLink(arg)
			break
		}
	}

	err := wails.Run(&options.App{
		Title:            "Webuddy Companion",
		Width:            1380,
		Height:           860,
		MinWidth:         960,
		MinHeight:        620,
		BackgroundColour: &options.RGBA{R: 246, G: 247, B: 249, A: 255},
		AssetServer: &assetserver.Options{
			Assets: assets,
		},
		OnStartup:  app.startup,
		OnShutdown: app.shutdown,
		SingleInstanceLock: &options.SingleInstanceLock{
			UniqueId: "ai.webuddy.companion.desktop",
			OnSecondInstanceLaunch: func(data options.SecondInstanceData) {
				for _, arg := range data.Args {
					if strings.HasPrefix(strings.ToLower(strings.TrimSpace(arg)), "webuddy://") {
						_ = app.HandleDeepLink(arg)
						break
					}
				}
			},
		},
		Bind: []interface{}{
			app,
		},
		Mac: &mac.Options{
			TitleBar:                     mac.TitleBarHiddenInset(),
			DisableEscapeExitsFullscreen: true,
			About: &mac.AboutInfo{
				Title:   "Webuddy Companion",
				Message: "团队协作、后台任务与本地开发工作区",
			},
			OnUrlOpen: func(rawURL string) {
				_ = app.HandleDeepLink(rawURL)
			},
		},
		Windows: &windows.Options{
			WebviewIsTransparent: false,
			WindowIsTranslucent:  false,
			DisableWindowIcon:    false,
		},
	})
	if err != nil {
		log.Fatal(err)
	}
}
