// Package version contains the version embedded by the release builder.
package version

import "fmt"

// Number is replaced at link time in all three release executables.
var Number = "dev"

func String(command string) string {
	return fmt.Sprintf("%s %s (protocol 1.0)", command, Number)
}
