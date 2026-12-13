// gam-workbench is GAM's independently built native GUI Workbench client.
package main

import (
	"context"
	"log"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"github.com/orz-i/Gaoge-Agent-Machine/workbench/internal/workbench"
)

func main() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mygo.App.WhenReady(func() {
		window := mygo.NewWindow(mygo.WindowOptions{
			Title: "GAM 工作台 · Beta 验证版", Width: 1180, Height: 780,
			MinWidth: 900, MinHeight: 640,
			Content: ui.View(workbench.View(ctx)),
		})
		window.OnClosed(cancel)
	})
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
