package main

import (
	"strconv"
	"strings"
)

// defaultRouteIface picks the interface of the default route from /proc/net/route, the lowest metric first.
func defaultRouteIface(routes string) string {
	best, metric := "", -1
	for _, line := range strings.Split(routes, "\n") {
		f := strings.Fields(line)
		if len(f) < 8 || f[1] != "00000000" || f[7] != "00000000" {
			continue
		}
		if m, err := strconv.Atoi(f[6]); err == nil && (metric < 0 || m < metric) {
			best, metric = f[0], m
		}
	}
	return best
}
