package main

import (
	"embed"
	"log"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/mac"
)

//go:embed all:frontend/dist
var assets embed.FS

func main() {
	app := NewApp()

	err := wails.Run(&options.App{
		Title:            "Webuddy Companion",
		Width:            1380,
		Height:           860,
		MinWidth:         960,
		MinHeight:        620,
		BackgroundColour: &options.RGBA{R: 0, G: 0, B: 0, A: 255},
		AssetServer: &assetserver.Options{
			Assets: assets,
		},
		OnStartup:  app.startup,
		OnShutdown: app.shutdown,
		Bind: []interface{}{
			app,
		},
		Mac: &mac.Options{
			TitleBar:                     mac.TitleBarHiddenInset(),
			Appearance:                   mac.NSAppearanceNameDarkAqua,
			DisableEscapeExitsFullscreen: true,
			About: &mac.AboutInfo{
				Title:   "Webuddy Companion",
				Message: "轻量级桌面 TUI 指挥台 · 零 MCP 知识嵌入 · 自我蒸馏图谱",
			},
			OnUrlOpen: func(rawURL string) {
				_ = app.HandleDeepLink(rawURL)
			},
		},
	})
	if err != nil {
		log.Fatal(err)
	}
}
