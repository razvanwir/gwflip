//go:build !linux && !windows

package main

import (
	"fmt"
	"runtime"
)

func currentRoute() (Route, error) {
	return Route{}, fmt.Errorf("reading the default route is not supported on %s yet (Linux and Windows only)", runtime.GOOS)
}
