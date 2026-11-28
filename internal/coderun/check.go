package coderun

import (
	"fmt"
	"regexp"

	"github.com/dop251/goja"
)

var mainPattern = regexp.MustCompile(`(^|[^A-Za-z0-9_$.])function\s+main\s*\(`)

// Check parses source without running it, so review can reject code that
// cannot run. It does not prove the code works.
func Check(source string) error {
	if len(source) > MaxSourceBytes {
		return fmt.Errorf("code is %d bytes; the limit is %d", len(source), MaxSourceBytes)
	}
	if _, err := goja.Compile("step.js", source, false); err != nil {
		return fmt.Errorf("code does not parse: %v", err)
	}
	if !mainPattern.MatchString(source) {
		return fmt.Errorf("code must define function main(input)")
	}
	return nil
}
