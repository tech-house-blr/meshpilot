package main

import "testing"

func TestDefaultRouteIface(t *testing.T) {
	routes := "Iface\tDestination\tGateway\tFlags\tRefCnt\tUse\tMetric\tMask\n" +
		"wlan0\t00000000\t0100A8C0\t0003\t0\t0\t600\t00000000\n" +
		"eth0\t00000000\t0100A8C0\t0003\t0\t0\t100\t00000000\n" +
		"wlan0\t0000A8C0\t00000000\t0001\t0\t0\t50\t00FFFFFF\n"
	if got := defaultRouteIface(routes); got != "eth0" {
		t.Fatalf("got %q", got)
	}
}
