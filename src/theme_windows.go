package main

import (
	"math"
	"os"
	"syscall"
	"time"
	"unsafe"
)

type rect struct{ Left, Top, Right, Bottom int32 }
type paintStruct struct {
	DC                 uintptr
	Erase              int32
	Rect               rect
	Restore, IncUpdate int32
	Reserved           [32]byte
}
type drawItem struct {
	Type, ID, Item, Action, State uint32
	Window, DC                    uintptr
	Rect                          rect
	Data                          uintptr
}

var gdi = syscall.NewLazyDLL("gdi32.dll")
var paperBrush, whiteBrush uintptr
var panelPaper uint32 = 0xF1F8F4
var themeUpdate bool
var switchPosition float64
var switchFrom float64
var switchTarget float64
var switchStarted time.Time
var reducedMotion bool
var hovered uintptr

func colorRef(v uint32) uintptr { return uintptr((v&255)<<16 | (v & 0xff00) | (v>>16)&255) }
func brush(color uint32) uintptr {
	b, _, _ := gdi.NewProc("CreateSolidBrush").Call(colorRef(color))
	return b
}
func foregroundColor() uint32 {
	if themeUpdate {
		return 0x542121
	}
	return 0x17372C
}
func accentColor() uint32 {
	if themeUpdate {
		return 0xB33232
	}
	return 0x226F4D
}
func trackColor() uint32 {
	if themeUpdate {
		return 0xFBE0E0
	}
	return 0xDDEFE4
}
func initializeTheme() {
	paperBrush = brush(panelPaper)
	whiteBrush = brush(0xffffff)
	var enabled int32
	ok, _, _ := user.NewProc("SystemParametersInfoW").Call(0x1042, 0, uintptr(unsafe.Pointer(&enabled)), 0)
	reducedMotion = ok != 0 && enabled == 0
}
func repaint(hwnd uintptr) {
	if hwnd != 0 {
		user.NewProc("InvalidateRect").Call(hwnd, 0, 1)
	}
}
func setModeTheme(update bool) {
	target := 0.0
	if update {
		target = 1
	}
	if themeUpdate == update && switchTarget == target {
		return
	}
	themeUpdate = update
	switchFrom = switchPosition
	switchTarget = target
	switchStarted = time.Now()
	if reducedMotion {
		switchPosition = target
	}
	panelPaper = 0xF1F8F4
	if update {
		panelPaper = 0xFFF2F2
	}
	if paperBrush != 0 {
		gdi.NewProc("DeleteObject").Call(paperBrush)
	}
	paperBrush = brush(panelPaper)
	if ui != nil {
		repaint(ui.window)
		for _, h := range []uintptr{ui.path, ui.status, ui.modeBadge, ui.title, ui.subtitle, ui.update, ui.share, ui.browse} {
			repaint(h)
		}
	}
}
func rounded(dc uintptr, r rect, color, border uint32, radius int32) {
	b := brush(color)
	pen, _, _ := gdi.NewProc("CreatePen").Call(0, 1, colorRef(border))
	oldB, _, _ := gdi.NewProc("SelectObject").Call(dc, b)
	oldP, _, _ := gdi.NewProc("SelectObject").Call(dc, pen)
	gdi.NewProc("RoundRect").Call(dc, uintptr(r.Left), uintptr(r.Top), uintptr(r.Right), uintptr(r.Bottom), uintptr(radius), uintptr(radius))
	gdi.NewProc("SelectObject").Call(dc, oldB)
	gdi.NewProc("SelectObject").Call(dc, oldP)
	gdi.NewProc("DeleteObject").Call(b)
	gdi.NewProc("DeleteObject").Call(pen)
}
func drawString(dc uintptr, s string, r rect, color uint32, font uintptr, format uintptr) {
	old, _, _ := gdi.NewProc("SelectObject").Call(dc, font)
	gdi.NewProc("SetBkMode").Call(dc, 1)
	gdi.NewProc("SetTextColor").Call(dc, colorRef(color))
	user.NewProc("DrawTextW").Call(dc, uintptr(unsafe.Pointer(wide(s))), ^uintptr(0), uintptr(unsafe.Pointer(&r)), format)
	gdi.NewProc("SelectObject").Call(dc, old)
}
func paintPanel(hwnd uintptr) {
	var ps paintStruct
	dc, _, _ := user.NewProc("BeginPaint").Call(hwnd, uintptr(unsafe.Pointer(&ps)))
	defer user.NewProc("EndPaint").Call(hwnd, uintptr(unsafe.Pointer(&ps)))
	var area rect
	user.NewProc("GetClientRect").Call(hwnd, uintptr(unsafe.Pointer(&area)))
	user.NewProc("FillRect").Call(dc, uintptr(unsafe.Pointer(&area)), paperBrush)
	border := uint32(0xC8DDD0)
	if themeUpdate {
		border = 0xEBC6C6
	}
	rounded(dc, rect{20, 74, 380, 110}, 0xffffff, border, 12)
}

