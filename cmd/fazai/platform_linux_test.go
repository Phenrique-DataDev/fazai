package main

// The accessibility check's texts from internal/health on Linux and the exact lines doctor prints
// for them, title column included. The lines are spelled out so a changed title or layout fails.
const (
	a11ySkippedText = "Accessibility bus isn't checked in this build"
	a11yMissingText = "The accessibility bus isn't available"
	a11ySkippedLine = "  skip  Accessibility bus  Accessibility bus isn't checked in this build\n"
	a11yMissingLine = "  warn  Accessibility bus  The accessibility bus isn't available\n"
)
