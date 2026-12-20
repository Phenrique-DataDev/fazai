// Package winhud is fazai's HUD on Windows: the dark capsule at the top of the focused monitor and
// the overlay that draws click pulses and annotations, as layered Win32 windows drawn in Go.
//
// It reuses the GTK HUD's platform-independent parts: hudmodel reduces core events into a View and
// copybook holds the words. compose (this file) turns a View into a scene, the list of things to
// draw, and is tested on every platform; the Win32 side only rasterizes scenes and routes clicks.
package winhud

import (
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
	"github.com/nathabonfim59/fazai/internal/ui/hudmodel"
)

// rgb is an opaque color.
type rgb struct{ R, G, B uint8 }

// Palette from docs/design.md (always dark).
var (
	colPlate    = rgb{0x16, 0x16, 0x16}
	colHairline = rgb{0x28, 0x28, 0x28}
	colButton   = rgb{0x24, 0x24, 0x24}
	colHover    = rgb{0x2e, 0x2e, 0x2e}
	colLabel    = rgb{235, 235, 240}
	colMuted    = rgb{0xae, 0xae, 0xae}

	colListening = rgb{255, 6, 9}
	colThinking  = rgb{0x3b, 0x6c, 0xff}
	colActing    = rgb{0x8b, 0x5c, 0xf6}
	colWaiting   = rgb{0xf5, 0xa5, 0x24}
	colDone      = rgb{48, 209, 88}
	colError     = rgb{255, 69, 58}
	colPaused    = colMuted
)

// Sizes in logical (96 DPI) pixels from the capsule grammar; the Win32 side multiplies by the
// monitor's scale.
const (
	edgeMargin   = 12
	islandH      = 40
	detailH      = 20
	padX         = 16
	dotSize      = 8
	gap          = 8
	buttonH      = 28
	buttonPadX   = 12
	capsuleR     = 14
	buttonR      = 6
	minW         = 200
	maxW         = 420
	titleSize    = 13
	detailSize   = 12
	maxDetailRun = 400
)

type fontKind int

const (
	fontTitle  fontKind = iota // strong, 13 / 530
	fontDetail                 // description, 12 / 400
)

type action int

const (
	actNone action = iota
	actAllow
	actDeny
	actStop
	actResume
	actClose
)

type rect struct{ X, Y, W, H int }

func (r rect) contains(x, y int) bool { return x >= r.X && y >= r.Y && x < r.X+r.W && y < r.Y+r.H }

type text struct {
	s     string
	font  fontKind
	color rgb
	x, y  int // top-left of the line box
	h     int
}

type button struct {
	label   string
	act     action
	r       rect
	primary bool
	accent  rgb
}

// scene is one frame of the capsule, in logical pixels.
type scene struct {
	visible bool
	w, h    int
	accent  rgb
	dot     rect
	texts   []text
	buttons []button
}

// measurer returns a string's width in logical pixels.
type measurer func(s string, f fontKind) int

func stateLook(s core.State) (copybook.Key, rgb) {
	switch s {
	case core.StateListening:
		return copybook.HUDListening, colListening
	case core.StateTranscribing:
		return copybook.HUDTranscribing, colThinking
	case core.StateThinking:
		return copybook.HUDThinking, colThinking
	case core.StateActing:
		return copybook.HUDActing, colActing
	case core.StateWaiting:
		return copybook.HUDWaiting, colWaiting
	case core.StatePaused:
		return copybook.HUDPaused, colPaused
	case core.StateDone:
		return copybook.HUDDone, colDone
	case core.StateError:
		return copybook.HUDError, colError
	}
	return "", colMuted
}

// detail is the second line: what the state is about.
func detail(v hudmodel.View) string {
	var s string
	switch v.State {
	case core.StateListening, core.StateTranscribing:
		s = strings.TrimSpace(strings.TrimSpace(v.Stable + " " + v.Tentative))
		if n := utf8.RuneCountInString(s); n > maxDetailRun {
			s = "…" + string([]rune(s)[n-maxDetailRun+1:]) // the newest words matter while speaking
		}
		return oneLine(s)
	case core.StateThinking:
		s = v.UserMessage
	case core.StateActing:
		if v.HasStep {
			s = v.Step.Title
			if v.StepCount > 1 {
				s = copybook.StepN(v.StepCount) + " · " + s
			}
		}
	case core.StateWaiting:
		if v.HasApproval {
			s = v.Approval.Title
			if v.Approval.Risk != "" {
				s += " · " + v.Approval.Risk
			}
		}
	case core.StatePaused:
		s = v.Reason
		if s == "" {
			s = copybook.Text(copybook.HUDPauseFallback)
		}
	case core.StateDone:
		s = v.AssistantMessage
	case core.StateError:
		s = v.Error
		if s == "" {
			s = v.Reason
		}
	default:
		s = v.Notice
	}
	if s == "" && v.Notice != "" {
		s = v.Notice
	}
	return oneLine(s)
}

