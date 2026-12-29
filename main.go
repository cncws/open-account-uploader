package main

import (
	_ "embed"
	"log"

	"github.com/cncws/open-account-uploader/internal/app"
)

//go:embed resources/tray.png
var trayIcon []byte

func main() {
	if err := app.Run(trayIcon); err != nil {
		log.Fatal(err)
	}
}
