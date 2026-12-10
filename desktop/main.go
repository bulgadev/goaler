// Command desktop runs Goaler as a native Wails window connected to a Goaler
// server (hosted or self-hosted). The login session is stored locally on disk,
// while any 4-digit passcode unlock stays in memory until the window closes.
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	wailsrt "github.com/wailsapp/wails/v2/pkg/runtime"
)

func configPath() string {
	if p := os.Getenv("GOALER_CLIENT_CONFIG"); p != "" {
		return p
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		dir = "."
	}
	return filepath.Join(dir, "goaler", "client.json")
}

func main() {
	var appCtx context.Context
	saveMD := func(filename string, data []byte) (bool, error) {
		path, err := wailsrt.SaveFileDialog(appCtx, wailsrt.SaveDialogOptions{
			DefaultFilename: filename,
			Title:           "Export Markdown",
			Filters: []wailsrt.FileFilter{
				{DisplayName: "Markdown (*.md)", Pattern: "*.md"},
			},
		})
		if err != nil || path == "" {
			return false, err
		}
		if !strings.HasSuffix(strings.ToLower(path), ".md") {
			path += ".md"
			// The OS dialog only confirmed overwriting the name without ".md";
			// ask again before clobbering an existing file under the new name.
			if _, statErr := os.Stat(path); statErr == nil {
				choice, err := wailsrt.MessageDialog(appCtx, wailsrt.MessageDialogOptions{
					Type:          wailsrt.QuestionDialog,
					Title:         "Replace file?",
					Message:       fmt.Sprintf("%q already exists. Do you want to replace it?", filepath.Base(path)),
					Buttons:       []string{"Replace", "Cancel"},
					DefaultButton: "Cancel",
					CancelButton:  "Cancel",
				})
				if err != nil {
					return false, err
				}
				// Linux and Windows ignore custom buttons and answer "Yes"/"No".
				if !strings.EqualFold(choice, "Replace") && !strings.EqualFold(choice, "Yes") {
					return false, nil
				}
			}
		}
		return true, os.WriteFile(path, data, 0o644)
	}

	proxy, err := newDesktopProxy(configPath(), os.Getenv("GOALER_SERVER"), saveMD)
	if err != nil {
		log.Fatal(err)
	}

	err = wails.Run(&options.App{
		Title:            "Goaler",
		Width:            1000,
		Height:           760,
		MinWidth:         380,
		MinHeight:        400,
		BackgroundColour: &options.RGBA{R: 255, G: 255, B: 255, A: 255},
		OnStartup:        func(ctx context.Context) { appCtx = ctx },
		AssetServer: &assetserver.Options{
			Handler: proxy,
		},
	})
	if err != nil {
		log.Fatal(err)
	}
}