// oneLine flattens text to its first paragraph on one line, cut to a sane length.
func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > maxDetailRun {
		s = string([]rune(s)[:maxDetailRun-1]) + "…"
	}
	return s
}

// fit cuts s with "…" until it measures at most w.
func fit(s string, f fontKind, w int, m measurer) string {
	if m(s, f) <= w {
		return s
	}
	rs := []rune(s)
	lo, hi := 0, len(rs)
	for lo < hi { // the longest prefix that fits with the ellipsis
		mid := (lo + hi + 1) / 2
		if m(string(rs[:mid])+"…", f) <= w {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	if lo == 0 {
		return "…"
	}
	return strings.TrimRightFunc(string(rs[:lo]), func(r rune) bool { return r == ' ' }) + "…"
}

func buttonsFor(v hudmodel.View, accent rgb) []button {
	var bs []button
	switch {
	case v.State == core.StateWaiting && v.HasApproval && !v.Approval.Answered && !v.Approval.Expired:
		bs = append(bs, button{label: copybook.Text(copybook.HUDDeny), act: actDeny},
			button{label: copybook.Text(copybook.HUDAllow), act: actAllow, primary: true, accent: accent})
	case v.State == core.StatePaused:
		bs = append(bs, button{label: copybook.Text(copybook.HUDStop), act: actStop},
			button{label: copybook.Text(copybook.HUDResume), act: actResume, primary: true, accent: accent})
	case v.State.Busy():
		bs = append(bs, button{label: copybook.Text(copybook.HUDStop), act: actStop})
	case v.State == core.StateDone || v.State == core.StateError || v.Notice != "":
		bs = append(bs, button{label: copybook.Text(copybook.HUDClose), act: actClose})
	}
	return bs
}

// compose lays the capsule out: dot and state word on the left, buttons on the right, the detail
// line underneath. The width follows the content between minW and maxW (and the monitor).
func compose(v hudmodel.View, m measurer, monitorW int) scene {
	key, accent := stateLook(v.State)
	title := copybook.Text(key)
	if title == "" && v.Notice == "" {
		return scene{}
	}
	if !v.Visible {
		return scene{}
	}
	limit := min(maxW, monitorW-2*edgeMargin)
	bs := buttonsFor(v, accent)
	buttonsW := 0
	for i := range bs {
		bs[i].r.W = m(bs[i].label, fontTitle) + 2*buttonPadX
		buttonsW += bs[i].r.W + gap
	}
	det := detail(v)
	titleW := m(title, fontTitle)
	want := padX + dotSize + gap + titleW + gap + buttonsW + padX - gap
	switch {
	case det != "" && title == "": // a lone notice shares the island row with its buttons
		want = padX + m(det, fontDetail) + gap + buttonsW + padX - gap
	case det != "":
		want = max(want, padX+m(det, fontDetail)+padX)
	}
	w := max(minW, min(want, limit))
	h := islandH
	if det != "" && title != "" {
		h += detailH
	}

	s := scene{visible: true, w: w, h: h, accent: accent}
	s.dot = rect{X: padX, Y: (islandH - dotSize) / 2, W: dotSize, H: dotSize}
	titleX := padX + dotSize + gap
	if title == "" { // a notice outside a turn: no state word, just the line
		s.dot = rect{}
		titleX = padX
	}
	x := w - padX
	for i := len(bs) - 1; i >= 0; i-- {
		x -= bs[i].r.W
		bs[i].r.X, bs[i].r.Y, bs[i].r.H = x, (islandH-buttonH)/2, buttonH
		x -= gap
	}
	if title != "" {
		s.texts = append(s.texts, text{s: fit(title, fontTitle, max(0, x-titleX), m), font: fontTitle, color: accent, x: titleX, y: 0, h: islandH})
	}
	if det != "" {
		y, lh, dw := islandH-6, detailH, w-2*padX
		if title == "" { // a lone notice is centered in the island, left of its buttons
			y, lh, dw = 0, islandH, max(0, x-padX)
		}
		s.texts = append(s.texts, text{s: fit(det, fontDetail, dw, m), font: fontDetail, color: colLabel, x: padX, y: y, h: lh})
	}
	s.buttons = bs
	return s
}

// hit returns the button under a point in logical capsule pixels.
func (s scene) hit(x, y int) (button, bool) {
	for _, b := range s.buttons {
		if b.r.contains(x, y) {
			return b, true
		}
	}
	return button{}, false
}

func (s scene) String() string { // for test failures
	var b strings.Builder
	b.WriteString(strconv.Itoa(s.w) + "x" + strconv.Itoa(s.h))
	for _, t := range s.texts {
		b.WriteString(" [" + t.s + "]")
	}
	for _, bt := range s.buttons {
		b.WriteString(" <" + bt.label + ">")
	}
	return b.String()
}
