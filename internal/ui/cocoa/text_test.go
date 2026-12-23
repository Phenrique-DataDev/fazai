//go:build darwin

package cocoa

import (
	"math"
	"testing"
)

func TestNativeWeight(t *testing.T) {
	for w, want := range map[int]float64{0: -0.8, 100: -0.8, 400: 0, 450: 0.115, 500: 0.23, 530: 0.251, 700: 0.4, 1000: 0.62} {
		if got := nativeWeight(w); math.Abs(got-want) > 1e-9 {
			t.Errorf("weight %d is %v, want %v", w, got, want)
		}
	}
}
