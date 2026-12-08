package version

import "runtime"

// Build-time metadata injectable via -ldflags.
var (
	Version   = "v2.2.12"
	Commit    = "local"
	BuildTime = "dev"
)

// Meta returns structured build metadata for /api/system/version and CLI --version output.
type Meta struct {
	Version   string `json:"version"`
	Commit    string `json:"commit"`
	BuildTime string `json:"build_time"`
	GoVersion string `json:"go_version"`
	OS        string `json:"os"`
	Arch      string `json:"arch"`
}

func Info() Meta {
	return Meta{
		Version:   Version,
		Commit:    Commit,
		BuildTime: BuildTime,
		GoVersion: runtime.Version(),
		OS:        runtime.GOOS,
		Arch:      runtime.GOARCH,
	}
}
