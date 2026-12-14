package machine

import (
	"context"

	"github.com/orz-i/Gaoge-Agent-Machine/machine/hostdesktop"
)

type (
	HostDesktop                = hostdesktop.HostDesktop
	HostDesktopOptions         = hostdesktop.HostDesktopOptions
	DesktopResolvedElement     = hostdesktop.DesktopResolvedElement
	DesktopAccessibilityResult = hostdesktop.DesktopAccessibilityResult
	DesktopElementQuery        = hostdesktop.DesktopElementQuery
	DesktopScreenshotOptions   = hostdesktop.DesktopScreenshotOptions
	DesktopScreenshotResult    = hostdesktop.DesktopScreenshotResult
	DesktopScreencastControl   = hostdesktop.DesktopScreencastControl
)

const (
	DesktopRoleWindow      = hostdesktop.DesktopRoleWindow
	DesktopRolePane        = hostdesktop.DesktopRolePane
	DesktopRoleGroup       = hostdesktop.DesktopRoleGroup
	DesktopRoleButton      = hostdesktop.DesktopRoleButton
	DesktopRoleCheckbox    = hostdesktop.DesktopRoleCheckbox
	DesktopRoleRadio       = hostdesktop.DesktopRoleRadio
	DesktopRoleLink        = hostdesktop.DesktopRoleLink
	DesktopRoleTextbox     = hostdesktop.DesktopRoleTextbox
	DesktopRoleCombobox    = hostdesktop.DesktopRoleCombobox
	DesktopRoleListbox     = hostdesktop.DesktopRoleListbox
	DesktopRoleListitem    = hostdesktop.DesktopRoleListitem
	DesktopRoleMenuitem    = hostdesktop.DesktopRoleMenuitem
	DesktopRoleMenubar     = hostdesktop.DesktopRoleMenubar
	DesktopRoleMenu        = hostdesktop.DesktopRoleMenu
	DesktopRoleTab         = hostdesktop.DesktopRoleTab
	DesktopRoleTablist     = hostdesktop.DesktopRoleTablist
	DesktopRoleTree        = hostdesktop.DesktopRoleTree
	DesktopRoleTreeitem    = hostdesktop.DesktopRoleTreeitem
	DesktopRoleTable       = hostdesktop.DesktopRoleTable
	DesktopRoleRow         = hostdesktop.DesktopRoleRow
	DesktopRoleCell        = hostdesktop.DesktopRoleCell
	DesktopRoleToolbar     = hostdesktop.DesktopRoleToolbar
	DesktopRoleSlider      = hostdesktop.DesktopRoleSlider
	DesktopRoleScrollbar   = hostdesktop.DesktopRoleScrollbar
	DesktopRoleProgressbar = hostdesktop.DesktopRoleProgressbar
	DesktopRoleImage       = hostdesktop.DesktopRoleImage
	DesktopRoleText        = hostdesktop.DesktopRoleText
	DesktopRoleDocument    = hostdesktop.DesktopRoleDocument
	DesktopRoleDialog      = hostdesktop.DesktopRoleDialog
	DesktopRoleSplitbutton = hostdesktop.DesktopRoleSplitbutton
	DesktopRoleCustom      = hostdesktop.DesktopRoleCustom
)

var (
	ErrDesktopLocked                    = hostdesktop.ErrDesktopLocked
	ErrDesktopInputBlocked              = hostdesktop.ErrDesktopInputBlocked
	ErrDesktopCapturePermissionRequired = hostdesktop.ErrDesktopCapturePermissionRequired
	ErrDesktopInputPermissionRequired   = hostdesktop.ErrDesktopInputPermissionRequired
	ErrDesktopHotkeyBlocked             = hostdesktop.ErrDesktopHotkeyBlocked
	ErrHostDesktopUnsupported           = hostdesktop.ErrHostDesktopUnsupported
	ErrDesktopElementNotFound           = hostdesktop.ErrDesktopElementNotFound
	ErrDesktopElementStale              = hostdesktop.ErrDesktopElementStale
	ErrDesktopActionUnsupported         = hostdesktop.ErrDesktopActionUnsupported
	ErrDesktopAccessibilityUnavailable  = hostdesktop.ErrDesktopAccessibilityUnavailable
	ErrDesktopManualControl             = hostdesktop.ErrDesktopManualControl
	ErrDesktopObservationRequired       = hostdesktop.ErrDesktopObservationRequired
)

func HostDesktopAvailable() bool { return hostdesktop.HostDesktopAvailable() }

func StartHostDesktop(ctx context.Context, opts HostDesktopOptions) (*HostDesktop, error) {
	return hostdesktop.StartHostDesktop(ctx, opts)
}
