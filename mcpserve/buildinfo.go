package mcpserve

import (
	"runtime/debug"

	"github.com/agent-fox-dev/agentkit-go/internal/buildver"
)

// versionFrom is the version of this module that bi records; see
// buildver.Version.
func versionFrom(bi *debug.BuildInfo) string { return buildver.Version(bi, selfPath) }

// moduleVersion is versionFrom for the running binary.
func moduleVersion() string {
	bi, _ := debug.ReadBuildInfo()
	return versionFrom(bi)
}
