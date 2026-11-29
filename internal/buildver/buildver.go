// Package buildver reads a module's version from a binary's build
// information, for the modules that report their own version.
package buildver

import "runtime/debug"

// Version is the version of the module at path that bi records: the main
// module's, when the binary is built from that module, otherwise the
// dependency's, or its replacement's when it is replaced. It is "(devel)" when
// there is none.
func Version(bi *debug.BuildInfo, path string) string {
	if bi == nil {
		return "(devel)"
	}
	v := ""
	if bi.Main.Path == path {
		v = bi.Main.Version
	} else {
		for _, d := range bi.Deps {
			if d.Path != path {
				continue
			}
			v = d.Version
			if d.Replace != nil {
				v = d.Replace.Version
			}
		}
	}
	if v == "" {
		return "(devel)"
	}
	return v
}
