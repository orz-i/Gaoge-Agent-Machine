module github.com/orz-i/Gaoge-Agent-Machine/workbench

go 1.27.3

toolchain go1.27.5

require (
	github.com/egoist/mygo v1.0.0-beta.9
	github.com/gorilla/websocket v1.5.4-0.20240701034025-d67f41855da4
	github.com/orz-i/Gaoge-Agent-Machine v0.0.0
	github.com/orz-i/Gaoge-Agent-Machine/api v0.0.0
	golang.org/x/sys v0.50.0
)

require (
	github.com/ebitengine/purego v0.11.3 // indirect
	github.com/go-text/typesetting v0.3.5 // indirect
	golang.org/x/image v0.46.0 // indirect
	golang.org/x/net v0.64.0 // indirect
	golang.org/x/text v0.44.0 // indirect
)

// Development checkout only: the workbench module consumes the existing client.
replace github.com/orz-i/Gaoge-Agent-Machine => ../

replace github.com/orz-i/Gaoge-Agent-Machine/api => ../api
