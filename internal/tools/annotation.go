package tools

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/mcp"
)

const (
	maxAnnotationTTLSecs = 300
	maxAnnotationText    = 120
)

// annShapes lists, per annotation kind, the geometry arguments it requires. Any other geometry
// argument is rejected so a call can never mean two things.
var annShapes = map[core.AnnotationKind][]string{
	core.AnnCircle:    {"x", "y", "width", "height"},
	core.AnnRect:      {"x", "y", "width", "height"},
	core.AnnHighlight: {"x", "y", "width", "height"},
	core.AnnArrow:     {"x", "y", "x2", "y2"},
	core.AnnLabel:     {"x", "y", "text"},
}

var annCommon = map[string]bool{"kind": true, "output": true, "color": true, "ttl_seconds": true}

var annColors = map[string]bool{"accent": true, "warn": true, "ok": true}

func annotateDef() *toolDef {
	return &toolDef{
		name: "annotate",
		desc: "Draw on top of the user's screen to point something out, without clicking: " +
			"circle or rect (an outline around the box x,y,width,height), highlight (dim everything except that box), " +
			"arrow (from x,y to x2,y2) or label (text bubble at x,y). Coordinates are pixels in the output's last screenshot. " +
			"Annotations stay until ttl_seconds passes, clear_annotations is called or the turn ends. " +
			"Nothing is drawn if the user turned the overlay off.",
		args: []argSpec{
			{name: "kind", typ: "string", required: true, desc: "circle, rect, arrow, label or highlight"},
			{name: "x", typ: "number", required: true, desc: "Horizontal pixel in the output's last screenshot: box left edge, arrow start or label position"},
			{name: "y", typ: "number", required: true, desc: "Vertical pixel in the output's last screenshot: box top edge, arrow start or label position"},
			{name: "width", typ: "number", desc: "Box width in pixels (circle, rect, highlight)"},
			{name: "height", typ: "number", desc: "Box height in pixels (circle, rect, highlight)"},
			{name: "x2", typ: "number", desc: "Arrow end horizontal pixel (arrow)"},
			{name: "y2", typ: "number", desc: "Arrow end vertical pixel (arrow)"},
			{name: "text", typ: "string", desc: "Label text, at most 120 characters (label)"},
			{name: "color", typ: "string", desc: "accent (default), warn or ok"},
			{name: "ttl_seconds", typ: "integer", desc: "Remove the annotation after this many seconds (1 to 300); 0 or absent keeps it until cleared"},
			{name: "output", typ: "string", desc: "Output (monitor) name the screenshot was taken of; default: the last output captured"},
		},
		// Drawing does not change the user's apps, so it needs no approval-everything prompt, but
		// it must not run while takeover is unhealthy or race the takeover pause's clear.
		takeover: true,
		prepare: func(r *Registry, ctx context.Context, args map[string]any) (Prepared, error) {
			kind := core.AnnotationKind(argStr(args, "kind"))
			need, ok := annShapes[kind]
			if !ok {
				return Prepared{}, fmt.Errorf("tools: annotate: unknown kind %q; use circle, rect, arrow, label or highlight", kind)
			}
			if err := checkAnnArgs(kind, need, args); err != nil {
				return Prepared{}, err
			}
			color := argStr(args, "color")
			if color == "" {
				color = "accent"
			}
			if !annColors[color] {
				return Prepared{}, fmt.Errorf("tools: annotate: unknown color %q; use accent, warn or ok", color)
			}
			var ttl time.Duration
			if _, ok := args["ttl_seconds"]; ok {
				n := argInt(args, "ttl_seconds")
				if n < 0 || n > maxAnnotationTTLSecs {
					return Prepared{}, fmt.Errorf("tools: annotate: ttl_seconds must be 0 to %d, got %d", maxAnnotationTTLSecs, n)
				}
				ttl = time.Duration(n) * time.Second
			}

			out, err := r.shotOutput(args)
			if err != nil {
				return Prepared{}, err
			}
			s, gen, err := r.shotFor(out)
			if err != nil {
				return Prepared{}, err
			}
			g := ground{out: out, s: s, gen: gen}

			ann := core.Annotation{Kind: kind, Color: color, TTL: ttl}
			var target desktop.Point
			var actual, title string
			switch kind {
			case core.AnnCircle, core.AnnRect, core.AnnHighlight:
				rc, err := groundRect("annotate", s, out, argFloat(args, "x"), argFloat(args, "y"), argFloat(args, "width"), argFloat(args, "height"))
				if err != nil {
					return Prepared{}, err
				}
				ann.Rect = rc
				target = rc.Center()
				actual = fmt.Sprintf("%s around logical (%g, %g) %gx%g on %s", kind, rc.X, rc.Y, rc.W, rc.H, out)
				title = map[core.AnnotationKind]string{
					core.AnnCircle: "Circling an area", core.AnnRect: "Outlining an area", core.AnnHighlight: "Highlighting an area",
				}[kind]
			case core.AnnArrow:
				from, err := groundPixel(s, out, argFloat(args, "x"), argFloat(args, "y"))
				if err != nil {
					return Prepared{}, err
				}
				to, err := groundPixel(s, out, argFloat(args, "x2"), argFloat(args, "y2"))
				if err != nil {
					return Prepared{}, err
				}
				ann.From, ann.To = from, to
				target = to
				actual = fmt.Sprintf("arrow from logical (%g, %g) to (%g, %g) on %s", from.X, from.Y, to.X, to.Y, out)
				title = "Pointing at something"
			case core.AnnLabel:
				text, err := checkAnnText(argStr(args, "text"))
				if err != nil {
					return Prepared{}, err
				}
				p, err := groundPixel(s, out, argFloat(args, "x"), argFloat(args, "y"))
				if err != nil {
					return Prepared{}, err
				}
				ann.From, ann.Text = p, text
				target = p
				actual = fmt.Sprintf("label %q at logical (%g, %g) on %s", text, p.X, p.Y, out)
				title = "Adding a label"
			}
			actual += ", color " + color
			if ttl > 0 {
				actual += fmt.Sprintf(", for %s", ttl)
			} else {
				actual += ", until cleared"
			}
			if err := r.verifyTarget(ctx, g); err != nil {
				return Prepared{}, err
			}
			tp := target
			step := core.Step{Tool: "annotate", Title: title, Detail: actual, Target: &tp}
			return Prepared{Step: step, Run: func(ctx context.Context) (mcp.CallResult, error) {
				if err := ctx.Err(); err != nil {
					return mcp.CallResult{}, err
				}
				if !r.showOverlay() {
					return textResult("The overlay is turned off in settings, so nothing was drawn. Describe the spot in words instead."), nil
				}
				if err := r.verifyTarget(ctx, g); err != nil {
					return mcp.CallResult{}, err
				}
				if err := ctx.Err(); err != nil {
					return mcp.CallResult{}, err
				}
				id := r.deps.Overlay.Annotate(ann)
				if id == "" {
					// A blank id means no surface took it (no overlay is attached): not a success.
					res := textResult("The overlay is unavailable, so nothing was drawn. Describe the spot in words instead.")
					res.IsError = true
					return res, nil
				}
				msg := fmt.Sprintf("Drew a %s on %s (id %s)", kind, out, id)
				if ttl > 0 {
					msg += fmt.Sprintf("; it disappears after %s.", ttl)
				} else {
					msg += "; it stays until you call clear_annotations or the turn ends."
				}
				return textResult(msg), nil
			}}, nil
		},
	}
}

