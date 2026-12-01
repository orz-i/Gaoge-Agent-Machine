package integration

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

func TestZZProbe(t *testing.T) {
	host, _ := machine.OpenLocal(t.TempDir())
	defer host.Close()
	script := `while ($true) { $l = [Console]::ReadLine(); if ($l -eq 'q') { exit 5 }; 'line:{0}' -f $l }`
	args := []string{"powershell.exe", "-NoLogo", "-NoProfile", "-Command", script}
	if os.Getenv("VIA_GAM") != "" {
		args = append([]string{os.Getenv("GAM_SERVER_BINARY"), "tty", "--workspace", t.TempDir(), "--"}, args...)
	}
	term, err := host.StartTerminal(context.Background(), machine.Command{Args: args}, machine.TerminalSize{Rows: 24, Cols: 80})
	if err != nil { t.Fatal(err) }
	defer term.Close()
	var out strings.Builder
	go func() { b := make([]byte, 4096); for { n, err := term.Read(b); out.Write(b[:n]); if err != nil { return } } }()
	time.Sleep(3 * time.Second)
	term.Write([]byte("ac\x1b[Db\r"))
	time.Sleep(1 * time.Second)
	term.Write([]byte("ac\x1b[D"))
	term.Write([]byte("b\r"))
	time.Sleep(1 * time.Second)
	term.Write([]byte("q\r"))
	time.Sleep(1 * time.Second)
	t.Logf("%q", terminalText("windows", out.String()))
}
