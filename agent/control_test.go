package main

import (
	"bufio"
	"encoding/json"
	"io"
	"net"
	"testing"
	"time"
)

func control(t *testing.T, addr, pre, aud string) (string, controlReply) {
	now := time.Now().Unix()
	jtiN++
	g := grantFor(claims(func(c *Claims) { c.Aud, c.IAT, c.EXP = aud, now, now+60 }), srvPriv)
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	io.WriteString(c, pre+g+"\n")
	r := bufio.NewReader(c)
	line, _ := r.ReadString('\n')
	var reply controlReply
	json.NewDecoder(r).Decode(&reply)
	return line, reply
}

func TestControlConnections(t *testing.T) {
	started := 0
	old := beginUpdate
	beginUpdate = func(string) error { started++; return nil }
	defer func() { beginUpdate = old }()
	addr := start(t, &testScreen{W: 64, H: 32}, &recordingInput{})

	if line, r := control(t, addr, controlPreamble, "info"); line != "OK\n" || r.Version != version || started != 0 {
		t.Fatalf("info: %q %+v", line, r)
	}
	// A screen grant cannot update, and an update grant cannot open the screen.
	if line, _ := control(t, addr, controlPreamble, "screen"); line != "ERR\n" {
		t.Fatalf("screen grant on control: %q", line)
	}
	if line, _ := control(t, addr, preamble, "update"); line != "ERR\n" || started != 0 {
		t.Fatalf("update grant on screen: %q", line)
	}
	if line, _ := control(t, addr, controlPreamble, "update"); line != "OK\n" || started != 1 {
		t.Fatalf("update: %q started=%d", line, started)
	}
}