// checkAnnArgs requires every geometry argument of kind and rejects the ones that belong to
// other kinds.
func checkAnnArgs(kind core.AnnotationKind, need []string, args map[string]any) error {
	allowed := map[string]bool{}
	for _, k := range need {
		allowed[k] = true
		if _, ok := args[k]; !ok {
			return fmt.Errorf("tools: annotate: a %s needs %q", kind, k)
		}
	}
	for k := range args {
		if !allowed[k] && !annCommon[k] {
			return fmt.Errorf("tools: annotate: argument %q does not apply to a %s", k, kind)
		}
	}
	return nil
}

// checkAnnText validates label text: non-empty, bounded, a single line.
func checkAnnText(s string) (string, error) {
	t := strings.TrimSpace(s)
	switch {
	case t == "":
		return "", fmt.Errorf("tools: annotate: label text must not be empty")
	case utf8.RuneCountInString(t) > maxAnnotationText:
		return "", fmt.Errorf("tools: annotate: label text is longer than %d characters", maxAnnotationText)
	}
	for _, c := range t {
		if unicode.IsControl(c) {
			return "", fmt.Errorf("tools: annotate: label text must be a single line without control characters")
		}
	}
	return t, nil
}

// groundRect maps the image-pixel box (x, y, w, h) of a stored screenshot to a logical rectangle.
// The box must be non-empty and lie entirely inside the image; it is never clamped.
func groundRect(tool string, s shot, name string, x, y, w, h float64) (desktop.Rect, error) {
	tl, err := groundPixel(s, name, x, y)
	if err != nil {
		return desktop.Rect{}, err
	}
	if math.IsInf(w, 0) || math.IsInf(h, 0) || w <= 0 || h <= 0 {
		return desktop.Rect{}, fmt.Errorf("tools: %s: width and height must be positive and finite, got %gx%g", tool, w, h)
	}
	if x+w > float64(s.w) || y+h > float64(s.h) {
		return desktop.Rect{}, fmt.Errorf("tools: %s: box (%g, %g) %gx%g reaches outside the %s screenshot (%dx%d)", tool, x, y, w, h, name, s.w, s.h)
	}
	br := s.toLogical(x+w, y+h)
	if !br.Finite() {
		return desktop.Rect{}, fmt.Errorf("tools: %s: box overflows output %q", tool, name)
	}
	rc := desktop.Rect{X: tl.X, Y: tl.Y, W: br.X - tl.X, H: br.Y - tl.Y}
	if !(rc.W > 0) || !(rc.H > 0) || math.IsInf(rc.W, 0) || math.IsInf(rc.H, 0) {
		return desktop.Rect{}, fmt.Errorf("tools: %s: box %gx%g is too small on %s", tool, w, h, name)
	}
	return rc, nil
}

