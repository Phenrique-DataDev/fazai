//go:build fazbench

// Command fazbench runs the screenshot pipeline workload for profiling (fast-anything, pprof).
package main

import (
	"fmt"
	"os"

	"github.com/nathabonfim59/fazai/internal/tools"
)

func main() {
	out, err := tools.FazbenchPipeline()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println(out)
}
