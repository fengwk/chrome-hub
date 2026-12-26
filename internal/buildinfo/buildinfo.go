package buildinfo

import "fmt"

// These variables are populated at link time via -ldflags.
var (
	Version = "dev"
	Commit  = "none"
	BuiltAt = "unknown"
)

// Info describes the compiled binary metadata.
type Info struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
	BuiltAt string `json:"builtAt"`
}

// Current returns the build metadata embedded in this binary.
func Current() Info {
	return Info{
		Version: Version,
		Commit:  Commit,
		BuiltAt: BuiltAt,
	}
}

// Format returns a concise single-line version banner for CLI output.
func (i Info) Format(binaryName string) string {
	return fmt.Sprintf("%s %s (commit=%s, built=%s)", binaryName, i.Version, i.Commit, i.BuiltAt)
}
