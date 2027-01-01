//go:build windows

package app

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// windowsInvalidName matches characters that Windows file name components
// cannot contain: the reserved characters < > : " | ? * and the ASCII control
// characters U+0000 through U+001F. A colon also introduces an alternate data
// stream, so it is rejected before any filesystem call.
var windowsInvalidName = regexp.MustCompile(`[<>:"|?*\x00-\x1f]`)

func validateNativeCPUProfilePath(path string) error {
	if hasWindowsDeviceNamespace(path) {
		return errCPUProfilePath
	}
	volume := filepath.VolumeName(path)
	if volume == "" {
		// A separator without a volume is rooted on the current drive.
		if os.IsPathSeparator(path[0]) {
			return errCPUProfilePath
		}
	} else if !filepath.IsAbs(path) || path[len(volume):] == "" {
		// Reject drive-relative paths such as "C:file" and volume roots.
		return errCPUProfilePath
	}
	rest := path
	if volume != "" {
		rest = path[len(volume):]
	}
	components := strings.FieldsFunc(rest, func(r rune) bool { return r == '/' || r == '\\' })
	if len(components) == 0 {
		return errCPUProfilePath
	}
	for i, part := range components {
		if part == "." || part == ".." {
			// Navigation is allowed only before the final name component.
			if i == len(components)-1 {
				return errCPUProfilePath
			}
			continue
		}
		// filepath.IsLocal rejects reserved device names and colons for
		// ordinary components. Windows ignores trailing dots and spaces in
		// names, so reject ambiguous components before cleaning. Check device
		// names separately because Windows 11 accepts extension forms such as
		// NUL.txt in filepath.IsLocal.
		if !filepath.IsLocal(part) || windowsInvalidName.MatchString(part) ||
			strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") ||
			isWindowsReservedDeviceName(part) {
			return errCPUProfilePath
		}
	}
	return nil
}

// isWindowsReservedDeviceName reports whether a Windows filename component
// names a reserved device with or without an extension. Windows ignores the
// extension and trailing spaces when resolving device names. filepath.IsLocal
// checks extension forms through the running Windows version, so Windows 11
// can accept names such as NUL.txt there.
func isWindowsReservedDeviceName(name string) bool {
	base := name
	if i := strings.IndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}
	base = strings.TrimRight(base, " ")
	return base != "" && !filepath.IsLocal(base)
}

func hasWindowsDeviceNamespace(path string) bool {
	spelling := strings.ReplaceAll(path, "/", `\`)
	return strings.HasPrefix(spelling, `\\?\`) ||
		strings.HasPrefix(spelling, `\\.\`) ||
		strings.HasPrefix(spelling, `\??\`)
}
