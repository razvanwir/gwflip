//go:build windows

package main

import "os/exec"

// currentRoute reads the default route on Windows.
//
// Primary source: `route print -4` (classic or split-default route).
// `ipconfig` then maps the outgoing interface IP to the adapter name.
// If route print fails or has no default, ipconfig alone is the fallback.
func currentRoute() (Route, error) {
	ipconfigOut, _ := exec.Command("ipconfig").Output()

	if out, err := exec.Command("route", "print", "-4").Output(); err == nil {
		if r, err := parseWindowsRoutePrint(string(out)); err == nil {
			return nameWindowsInterface(r, string(ipconfigOut)), nil
		}
	}
	if len(ipconfigOut) > 0 {
		return routeFromIPConfig(string(ipconfigOut))
	}
	return Route{}, ErrNoDefaultRoute
}
