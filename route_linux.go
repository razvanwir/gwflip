//go:build linux

package main

import "os"

// currentRoute reads the default route from /proc/net/route (IPv4).
func currentRoute() (Route, error) {
	data, err := os.ReadFile("/proc/net/route")
	if err != nil {
		return Route{}, err
	}
	return parseProcNetRoute(string(data))
}