func controlColors(dc, hwnd uintptr) uintptr {
	gdi.NewProc("SetBkMode").Call(dc, 1)
	color := foregroundColor()
	background := paperBrush
	if ui != nil {
		switch hwnd {
		case ui.path:
			background = whiteBrush
		case ui.subtitle, ui.status:
			color = 0x59695F
			if themeUpdate {
				color = 0x785252
			}
		case ui.modeBadge:
			color = accentColor()
		}
	}
	gdi.NewProc("SetTextColor").Call(dc, colorRef(color))
	return background
}
func toggleRects(r rect, position float64) (rect, rect) {
	if position < 0 {
		position = 0
	}
	if position > 1 {
		position = 1
	}
	track := rect{r.Right - 94, r.Top + 9, r.Right - 14, r.Bottom - 9}
	diameter := track.Bottom - track.Top - 6
	left := track.Left + 3 + int32(float64(track.Right-track.Left-6-diameter)*position)
	return track, rect{left, track.Top + 3, left + diameter, track.Bottom - 3}
}
func drawButton(item *drawItem) {
	r := item.Rect
	dc := item.DC
	disabled := item.State&4 != 0
	focused := item.State&0x10 != 0
	pressed := item.State&1 != 0
	if int(item.ID) == idUpdate {
		fill := trackColor()
		rounded(dc, r, fill, fill, 14)
		label := "Orijinal mod"
		hint := "Güncellemek için anahtarı aç"
		if themeUpdate {
			label = "Güncelleme modu"
			hint = "İşin bitince anahtarı kapat"
		}
		if disabled {
			hint = "Geçiş sürüyor, lütfen bekle…"
		}
		drawString(dc, label, rect{r.Left + 12, r.Top + 4, r.Right - 106, r.Top + 26}, foregroundColor(), ui.font, 0x24)
		drawString(dc, hint, rect{r.Left + 12, r.Top + 26, r.Right - 106, r.Bottom - 4}, foregroundColor(), ui.smallFont, 0x24)
		track, thumb := toggleRects(r, switchPosition)
		rounded(dc, track, accentColor(), accentColor(), track.Bottom-track.Top)
		rounded(dc, thumb, 0xffffff, 0xffffff, thumb.Bottom-thumb.Top)
	} else if int(item.ID) == idShare {
		border := uint32(0xB8D8CA)
		if themeUpdate {
			border = 0xE9BABA
		}
		fill := uint32(0xffffff)
		if hovered == item.Window {
			fill = 0xF5FAFF
		}
		if pressed {
			fill = 0xE9F3F8
		}
		if disabled {
			fill = 0xEEF0EF
		}
		rounded(dc, r, fill, border, 14)
		if !disabled {
			drawSharingLine(dc, r)
		}
		color := foregroundColor()
		if disabled {
			color = 0x6A756F
		}
		drawString(dc, shareButtonLabel, r, color, ui.font, 0x25)
	} else if int(item.ID) == idClean {
		fill := uint32(0xffffff)
		if hovered == item.Window || pressed {
			fill = trackColor()
		}
		rounded(dc, r, fill, fill, 8)
		color := accentColor()
		if disabled {
			color = 0x6A756F
		}
		drawBroom(dc, r, color)
	} else {
		fill := uint32(0xffffff)
		if hovered == item.Window {
			fill = trackColor()
		}
		rounded(dc, r, fill, fill, 8)
		color := accentColor()
		if disabled {
			color = 0x6A756F
		}
		drawString(dc, "Gözat", r, color, ui.smallFont, 0x25)
	}
	if focused {
		inset := r
		inset.Left += 3
		inset.Right -= 3
		inset.Top += 3
		inset.Bottom -= 3
		user.NewProc("DrawFocusRect").Call(dc, uintptr(unsafe.Pointer(&inset)))
	}
}
func perimeterPoint(r rect, d float64) (int32, int32) {
	radius := 6.0
	x, y := float64(r.Left+2), float64(r.Top+2)
	w, h := float64(r.Right-r.Left-4), float64(r.Bottom-r.Top-4)
	straightX, straightY := w-2*radius, h-2*radius
	arc := math.Pi * radius / 2
	length := 2*(straightX+straightY) + 4*arc
	d = math.Mod(d+length, length)
	for side := 0; side < 4; side++ {
		span := straightX
		if side%2 == 1 {
			span = straightY
		}
		if d < span {
			switch side {
			case 0:
				return int32(x + radius + d), int32(y)
			case 1:
				return int32(x + w), int32(y + radius + d)
			case 2:
				return int32(x + w - radius - d), int32(y + h)
			default:
				return int32(x), int32(y + h - radius - d)
			}
		}
		d -= span
		if d < arc {
			angle := -math.Pi/2 + float64(side)*math.Pi/2 + d/radius
			cx, cy := x+w-radius, y+radius
			switch side {
			case 1:
				cy = y + h - radius
			case 2:
				cx = x + radius
				cy = y + h - radius
			case 3:
				cx = x + radius
			}
			return int32(cx + radius*math.Cos(angle)), int32(cy + radius*math.Sin(angle))
		}
		d -= arc
	}
	return int32(x + radius), int32(y)
}
func drawSharingLine(dc uintptr, r rect) {
	phase := 0.0
	if !reducedMotion {
		phase = float64(time.Now().UnixMilli()%7000) / 7000
	}
	length := 2*float64((r.Right-r.Left-4)+(r.Bottom-r.Top-4)) - 48 + 12*math.Pi
	for i := 0; i < 48; i++ {
		color := uint32(0x269FC0)
		if i < 24 {
			color = 0x4775C8
		}
		pen, _, _ := gdi.NewProc("CreatePen").Call(0, 2, colorRef(color))
		old, _, _ := gdi.NewProc("SelectObject").Call(dc, pen)
		x1, y1 := perimeterPoint(r, phase*length+float64(i*2))
		x2, y2 := perimeterPoint(r, phase*length+float64(i*2+2))
		gdi.NewProc("MoveToEx").Call(dc, uintptr(x1), uintptr(y1), 0)
		gdi.NewProc("LineTo").Call(dc, uintptr(x2), uintptr(y2))
		gdi.NewProc("SelectObject").Call(dc, old)
		gdi.NewProc("DeleteObject").Call(pen)
	}
}
func themeTick() {
	if ui == nil {
		return
	}
	foreground, _, _ := user.NewProc("GetForegroundWindow").Call()
	if foreground != ui.window {
		return
	}
	if switchPosition != switchTarget {
		progress := time.Since(switchStarted).Seconds() / 0.18
		if progress >= 1 || reducedMotion {
			switchPosition = switchTarget
		} else {
			ease := 1 - math.Pow(1-progress, 3)
			switchPosition = switchFrom + (switchTarget-switchFrom)*ease
		}
		repaint(ui.update)
	}
	if !reducedMotion && !ui.busy.Load() {
		repaint(ui.share)
	}
	var mouse point
	user.NewProc("GetCursorPos").Call(uintptr(unsafe.Pointer(&mouse)))
	next := uintptr(0)
	for _, h := range []uintptr{ui.update, ui.share, ui.browse} {
		var area rect
		user.NewProc("GetWindowRect").Call(h, uintptr(unsafe.Pointer(&area)))
		if mouse.X >= area.Left && mouse.X < area.Right && mouse.Y >= area.Top && mouse.Y < area.Bottom {
			next = h
			break
		}
	}
	if hovered != next {
		old := hovered
		hovered = next
		repaint(old)
		repaint(next)
	}
}
func loadAppIcons() (uintptr, uintptr) {
	exe, _ := os.Executable()
	var large, small uintptr
	shell.NewProc("ExtractIconExW").Call(uintptr(unsafe.Pointer(wide(exe))), 0, uintptr(unsafe.Pointer(&large)), uintptr(unsafe.Pointer(&small)), 1)
	return large, small
}

