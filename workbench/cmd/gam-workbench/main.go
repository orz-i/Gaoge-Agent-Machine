// gam-workbench is GAM's independently built native GUI Workbench client.
package main

import (
	"context"
	"log"
	"sync"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"github.com/orz-i/Gaoge-Agent-Machine/workbench/internal/workbench"
)

func main() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var cleanup sync.WaitGroup
	mygo.App.WhenReady(func() {
		window := mygo.NewWindow(mygo.WindowOptions{
			Title: "GAM 工作台 · Beta 验证版", Width: 1180, Height: 780,
			MinWidth: 900, MinHeight: 640,
			Content: ui.View(workbench.View(ctx, &cleanup)),
		})
		window.OnClosed(cancel)
	})
	err := mygo.App.Run()
	cleanup.Wait()
	if err != nil {
		log.Fatal(err)
	}
}
