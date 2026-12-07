package upstream

import "runtime"

// StainlessArch and StainlessOS name this host the way the tool's SDK does, so
// every call of an account presents the machine that runs the router.
func StainlessArch() string {
	switch runtime.GOARCH {
	case "amd64":
		return "x64"
	case "arm64":
		return "arm64"
	case "386":
		return "x86"
	}
	return "other::" + runtime.GOARCH
}

func StainlessOS() string {
	switch runtime.GOOS {
	case "darwin":
		return "MacOS"
	case "windows":
		return "Windows"
	case "linux":
		return "Linux"
	case "freebsd":
		return "FreeBSD"
	}
	return "Other::" + runtime.GOOS
}