// drawBroom draws a small broom: a diagonal handle and a filled bristle head.
func drawBroom(dc uintptr, r rect, color uint32) {
	cx, cy := (r.Left+r.Right)/2, (r.Top+r.Bottom)/2
	pen, _, _ := gdi.NewProc("CreatePen").Call(0, 2, colorRef(color))
	brush, _, _ := gdi.NewProc("CreateSolidBrush").Call(colorRef(color))
	oldPen, _, _ := gdi.NewProc("SelectObject").Call(dc, pen)
	oldBrush, _, _ := gdi.NewProc("SelectObject").Call(dc, brush)
	gdi.NewProc("MoveToEx").Call(dc, uintptr(cx+7), uintptr(cy-9), 0)
	gdi.NewProc("LineTo").Call(dc, uintptr(cx-1), uintptr(cy+1))
	head := [4]point{{cx - 2, cy - 1}, {cx + 2, cy + 3}, {cx - 4, cy + 10}, {cx - 10, cy + 4}}
	gdi.NewProc("Polygon").Call(dc, uintptr(unsafe.Pointer(&head[0])), 4)
	gdi.NewProc("SelectObject").Call(dc, oldPen)
	gdi.NewProc("SelectObject").Call(dc, oldBrush)
	gdi.NewProc("DeleteObject").Call(pen)
	gdi.NewProc("DeleteObject").Call(brush)
}
