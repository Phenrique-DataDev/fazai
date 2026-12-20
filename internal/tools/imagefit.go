package tools

import "math"

// maxImageTokens caps a screenshot's visual-token cost, ⌈w/28⌉×⌈h/28⌉. 1568 is the budget of the
// API's standard resolution tier: an image over it is downscaled again by the API, after the tools
// layer recorded its size, so every coordinate the model returns would land off target. The edge
// cap alone does not prevent that: 1280×960 (a 4:3 monitor) costs 46×35 = 1610 tokens.
const maxImageTokens = 1568

// imageTokens is the visual-token cost the API charges for a w×h image.
func imageTokens(w, h int) int { return ((w + 27) / 28) * ((h + 27) / 28) }

// fitImage returns the largest aspect-preserving size, no larger than w×h, whose long edge is at
// most maxEdge and whose token cost is at most maxTokens. Rounding follows the API's own resize
// (short edge rounded half to even), so an image fitImage accepts is one the API sends unchanged.
func fitImage(w, h, maxEdge, maxTokens int) (int, int) {
	fits := func(a, b int) bool { return max(a, b) <= maxEdge && imageTokens(a, b) <= maxTokens }
	if w < 1 || h < 1 || fits(w, h) {
		return w, h
	}
	if h > w {
		fh, fw := fitImage(h, w, maxEdge, maxTokens)
		return fw, fh
	}
	ar := float64(w) / float64(h)
	short := func(long int) int { return max(int(math.RoundToEven(float64(long)/ar)), 1) }
	lo, hi := 1, w // lo always fits, hi never does
	for lo+1 < hi {
		mid := (lo + hi) / 2
		if fits(mid, short(mid)) {
			lo = mid
		} else {
			hi = mid
		}
	}
	return lo, min(short(lo), h)
}
