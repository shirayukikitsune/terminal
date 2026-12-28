package main

import (
	"embed"
	"log"

	"github.com/wailsapp/wails/v3/pkg/application"

	"kitsune.com.br/terminal/internal/session"
	"kitsune.com.br/terminal/services"
)

//go:embed all:frontend/dist
var assets embed.FS

//go:embed build/appicon.png
var appIcon []byte

func init() {
	application.RegisterEvent[session.PtyOutputEvent](session.EventPtyOutput)
	application.RegisterEvent[session.BlockCreatedEvent](session.EventBlockCreated)
	application.RegisterEvent[session.BlockUpdatedEvent](session.EventBlockUpdated)
	application.RegisterEvent[session.TabUpdatedEvent](session.EventTabUpdated)
	application.RegisterEvent[session.TabIndicatorEvent](session.EventTabIndicator)
}

func main() {
	terminalService := services.NewTerminalService()

	app := application.New(application.Options{
		Name:        "Kitsune Terminal",
		Description: "Block-based terminal emulator with vertical tabs",
		Icon:        appIcon,
		Services: []application.Service{
			application.NewService(terminalService),
		},
		Assets: application.AssetOptions{
			Handler: application.AssetFileServerFS(assets),
		},
		Mac: application.MacOptions{
			ApplicationShouldTerminateAfterLastWindowClosed: true,
		},
	})

	app.Window.NewWithOptions(application.WebviewWindowOptions{
		Title:     "Kitsune Terminal",
		Width:     1280,
		Height:    800,
		MinWidth:  720,
		MinHeight: 480,
		Mac: application.MacWindow{
			TitleBar:   application.MacTitleBarDefault,
			Appearance: application.NSAppearanceNameDarkAqua,
		},
		BackgroundColour: application.NewRGB(13, 17, 23),
		URL:              "/",
	})

	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
}
