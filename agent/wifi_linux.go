//go:build linux

package main

import (
	"os"
	"os/exec"
	"strings"
)

// wifiWarning says when this machine reaches the network over Wi-Fi with power saving on, which delays packets by
// up to hundreds of milliseconds and makes the screen stutter. Empty when fine or unknown.
func wifiWarning() string {
	routes, err := os.ReadFile("/proc/net/route")
	if err != nil {
		return ""
	}
	dev := defaultRouteIface(string(routes))
	if _, err := os.Stat("/sys/class/net/" + dev + "/wireless"); dev == "" || err != nil {
		return ""
	}
	iw, err := exec.LookPath("iw")
	if err != nil {
		iw = "/usr/sbin/iw"
	}
	out, err := exec.Command(iw, "dev", dev, "get", "power_save").Output()
	if err != nil || !strings.Contains(string(out), "Power save: on") {
		return ""
	}
	return "Wi-Fi power saving is on, which makes the screen stutter. Turn it off with: sudo iw dev " + dev + " set power_save off (until the next reconnect). To keep it off with NetworkManager, set wifi.powersave = 2 under [connection] in /etc/NetworkManager/conf.d/"
}