func clearAnnotationsDef() *toolDef {
	return &toolDef{
		name: "clear_annotations",
		desc: "Remove annotations drawn with annotate: the one with the given id, or all of them.",
		args: []argSpec{
			{name: "id", typ: "string", desc: "Annotation id returned by annotate; omit to clear all"},
		},
		takeover: true,
		prepare: func(r *Registry, _ context.Context, args map[string]any) (Prepared, error) {
			id := argStr(args, "id")
			title, detail := "Clearing annotations", "clear all annotations"
			if id != "" {
				title, detail = "Clearing an annotation", "clear annotation "+id
			}
			gen := r.generation()
			step := core.Step{Tool: "clear_annotations", Title: title, Detail: detail}
			return Prepared{Step: step, Run: func(ctx context.Context) (mcp.CallResult, error) {
				if err := ctx.Err(); err != nil {
					return mcp.CallResult{}, err
				}
				if err := r.verifyTarget(ctx, ground{gen: gen}); err != nil {
					return mcp.CallResult{}, err
				}
				r.deps.Overlay.ClearAnnotations(id)
				if id == "" {
					return textResult("Cleared all annotations."), nil
				}
				return textResult(fmt.Sprintf("Cleared annotation %s.", id)), nil
			}}, nil
		},
	}
}
